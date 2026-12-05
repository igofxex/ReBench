package agent

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"rebench/db"
)

// DynamicProvider resolves the currently active LLM profile from PostgreSQL on
// every Stream call so changes made in the Web UI take effect immediately without restart.
type DynamicProvider struct {
	DB       *db.DB
	Fallback LLMProvider
}

// NewDynamicProvider wraps database + optional env fallback into a live hot-reloading LLMProvider.
func NewDynamicProvider(database *db.DB, fallback LLMProvider) *DynamicProvider {
	return &DynamicProvider{DB: database, Fallback: fallback}
}

func (d *DynamicProvider) resolve(ctx context.Context) (LLMProvider, string, int, error) {
	if d.DB != nil {
		p, err := d.DB.GetActiveLLMProfile(ctx)
		if err == nil && p != nil && strings.TrimSpace(p.APIKey) != "" {
			prov, bErr := BuildProviderFromProfile(*p)
			if bErr != nil {
				return nil, "", 0, bErr
			}
			return prov, p.Model, p.MaxTokens, nil
		}
	}
	if d.Fallback != nil {
		return d.Fallback, "", 0, nil
	}
	return nil, "", 0, fmt.Errorf("未配置激活的 LLM（请在「系统 -> LLM 配置」页面添加并激活 API Key）")
}

// Stream resolves the active LLM provider dynamically and delegates streaming.
func (d *DynamicProvider) Stream(ctx context.Context, req LLMRequest, onEvent func(StreamEvent)) (*LLMResponse, error) {
	prov, model, maxTok, err := d.resolve(ctx)
	if err != nil {
		return nil, err
	}
	if model != "" {
		req.Model = model
	}
	if maxTok > 0 && req.MaxTokens == 0 {
		req.MaxTokens = maxTok
	}
	return prov.Stream(ctx, req, onEvent)
}

// HasActiveLLM reports whether an active DB profile with an API key or fallback provider exists.
func (d *DynamicProvider) HasActiveLLM(ctx context.Context) bool {
	if d.DB != nil {
		if p, err := d.DB.GetActiveLLMProfile(ctx); err == nil && p != nil && strings.TrimSpace(p.APIKey) != "" {
			return true
		}
	}
	return d.Fallback != nil
}

// BuildProviderFromProfile constructs an OpenAI Chat Completions, OpenAI Responses, or Anthropic streaming provider from a DB profile.
func BuildProviderFromProfile(p db.LLMProfile) (LLMProvider, error) {
	if strings.TrimSpace(p.APIKey) == "" {
		return nil, fmt.Errorf("API Key is empty")
	}
	switch db.NormalizeLLMProvider(p.Provider) {
	case "anthropic":
		return NewAnthropicProvider(p.APIKey, p.BaseURL, p.Model), nil
	case "openai_responses":
		return NewOpenAIResponsesProvider(p.APIKey, p.BaseURL, p.Model), nil
	default:
		return NewOpenAIProvider(p.APIKey, p.BaseURL, p.Model), nil
	}
}

// TestLLMProfile verifies live connectivity to a profile using a minimal single-turn probe.
func TestLLMProfile(ctx context.Context, p db.LLMProfile) (string, time.Duration, error) {
	prov, err := BuildProviderFromProfile(p)
	if err != nil {
		return "", 0, err
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	start := time.Now()
	resp, err := prov.Stream(tctx, LLMRequest{
		Model:     p.Model,
		MaxTokens: 128,
		Messages:  []Message{{Role: "user", Content: "Reply with exactly: OK"}},
	}, nil)
	elapsed := time.Since(start)
	if err != nil {
		return "", elapsed, err
	}
	return strings.TrimSpace(resp.Text), elapsed, nil
}

// ClaudeCodeProvider resolves the built-in Claude Code conversational endpoint
// (Anthropic /v1/messages at settings.ClaudeCodeBaseURL, reusing the active LLM API key).
type ClaudeCodeProvider struct {
	DB       *db.DB
	Fallback LLMProvider
}

// NewClaudeCodeProvider constructs a live Anthropic-protocol provider for the built-in Claude Code Agent.
func NewClaudeCodeProvider(database *db.DB, fallback LLMProvider) *ClaudeCodeProvider {
	return &ClaudeCodeProvider{DB: database, Fallback: fallback}
}

// ResolveEndpoint returns the active baseURL, model, apiKey, and whether an API key is available.
func (c *ClaudeCodeProvider) ResolveEndpoint(ctx context.Context) (baseURL, model, apiKey string, ok bool) {
	if c.DB != nil {
		if st, err := c.DB.GetAppSettings(ctx); err == nil {
			if strings.TrimSpace(st.ClaudeCodeBaseURL) != "" {
				baseURL = strings.TrimSpace(st.ClaudeCodeBaseURL)
			}
			model = strings.TrimSpace(st.ClaudeCodeModel)
		}
		if p, err := c.DB.GetActiveLLMProfile(ctx); err == nil && p != nil && strings.TrimSpace(p.APIKey) != "" {
			apiKey = strings.TrimSpace(p.APIKey)
			if model == "" {
				model = strings.TrimSpace(p.Model)
			}
		}
	}
	if baseURL == "" {
		if u := strings.TrimSpace(os.Getenv("REBENCH_CLAUDE_BASE_URL")); u != "" {
			baseURL = u
		} else if u := strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")); u != "" {
			baseURL = u
		}
	}
	if apiKey == "" {
		for _, envName := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
			if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
				apiKey = v
				break
			}
		}
	}
	if model == "" {
		if m := strings.TrimSpace(os.Getenv("REBENCH_CLAUDE_MODEL")); m != "" {
			model = m
		} else if m := strings.TrimSpace(os.Getenv("REBENCH_MODEL")); m != "" {
			model = m
		} else {
			model = defaultAnthropicModel
		}
	}
	return baseURL, model, apiKey, apiKey != "" && baseURL != ""
}

// Stream implements LLMProvider for Claude Code via Anthropic Messages API.
func (c *ClaudeCodeProvider) Stream(ctx context.Context, req LLMRequest, onEvent func(StreamEvent)) (*LLMResponse, error) {
	baseURL, model, apiKey, ok := c.ResolveEndpoint(ctx)
	if !ok {
		if c.Fallback != nil {
			return c.Fallback.Stream(ctx, req, onEvent)
		}
		if baseURL == "" {
			return nil, fmt.Errorf("未配置 Claude Code Base URL（请在「系统 -> 系统设置」填写 Anthropic Messages URL）")
		}
		return nil, fmt.Errorf("未检测到可用 API Key（请在「系统 -> LLM 配置」添加并激活一个 API Key）")
	}
	if model != "" {
		req.Model = model
	}
	if req.MaxTokens == 0 {
		req.MaxTokens = 8192
	}
	prov := NewAnthropicProvider(apiKey, baseURL, model)
	return prov.Stream(ctx, req, onEvent)
}

// TestClaudeCodeProvider tests live Anthropic /v1/messages connectivity for the Claude Code Agent.
func TestClaudeCodeProvider(ctx context.Context, database *db.DB) (reply, baseURL, model string, dur time.Duration, err error) {
	ccp := NewClaudeCodeProvider(database, nil)
	baseURL, model, apiKey, ok := ccp.ResolveEndpoint(ctx)
	if !ok {
		if baseURL == "" {
			return "", baseURL, model, 0, fmt.Errorf("Claude Code Endpoint URL is not configured (set in System -> Settings)")
		}
		return "", baseURL, model, 0, fmt.Errorf("no configured API key available")
	}
	prov := NewAnthropicProvider(apiKey, baseURL, model)
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	start := time.Now()
	resp, sErr := prov.Stream(tctx, LLMRequest{
		Model:     model,
		MaxTokens: 16,
		Messages:  []Message{{Role: "user", Content: "Reply with exactly: OK"}},
	}, nil)
	elapsed := time.Since(start)
	if sErr != nil {
		return "", baseURL, model, elapsed, sErr
	}
	return strings.TrimSpace(resp.Text), baseURL, model, elapsed, nil
}
