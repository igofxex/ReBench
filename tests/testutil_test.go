package tests

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"rebench/agent"
	"rebench/db"
	"rebench/guard"
	"rebench/sandbox"
	"rebench/server"
	"rebench/webui"
)

func testDSN() string {
	if dsn := os.Getenv("REBENCH_PG_DSN"); dsn != "" {
		return dsn
	}
	return "postgres://rebench:rebench_pass@127.0.0.1:5435/rebench?sslmode=disable"
}

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	database, err := db.Open(ctx, testDSN())
	if err != nil {
		t.Fatalf("open test postgres (%s): %v", testDSN(), err)
	}
	if err := database.SeedBuiltinRules(ctx); err != nil {
		database.Close()
		t.Fatalf("seed builtin rules: %v", err)
	}
	t.Cleanup(func() {
		database.Close()
	})
	return database
}

type testHarness struct {
	DB          *db.DB
	WorkDir     string
	Broadcaster *server.Broadcaster
	PTY         *sandbox.PTYManager
	Interceptor *guard.Interceptor
	Guard       *guard.Guard
	Engine      *server.Engine
	Server      *server.Server
	HTTP        *httptest.Server
}

func newTestHarness(
	t *testing.T,
	database *db.DB,
	provider agent.LLMProvider,
	useDocker bool,
	maxTurns int,
	runTimeout time.Duration,
) *testHarness {
	t.Helper()
	workDir := t.TempDir()
	bc := server.NewBroadcaster()
	ptyMgr := sandbox.NewPTYManager()

	adapter := &server.InterceptStoreAdapter{DB: database}
	ic := guard.NewInterceptor(adapter, adapter)
	ic.SetAskTimeout(15 * time.Second)
	g := guard.NewWithInterceptor(ic)

	cfg := agent.AgentConfig{
		DB:         database,
		WorkDir:    workDir,
		PTY:        ptyMgr,
		Guard:      g,
		UseDocker:  useDocker,
		Provider:   provider,
		Model:      "test-model",
		MaxTurns:   maxTurns,
		RunTimeout: runTimeout,
	}

	eng := server.NewEngine(database, bc, ptyMgr, g, ic, cfg)
	adapter.Emit = eng.EmitActivity
	srv := server.NewServer(database, eng, ptyMgr, ic, workDir, webui.FS("../web/out"))
	ts := httptest.NewServer(srv.Handler())

	t.Cleanup(func() {
		eng.StopAll()
		ptyMgr.CloseAll()
		ts.Close()
	})

	return &testHarness{
		DB:          database,
		WorkDir:     workDir,
		Broadcaster: bc,
		PTY:         ptyMgr,
		Interceptor: ic,
		Guard:       g,
		Engine:      eng,
		Server:      srv,
		HTTP:        ts,
	}
}
