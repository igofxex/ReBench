package server

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rebench/agent"
	"rebench/db"
)

const (
	maxSampleUploadBytes int64 = 512 << 20 // 512 MB
	maxPreviewFileBytes  int64 = 512 * 1024
	maxDeliverableList         = 500
)

// DeliverableFile describes a file inside a task's deliverables, shared, or unpacked directory.
type DeliverableFile struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	ModTime     string `json:"mod_time"`
	Previewable bool   `json:"previewable"`
	IsDir       bool   `json:"is_dir"`
}

// ensureTaskDirs guarantees that all 4 standard subdirectories exist under a task directory.
func ensureTaskDirs(taskDir string) error {
	dirs := []string{
		filepath.Join(taskDir, "samples"),
		filepath.Join(taskDir, "workspace", "unpacked"),
		filepath.Join(taskDir, "shared"),
		filepath.Join(taskDir, "deliverables"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create task dir %s: %w", d, err)
		}
	}
	return nil
}

func (s *Server) resolveTaskDir(ctx context.Context, taskID int64) (string, error) {
	task, err := s.db.GetTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(task.WorkDir) != "" {
		return task.WorkDir, nil
	}
	return filepath.Join(s.workDir, "tasks", strconv.FormatInt(taskID, 10)), nil
}

var previewableExts = map[string]bool{
	".txt": true, ".md": true, ".markdown": true, ".json": true, ".yaml": true, ".yml": true,
	".xml": true, ".sh": true, ".bash": true, ".zsh": true, ".py": true, ".js": true,
	".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true, ".c": true,
	".h": true, ".cpp": true, ".hpp": true, ".cc": true, ".cxx": true, ".go": true,
	".rs": true, ".java": true, ".kt": true, ".cs": true, ".php": true, ".rb": true,
	".lua": true, ".pl": true, ".html": true, ".htm": true, ".css": true, ".scss": true,
	".sql": true, ".ini": true, ".cfg": true, ".conf": true, ".toml": true, ".csv": true,
	".tsv": true, ".log": true, ".asm": true, ".s": true, ".dis": true, ".diff": true,
	".patch": true, ".bat": true, ".ps1": true, ".cmake": true, ".mk": true, ".gradle": true,
	".properties": true, ".env": true, ".smali": true, ".idc": true,
}

func isPreviewableFile(name string, size int64) bool {
	if size < 0 || size > maxPreviewFileBytes {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if previewableExts[ext] {
		return true
	}
	upper := strings.ToUpper(filepath.Base(name))
	return upper == "MAKEFILE" || upper == "README" || upper == "LICENSE" || upper == "DOCKERFILE"
}

func listDirFiles(rootDir string) []DeliverableFile {
	out := []DeliverableFile{}
	info, err := os.Stat(rootDir)
	if err != nil || !info.IsDir() {
		return out
	}
	_ = filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == rootDir {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		size := fi.Size()
		out = append(out, DeliverableFile{
			Path:        filepath.ToSlash(rel),
			Name:        d.Name(),
			Size:        size,
			ModTime:     fi.ModTime().UTC().Format(time.RFC3339),
			Previewable: isPreviewableFile(d.Name(), size),
			IsDir:       false,
		})
		if len(out) >= maxDeliverableList {
			return fs.SkipAll
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		return out[i].Path < out[j].Path
	})
	return out
}

func resolveScopedFile(scopeRoot, relPath string) (string, error) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return "", fmt.Errorf("path is required")
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid path traversal")
		}
	}

	absRoot, err := filepath.Abs(scopeRoot)
	if err != nil {
		return "", fmt.Errorf("resolve scope root: %w", err)
	}
	if realRoot, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
		absRoot = realRoot
	}

	candidate := filepath.Clean(filepath.Join(absRoot, filepath.FromSlash(cleaned)))
	absCand, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve target path: %w", err)
	}
	if realCand, rErr := filepath.EvalSymlinks(absCand); rErr == nil {
		absCand = realCand
	}

	rel, err := filepath.Rel(absRoot, absCand)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes allowed scope")
	}
	return absCand, nil
}

func (s *Server) handleListDeliverables(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	taskDir, err := s.resolveTaskDir(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = ensureTaskDirs(taskDir)

	deliverablesDir := filepath.Join(taskDir, "deliverables")
	sharedDir := filepath.Join(taskDir, "shared")
	unpackedDir := filepath.Join(taskDir, "workspace", "unpacked")

	writeJSON(w, http.StatusOK, map[string]any{
		"deliverables": listDirFiles(deliverablesDir),
		"shared":       listDirFiles(sharedDir),
		"unpacked":     listDirFiles(unpackedDir),
		"dir":          deliverablesDir,
	})
}

func (s *Server) handleServeDeliverableFile(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	taskDir, err := s.resolveTaskDir(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope == "" {
		scope = "deliverables"
	}

	var scopeRoot string
	switch scope {
	case "deliverables":
		scopeRoot = filepath.Join(taskDir, "deliverables")
	case "shared":
		scopeRoot = filepath.Join(taskDir, "shared")
	case "unpacked":
		scopeRoot = filepath.Join(taskDir, "workspace", "unpacked")
	default:
		writeError(w, http.StatusBadRequest, "invalid scope (expected deliverables|shared|unpacked)")
		return
	}

	targetPath, err := resolveScopedFile(scopeRoot, relPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	f, err := os.Open(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "file not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if info.IsDir() {
		writeError(w, http.StatusBadRequest, "path refers to a directory")
		return
	}

	dl := strings.TrimSpace(r.URL.Query().Get("download"))
	if dl == "1" || strings.EqualFold(dl, "true") {
		baseName := filepath.Base(targetPath)
		asciiFallback := strings.Map(func(r rune) rune {
			if r >= 0x20 && r < 0x7f && r != '"' && r != '\\' {
				return r
			}
			return '_'
		}, baseName)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiFallback, url.PathEscape(baseName)))
	}

	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) handleDownloadDeliverablesZip(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	taskDir, err := s.resolveTaskDir(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	deliverablesDir := filepath.Join(taskDir, "deliverables")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="rebench-task-%d-deliverables.zip"`, taskID))
	w.WriteHeader(http.StatusOK)

	zw := zip.NewWriter(w)
	defer zw.Close()

	if info, statErr := os.Stat(deliverablesDir); statErr == nil && info.IsDir() {
		_ = filepath.WalkDir(deliverablesDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(deliverablesDir, p)
			if err != nil {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			hdr, err := zip.FileInfoHeader(fi)
			if err != nil {
				return nil
			}
			hdr.Name = filepath.ToSlash(rel)
			hdr.Method = zip.Deflate

			writer, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			src, err := os.Open(p)
			if err != nil {
				return nil
			}
			_, copyErr := io.Copy(writer, src)
			_ = src.Close()
			return copyErr
		})
	}
}

func (s *Server) handleUploadTaskSamples(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseIDParam(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	taskDir, err := s.resolveTaskDir(ctx, taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := ensureTaskDirs(taskDir); err != nil {
		writeError(w, http.StatusInternalServerError, "create task directories: "+err.Error())
		return
	}

	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid multipart form: "+err.Error())
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	headers := collectUploadedSampleHeaders(r)
	if len(headers) == 0 {
		writeError(w, http.StatusBadRequest, "at least one file in 'sample' or 'samples' field is required")
		return
	}

	samplesDir := filepath.Join(taskDir, "samples")
	ingested := make([]db.Sample, 0, len(headers))

	for _, hdr := range headers {
		f, err := hdr.Open()
		if err != nil {
			writeError(w, http.StatusBadRequest, "open uploaded sample: "+err.Error())
			return
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxSampleUploadBytes+1))
		_ = f.Close()
		if readErr != nil {
			writeError(w, http.StatusBadRequest, "read uploaded sample: "+readErr.Error())
			return
		}
		if int64(len(data)) > maxSampleUploadBytes {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("sample %q exceeds maximum allowed size of 512MB", hdr.Filename))
			return
		}

		safeName := sanitizeSampleFilename(hdr.Filename)
		samplePath := filepath.Join(samplesDir, safeName)
		if _, statErr := os.Stat(samplePath); statErr == nil {
			_ = os.Chmod(samplePath, 0o644)
		}
		if err := os.WriteFile(samplePath, data, 0o444); err != nil {
			writeError(w, http.StatusInternalServerError, "save sample: "+err.Error())
			return
		}
		if err := os.Chmod(samplePath, 0o444); err != nil {
			log.Printf("[server] chmod 0444 sample %s: %v", samplePath, err)
		}

		smp, syms, err := agent.IngestSample(ctx, s.db, taskID, samplePath, hdr.Filename)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "ingest sample: "+err.Error())
			return
		}
		ingested = append(ingested, smp)

		if s.engine != nil {
			meta, _ := json.Marshal(map[string]any{
				"sample_id": smp.ID,
				"sha256":    smp.SHA256,
				"format":    smp.Format,
				"arch":      smp.Arch,
				"bits":      smp.Bits,
				"stripped":  smp.Stripped,
				"symbols":   len(syms),
			})
			s.engine.EmitActivity(ctx, db.Activity{
				TaskID:   taskID,
				Worker:   "system",
				Kind:     "text",
				Summary:  fmt.Sprintf("Sample ingested: %s (%s %s/%dbit, stripped=%v, %d symbols)", smp.Name, smp.Format, smp.Arch, smp.Bits, smp.Stripped, len(syms)),
				Detail:   fmt.Sprintf("sha256=%s path=%s entry=%s", smp.SHA256, smp.FilePath, smp.EntryVA),
				Metadata: meta,
			})
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"samples": ingested,
		"count":   len(ingested),
	})
}
