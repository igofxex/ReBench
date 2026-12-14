package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"rebench/agent"
	"rebench/db"
	"rebench/guard"
	"rebench/mcp"
	"rebench/sandbox"
	"rebench/server"
	"rebench/webui"
)

const (
	Version      = "v0.2.0"
	defaultPGDSN = "postgres://rebench:rebench_pass@127.0.0.1:5435/rebench?sslmode=disable"
)

func main() {
	// Align CWD to executable directory when double-clicked with no args.
	doubleClicked := len(os.Args) == 1 && runtime.GOOS == "windows"
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		if doubleClicked {
			_ = os.Chdir(exeDir)
		}
		loadDotEnv(filepath.Join(exeDir, ".env"))
	}
	loadDotEnv(".env")
	loadConfigJSON("config.json")

	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "-version", "--version":
			fmt.Printf("rebench %s\n", Version)
			return
		case "migrate":
			if err := runMigrateCommand(os.Args[2:]); err != nil {
				log.Fatalf("[rebench migrate] %v", err)
			}
			return
		case "repair-deps":
			if err := runRepairDepsCommand(os.Args[2:]); err != nil {
				log.Fatalf("[rebench repair-deps] %v", err)
			}
			return
		}
	}

	addrDefault := envOr("REBENCH_ADDR", ":8787")
	dsnDefault := envOr("REBENCH_PG_DSN", defaultPGDSN)
	workDirDefault := envOr("REBENCH_WORKDIR", "./data/work")
	uiDirDefault := envOr("REBENCH_UI_DIR", "./web/out")
	modelDefault := envOr("REBENCH_MODEL", "")
	autoDepsDefault := strings.EqualFold(os.Getenv("REBENCH_AUTO_DEPS"), "1") || strings.EqualFold(os.Getenv("REBENCH_AUTO_DEPS"), "true")

	var (
		addr        string
		dsn         string
		workDir     string
		uiDir       string
		useDocker   bool
		model       string
		maxTurns    int
		runTimeout  time.Duration
		openBrowser bool
		autoDeps    bool
	)

	flag.StringVar(&addr, "addr", addrDefault, "HTTP listen address")
	flag.StringVar(&dsn, "dsn", dsnDefault, "PostgreSQL DSN (env REBENCH_PG_DSN)")
	flag.StringVar(&workDir, "workdir", workDirDefault, "Task workspace root directory")
	flag.StringVar(&uiDir, "ui-dir", uiDirDefault, "Static frontend directory (defaults to embedded UI if absent)")
	flag.BoolVar(&useDocker, "docker", true, "Use Docker sandbox when available")
	flag.StringVar(&model, "model", modelDefault, "Default LLM model override")
	flag.IntVar(&maxTurns, "max-turns", 200, "Default worker max turns per intent")
	flag.DurationVar(&runTimeout, "run-timeout", 900*time.Second, "Default worker run timeout per intent")
	flag.BoolVar(&openBrowser, "open", doubleClicked, "Open web UI in default browser on startup")
	flag.BoolVar(&autoDeps, "auto-deps", autoDepsDefault, "Auto-complete missing WSL2 and RE toolchain dependencies on startup (excluding IDA)")
	flag.Parse()

	absWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		log.Fatalf("resolve workdir %q: %v", workDir, err)
	}
	if err := os.MkdirAll(absWorkDir, 0o755); err != nil {
		log.Fatalf("create workdir %q: %v", absWorkDir, err)
	}

	initCtx, cancelInit := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelInit()

	database, err := db.Open(initCtx, dsn)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer database.Close()

	if err := database.SeedBuiltinRules(initCtx); err != nil {
		log.Fatalf("seed builtin intercept rules: %v", err)
	}
	if err := database.SeedDefaultMCPServers(initCtx); err != nil {
		log.Fatalf("seed default mcp servers: %v", err)
	}
	if err := database.SeedDefaultLLMProfileFromEnv(initCtx); err != nil {
		log.Printf("[rebench] seed default llm profile: %v", err)
	}
	if err := database.BackfillTokenUsageFromActivity(initCtx); err != nil {
		log.Printf("[rebench] backfill token usage: %v", err)
	}

	envReport := sandbox.InspectEnvCached(initCtx)
	if autoDeps {
		log.Printf("[rebench] -auto-deps enabled: checking & installing missing WSL2/toolchain dependencies (excluding IDA)...")
		depCtx, cancelDep := context.WithTimeout(context.Background(), 12*time.Minute)
		depRep := sandbox.AutoCompleteDependencies(depCtx, useDocker, true, true, 0, 0)
		cancelDep()
		if depRep.RebootRequired {
			log.Printf("[rebench] WARNING: WSL2 Windows features enabled; reboot Windows to finish WSL2 setup")
		} else if !depRep.OK {
			log.Printf("[rebench] auto-deps finished with issues: %s", depRep.Error)
		} else {
			log.Printf("[rebench] auto-deps complete (ready=%v)", depRep.Ready)
		}
		envReport = sandbox.InspectEnvCached(initCtx)
	}
	effectiveDocker := useDocker && envReport.DockerAvailable
	log.Printf("[rebench] version=%s os=%s arch=%s docker_available=%v use_docker=%v",
		Version, envReport.OS, envReport.Arch, envReport.DockerAvailable, effectiveDocker)

	broadcaster := server.NewBroadcaster()
	ptyMgr := sandbox.NewPTYManager()
	mcpMgr := mcp.NewManager(database)
	go func() {
		pCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		mcpMgr.ProbeAll(pCtx)
	}()

	adapter := &server.InterceptStoreAdapter{DB: database, Broadcaster: broadcaster}
	ic := guard.NewInterceptor(adapter, adapter)
	ic.SetWorkDir(absWorkDir)
	unlimitedTurns := false
	if appSettings, stErr := database.GetAppSettings(initCtx); stErr == nil {
		ic.SetPermissionMode(appSettings.PermissionMode)
		unlimitedTurns = appSettings.UnlimitedTurns
		if appSettings.MaxTurns > 0 {
			maxTurns = appSettings.MaxTurns
		} else if appSettings.UnlimitedTurns {
			maxTurns = 0
		}
		if appSettings.RunTimeoutSec > 0 {
			runTimeout = time.Duration(appSettings.RunTimeoutSec) * time.Second
		}
	}
	g := guard.NewWithInterceptor(ic)

	envProvider := agent.NewProviderFromEnv()
	provider := agent.NewDynamicProvider(database, envProvider)
	cfg := agent.AgentConfig{
		DB:             database,
		WorkDir:        absWorkDir,
		PTY:            ptyMgr,
		Guard:          g,
		MCP:            mcpMgr,
		UseDocker:      effectiveDocker,
		Provider:       provider,
		Model:          model,
		MaxTurns:       maxTurns,
		UnlimitedTurns: unlimitedTurns,
		RunTimeout:     runTimeout,
	}

	engine := server.NewEngine(database, broadcaster, ptyMgr, g, ic, cfg)
	adapter.Emit = engine.EmitActivity

	// Recover any tasks that were running before a process restart.
	if tasks, listErr := database.ListTasks(initCtx); listErr == nil {
		for _, t := range tasks {
			if t.Status == "running" {
				if startErr := engine.StartTask(context.Background(), t.ID); startErr != nil {
					log.Printf("[rebench] recover running task=%d failed: %v", t.ID, startErr)
				}
			}
		}
	}

	srv := server.NewServer(database, engine, ptyMgr, ic, absWorkDir, webui.FS(uiDir))
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("[rebench] listening on %s (workdir=%s, ui=%s)", addr, absWorkDir, uiDir)
		if openBrowser && os.Getenv("REBENCH_NO_OPEN") == "" {
			go openUIWhenReady(addr)
		}
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	select {
	case err := <-errCh:
		if err != nil {
			log.Printf("[rebench] http server error: %v", err)
		}
	case <-sigCtx.Done():
		log.Printf("[rebench] shutdown signal received")
	}

	shutCtx, cancelShut := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShut()
	if err := httpServer.Shutdown(shutCtx); err != nil {
		log.Printf("[rebench] http shutdown: %v", err)
	}
	engine.StopAll()
	ptyMgr.CloseAll()
	log.Printf("[rebench] clean shutdown complete")
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}

func loadConfigJSON(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var cfg struct {
		Addr     string `json:"addr"`
		WorkDir  string `json:"workdir"`
		Database struct {
			DSN      string `json:"dsn"`
			Host     string `json:"host"`
			Port     int    `json:"port"`
			User     string `json:"user"`
			Password string `json:"password"`
			DBName   string `json:"dbname"`
			SSLMode  string `json:"sslmode"`
		} `json:"database"`
		LLM struct {
			Provider string `json:"provider"`
			APIKey   string `json:"api_key"`
			BaseURL  string `json:"base_url"`
			Model    string `json:"model"`
		} `json:"llm"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return
	}
	setIfUnset("REBENCH_ADDR", cfg.Addr)
	setIfUnset("REBENCH_WORKDIR", cfg.WorkDir)
	if cfg.Database.DSN != "" {
		setIfUnset("REBENCH_PG_DSN", cfg.Database.DSN)
	} else if cfg.Database.Host != "" && cfg.Database.DBName != "" {
		port := cfg.Database.Port
		if port == 0 {
			port = 5432
		}
		ssl := cfg.Database.SSLMode
		if ssl == "" {
			ssl = "disable"
		}
		dsn := "postgres://" + cfg.Database.User + ":" + cfg.Database.Password + "@" + net.JoinHostPort(cfg.Database.Host, itoa(port)) + "/" + cfg.Database.DBName + "?sslmode=" + ssl
		setIfUnset("REBENCH_PG_DSN", dsn)
	}
	setIfUnset("REBENCH_PROVIDER", cfg.LLM.Provider)
	setIfUnset("REBENCH_MODEL", cfg.LLM.Model)
	if cfg.LLM.APIKey != "" {
		if strings.EqualFold(cfg.LLM.Provider, "anthropic") {
			setIfUnset("ANTHROPIC_API_KEY", cfg.LLM.APIKey)
			setIfUnset("ANTHROPIC_BASE_URL", cfg.LLM.BaseURL)
		} else {
			setIfUnset("OPENAI_API_KEY", cfg.LLM.APIKey)
			setIfUnset("OPENAI_BASE_URL", cfg.LLM.BaseURL)
		}
	}
}

func setIfUnset(key, val string) {
	if strings.TrimSpace(val) != "" && os.Getenv(key) == "" {
		_ = os.Setenv(key, strings.TrimSpace(val))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func openUIWhenReady(addr string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	url := "http://" + net.JoinHostPort(host, port)
	client := &http.Client{Timeout: time.Second}
	for i := 0; i < 30; i++ {
		if resp, err := client.Get(url + "/api/health"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if runtime.GOOS == "windows" {
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	}
}

func runMigrateCommand(args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	var (
		fromDSN string
		toDSN   string
		mode    string
		dryRun  bool
		timeout time.Duration
		asJSON  bool
	)
	fs.StringVar(&fromDSN, "from", "", "Source (previous-version) PostgreSQL DSN")
	fs.StringVar(&toDSN, "to", envOr("REBENCH_PG_DSN", defaultPGDSN), "Target (new-version) PostgreSQL DSN")
	fs.StringVar(&mode, "mode", string(db.MigrateModeReplace), "Migration mode: replace (clean clone keeping IDs) or merge (keep target rows and remap IDs)")
	fs.BoolVar(&dryRun, "dry-run", false, "Inspect source/target databases without modifying data")
	fs.DurationVar(&timeout, "timeout", 2*time.Minute, "Migration timeout")
	fs.BoolVar(&asJSON, "json", false, "Print full migration report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(fromDSN) == "" {
		return fmt.Errorf("-from PostgreSQL DSN is required (example: rebench migrate -from \"postgres://rebench:rebench_pass@127.0.0.1:5436/rebench?sslmode=disable\" -to %q)", toDSN)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	targetDB, err := db.Open(ctx, toDSN)
	if err != nil {
		return fmt.Errorf("open target database: %w", err)
	}
	defer targetDB.Close()

	report, err := targetDB.MigrateFromDSN(ctx, fromDSN, db.MigrateOptions{
		Mode:   db.MigrateMode(strings.ToLower(strings.TrimSpace(mode))),
		DryRun: dryRun,
	})
	if err != nil {
		return err
	}
	if !dryRun {
		if err := targetDB.BackfillTokenUsageFromActivity(ctx); err != nil {
			log.Printf("[rebench migrate] backfill token usage: %v", err)
		}
	}

	if asJSON {
		b, _ := json.MarshalIndent(report, "", "  ")
		fmt.Println(string(b))
		return nil
	}

	fmt.Printf("ReBench Database Migration (%s, dry_run=%v)\n", report.Mode, report.DryRun)
	fmt.Printf("  Source DB: %s (%s:%d, version=%s, total_rows=%d)\n",
		report.Source.DatabaseName, report.Source.ServerAddr, report.Source.ServerPort, report.Source.VersionHint, report.Source.TotalRows)
	fmt.Printf("  Target DB: %s (%s:%d, existing_rows=%d)\n",
		report.TargetBefore.DatabaseName, report.TargetBefore.ServerAddr, report.TargetBefore.ServerPort, report.TargetBefore.TotalRows)
	if len(report.Source.Conflicts) > 0 {
		fmt.Printf("  Resolved Compatibility Items: %s\n", strings.Join(report.Source.Conflicts, "; "))
	}
	if !report.DryRun {
		fmt.Printf("  Backfilled token_usage rows: %d\n", report.BackfilledTokens)
		fmt.Println("  Copied row counts:")
		for tbl, cnt := range report.Copied {
			if cnt > 0 {
				fmt.Printf("    - %-20s %d\n", tbl, cnt)
			}
		}
		if len(report.SkippedConflicts) > 0 {
			fmt.Println("  Skipped duplicate names (merge mode):")
			for tbl, cnt := range report.SkippedConflicts {
				fmt.Printf("    - %-20s %d\n", tbl, cnt)
			}
		}
	}
	fmt.Printf("Done in %dms.\n", report.DurationMs)
	return nil
}

func runRepairDepsCommand(args []string) error {
	fs := flag.NewFlagSet("repair-deps", flag.ContinueOnError)
	var (
		noDockerImage bool
		asJSON        bool
		timeout       time.Duration
	)
	fs.BoolVar(&noDockerImage, "no-docker-image", false, "Skip pulling ubuntu:24.04 Docker sandbox image")
	fs.BoolVar(&asJSON, "json", false, "Print full report as JSON")
	fs.DurationVar(&timeout, "timeout", 12*time.Minute, "Auto-completion timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	rep := sandbox.AutoCompleteDependencies(ctx, !noDockerImage, true, true, 0, 0)
	if asJSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("ReBench Dependency Auto-Completion (os=%s, ready=%v, reboot_required=%v)\n",
			rep.Report.OS, rep.Ready, rep.RebootRequired)
		for _, st := range rep.Steps {
			fmt.Printf("  - [%-15s] %-16s %s\n", st.Status, st.ID, st.Detail)
		}
		if rep.Output != "" {
			fmt.Println("\n--- Execution Log ---")
			fmt.Println(rep.Output)
		}
	}
	if rep.RebootRequired {
		return fmt.Errorf("Windows reboot required to finish enabling WSL2 features")
	}
	if !rep.OK {
		return fmt.Errorf("dependency completion finished with errors: %s", rep.Error)
	}
	return nil
}
