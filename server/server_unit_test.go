package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"rebench/db"
	"rebench/guard"
)

func TestParseConstraints(t *testing.T) {
	raw := "Do not touch host files;\nallow: read samples directory\ndeny: exfiltrate data"
	got := parseConstraints(raw)
	if len(got) != 3 {
		t.Fatalf("expected 3 constraints, got %d: %+v", len(got), got)
	}
	if got[0].Kind != "deny" || got[0].Text != "Do not touch host files" {
		t.Fatalf("unexpected constraint[0]: %+v", got[0])
	}
	if got[1].Kind != "allow" || got[1].Text != "read samples directory" {
		t.Fatalf("unexpected constraint[1]: %+v", got[1])
	}
	if got[2].Kind != "deny" || got[2].Text != "exfiltrate data" {
		t.Fatalf("unexpected constraint[2]: %+v", got[2])
	}
}

func TestSanitizeSampleFilename(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":  "passwd",
		"my cipher (1).bin": "my cipher (1).bin",
		"测试脚本.sh":           "测试脚本.sh",
		"bad<name>?.bin":    "bad_name__.bin",
		"":                  "sample.bin",
		"...":               "sample.bin",
		"l1_cipher":         "l1_cipher",
	}
	for in, want := range cases {
		if got := sanitizeSampleFilename(in); got != want {
			t.Fatalf("sanitizeSampleFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveIntentOutcome(t *testing.T) {
	if st, _ := resolveIntentOutcome("completed", nil); st != "done" {
		t.Fatalf("expected done, got %s", st)
	}
	if st, _ := resolveIntentOutcome("max_turns", nil); st != "exhausted" {
		t.Fatalf("expected exhausted, got %s", st)
	}
	if st, _ := resolveIntentOutcome("timeout", errors.New("deadline")); st != "exhausted" {
		t.Fatalf("expected exhausted on timeout, got %s", st)
	}
	if st, msg := resolveIntentOutcome("error", errors.New("boom")); st != "blocked" || !strings.Contains(msg, "boom") {
		t.Fatalf("expected blocked with boom, got (%s, %q)", st, msg)
	}
}

func TestStaticHandlerServing(t *testing.T) {
	memFS := fstest.MapFS{
		"index.html":              {Data: []byte("<html>home</html>")},
		"tasks/detail/index.html": {Data: []byte("<html>detail</html>")},
		"assets/app.js":           {Data: []byte("console.log('ok');")},
	}
	srv := NewServer(nil, nil, nil, guard.NewInterceptor(nil, nil), t.TempDir(), memFS)
	h := srv.Handler()

	// Root
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "home") {
		t.Fatalf("GET / failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// Trailing slash and non-trailing slash static routes
	for _, route := range []string{"/tasks/detail/?id=1", "/tasks/detail?id=1"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "detail") {
			t.Fatalf("GET %s failed: code=%d body=%q", route, rec.Code, rec.Body.String())
		}
	}

	// Static asset
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "console.log") {
		t.Fatalf("GET /assets/app.js failed: code=%d", rec.Code)
	}

	// Health without DB returns 503
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/health without DB expected 503, got %d", rec.Code)
	}
}

func TestInterceptStoreAdapterNotify(t *testing.T) {
	var captured []db.Activity
	adapter := &InterceptStoreAdapter{
		Emit: func(_ context.Context, a db.Activity) db.Activity {
			a.ID = 1
			captured = append(captured, a)
			return a
		},
	}
	intentID := int64(7)
	adapter.NotifyInterceptRequest(
		context.Background(),
		3,
		&intentID,
		"work#1",
		99,
		"Bash",
		[]byte(`{"command":"./samples/bin"}`),
		guard.Decision{Action: "ask", RuleName: "builtin-ask-direct-sample-exec", Reason: "needs approval"},
	)
	if len(captured) != 1 {
		t.Fatalf("expected 1 emitted activity, got %d", len(captured))
	}
	if captured[0].Kind != "intercept_request" || captured[0].TaskID != 3 || *captured[0].NodeID != 7 {
		t.Fatalf("unexpected activity: %+v", captured[0])
	}
}
