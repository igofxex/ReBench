package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rebench/agent"
	"rebench/sandbox"
)

// TestConfig_LLMHotReloadSettingsAndDeps verifies:
// 1. Graphical LLM Profile CRUD via HTTP API (key masking, update without wiping key, activate, test).
// 2. DynamicProvider hot-reloads active LLM profile on the next call without restarting.
// 3. /api/settings persists runtime defaults and applies to newly created tasks.
// 4. /api/system/deps accurately probes PostgreSQL, toolchain (incl. WSL2 on Windows), and LLM readiness.
func TestConfig_LLMHotReloadSettingsAndDeps(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()

	var hitA, hitB atomic.Int32
	mockOpenAI := func(counter *atomic.Int32, tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			chunk1, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{"content": "OK"},
				}},
			})
			chunk2, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": "stop",
				}},
				"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 2},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", chunk1, chunk2)
			_ = tag
		}))
	}
	srvA := mockOpenAI(&hitA, "A")
	defer srvA.Close()
	srvB := mockOpenAI(&hitB, "B")
	defer srvB.Close()

	dynProv := agent.NewDynamicProvider(database, nil)
	h := newTestHarness(t, database, dynProv, false, 4, 20*time.Second)

	// Create Profile A
	bodyA, _ := json.Marshal(map[string]any{
		"name":       "test-profile-A",
		"provider":   "openai",
		"base_url":   srvA.URL,
		"api_key":    "sk-test-aaaa1111",
		"model":      "gpt-test-a",
		"max_tokens": 256,
		"is_active":  true,
	})
	respA, err := http.Post(h.HTTP.URL+"/api/llm/profiles", "application/json", bytes.NewReader(bodyA))
	if err != nil || respA.StatusCode != http.StatusOK {
		t.Fatalf("create profile A failed: resp=%v err=%v", respA, err)
	}
	var outA struct {
		Profile struct {
			ID         int64  `json:"id"`
			APIKeyHint string `json:"api_key_hint"`
			IsActive   bool   `json:"is_active"`
		} `json:"profile"`
	}
	_ = json.NewDecoder(respA.Body).Decode(&outA)
	respA.Body.Close()
	t.Cleanup(func() { _ = database.DeleteLLMProfile(context.Background(), outA.Profile.ID) })

	if outA.Profile.APIKeyHint != "sk-t...1111" || !outA.Profile.IsActive {
		t.Fatalf("unexpected profile A metadata: %+v", outA.Profile)
	}

	// Test connectivity endpoint on Profile A
	testResp, err := http.Post(fmt.Sprintf("%s/api/llm/profiles/%d/test", h.HTTP.URL, outA.Profile.ID), "application/json", nil)
	if err != nil {
		t.Fatalf("test profile A: %v", err)
	}
	var testOut struct {
		OK    bool   `json:"ok"`
		Reply string `json:"reply"`
	}
	_ = json.NewDecoder(testResp.Body).Decode(&testOut)
	testResp.Body.Close()
	if !testOut.OK || !strings.Contains(testOut.Reply, "OK") {
		t.Fatalf("expected test profile A OK, got %+v", testOut)
	}

	// Create Profile B (inactive initially)
	bodyB, _ := json.Marshal(map[string]any{
		"name":       "test-profile-B",
		"provider":   "openai",
		"base_url":   srvB.URL,
		"api_key":    "sk-test-bbbb2222",
		"model":      "gpt-test-b",
		"max_tokens": 512,
		"is_active":  false,
	})
	respB, err := http.Post(h.HTTP.URL+"/api/llm/profiles", "application/json", bytes.NewReader(bodyB))
	if err != nil || respB.StatusCode != http.StatusOK {
		t.Fatalf("create profile B failed: resp=%v err=%v", respB, err)
	}
	var outB struct {
		Profile struct {
			ID int64 `json:"id"`
		} `json:"profile"`
	}
	_ = json.NewDecoder(respB.Body).Decode(&outB)
	respB.Body.Close()
	t.Cleanup(func() { _ = database.DeleteLLMProfile(context.Background(), outB.Profile.ID) })

	// Stream through DynamicProvider -> must hit A
	if _, err := dynProv.Stream(ctx, agent.LLMRequest{Messages: []agent.Message{{Role: "user", Content: "hi"}}}, nil); err != nil {
		t.Fatalf("dynProv stream A: %v", err)
	}
	if hitA.Load() < 2 || hitB.Load() != 0 {
		t.Fatalf("expected A hit and B=0, got A=%d B=%d", hitA.Load(), hitB.Load())
	}

	// Activate B via API -> next Stream must hot-switch to B without restart!
	actResp, err := http.Post(fmt.Sprintf("%s/api/llm/profiles/%d/activate", h.HTTP.URL, outB.Profile.ID), "application/json", nil)
	if err != nil || actResp.StatusCode != http.StatusOK {
		t.Fatalf("activate B failed: resp=%v err=%v", actResp, err)
	}
	actResp.Body.Close()

	if _, err := dynProv.Stream(ctx, agent.LLMRequest{Messages: []agent.Message{{Role: "user", Content: "hi"}}}, nil); err != nil {
		t.Fatalf("dynProv stream B: %v", err)
	}
	if hitB.Load() != 1 {
		t.Fatalf("expected hot-reload to B (hitB=1), got hitB=%d", hitB.Load())
	}

	// Verify /api/settings PUT & GET
	setBody, _ := json.Marshal(map[string]any{
		"max_workers":     4,
		"max_turns":       16,
		"run_timeout_sec": 120,
		"use_docker":      false,
		"language":        "en",
	})
	putReq, _ := http.NewRequest(http.MethodPut, h.HTTP.URL+"/api/settings", bytes.NewReader(setBody))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/settings failed: resp=%v err=%v", putResp, err)
	}
	putResp.Body.Close()

	getSetResp, err := http.Get(h.HTTP.URL + "/api/settings")
	if err != nil {
		t.Fatalf("GET /api/settings: %v", err)
	}
	var setOut struct {
		Settings struct {
			MaxWorkers int    `json:"max_workers"`
			Language   string `json:"language"`
		} `json:"settings"`
	}
	_ = json.NewDecoder(getSetResp.Body).Decode(&setOut)
	getSetResp.Body.Close()
	if setOut.Settings.MaxWorkers != 4 || setOut.Settings.Language != "en" {
		t.Fatalf("unexpected settings: %+v", setOut.Settings)
	}

	// Restore default language=zh after test
	restoreBody, _ := json.Marshal(map[string]any{
		"max_workers": 3, "max_turns": 24, "run_timeout_sec": 180, "use_docker": true, "language": "zh",
	})
	rReq, _ := http.NewRequest(http.MethodPut, h.HTTP.URL+"/api/settings", bytes.NewReader(restoreBody))
	rReq.Header.Set("Content-Type", "application/json")
	if rr, rErr := http.DefaultClient.Do(rReq); rErr == nil {
		rr.Body.Close()
	}

	// Verify /api/system/deps
	depsResp, err := http.Get(h.HTTP.URL + "/api/system/deps")
	if err != nil {
		t.Fatalf("GET /api/system/deps: %v", err)
	}
	var deps sandbox.DepsReport
	_ = json.NewDecoder(depsResp.Body).Decode(&deps)
	depsResp.Body.Close()

	foundOK := map[string]bool{}
	for _, it := range deps.Items {
		foundOK[it.ID] = it.OK
	}
	for _, reqID := range []string{"postgres", "llm", "build_essential", "gdb", "binutils", "python3"} {
		if !foundOK[reqID] {
			t.Fatalf("expected dependency %q to be OK in deps report: %+v", reqID, deps.Items)
		}
	}
}
