"use client";

import React, { useCallback, useEffect, useState } from "react";
import {
  Brain,
  CheckCircle2,
  Edit3,
  KeyRound,
  Loader2,
  PlugZap,
  Plus,
  RefreshCw,
  Save,
  Star,
  Trash2,
  X,
  XCircle,
} from "lucide-react";
import {
  activateLLMProfile,
  deleteLLMProfile,
  listLLMProfiles,
  testLLMProfile,
  upsertLLMProfile,
} from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import type { LLMProfile, TestLLMProfileResult } from "@/lib/types";
import { useAppStatus } from "@/components/app-shell";
import { ModalPortal } from "@/components/modal-portal";

type LLMProviderType = "openai" | "openai_responses" | "anthropic";

function normalizeProvider(raw: string): LLMProviderType {
  if (raw === "anthropic") return "anthropic";
  if (raw === "openai_responses" || raw === "responses" || raw === "openai-responses") {
    return "openai_responses";
  }
  return "openai";
}

function defaultBaseURLForProvider(provider: LLMProviderType): string {
  switch (provider) {
    case "anthropic":
      return "https://api.anthropic.com";
    case "openai_responses":
      return "https://api.openai.com/v1/responses";
    default:
      return "https://api.openai.com/v1";
  }
}

interface LLMPreset {
  id: string;
  label: string;
  name: string;
  provider: LLMProviderType;
  base_url: string;
  model: string;
  max_tokens: number;
}

const PRESETS: LLMPreset[] = [
  {
    id: "openai",
    label: "OpenAI GPT-4o (Chat)",
    name: "OpenAI GPT-4o",
    provider: "openai",
    base_url: "https://api.openai.com/v1",
    model: "gpt-4o",
    max_tokens: 8192,
  },
  {
    id: "openai_responses",
    label: "OpenAI Responses API",
    name: "OpenAI Responses",
    provider: "openai_responses",
    base_url: "https://api.openai.com/v1/responses",
    model: "gpt-4.1",
    max_tokens: 8192,
  },
  {
    id: "anthropic",
    label: "Anthropic Claude Sonnet",
    name: "Claude Sonnet",
    provider: "anthropic",
    base_url: "https://api.anthropic.com",
    model: "claude-sonnet-4-20250514",
    max_tokens: 8192,
  },
  {
    id: "deepseek",
    label: "DeepSeek",
    name: "DeepSeek Chat",
    provider: "openai",
    base_url: "https://api.deepseek.com/v1",
    model: "deepseek-chat",
    max_tokens: 8192,
  },
  {
    id: "qwen",
    label: "Qwen / DashScope",
    name: "Qwen Max",
    provider: "openai",
    base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1",
    model: "qwen-max",
    max_tokens: 8192,
  },
  {
    id: "kimi",
    label: "Kimi / Moonshot",
    name: "Moonshot Kimi",
    provider: "openai",
    base_url: "https://api.moonshot.cn/v1",
    model: "moonshot-v1-128k",
    max_tokens: 8192,
  },
  {
    id: "custom",
    label: "Custom OpenAI-Compatible",
    name: "Custom LLM",
    provider: "openai",
    base_url: "http://127.0.0.1:11434/v1",
    model: "qwen2.5-coder:32b",
    max_tokens: 8192,
  },
];

export default function LLMConfigPage() {
  const { t } = useI18n();
  const { refreshStatus } = useAppStatus();

  const [profiles, setProfiles] = useState<LLMProfile[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [testingMap, setTestingMap] = useState<Record<number, boolean>>({});
  const [testResults, setTestResults] = useState<Record<number, TestLLMProfileResult>>({});
  const [activatingId, setActivatingId] = useState<number | null>(null);
  const [deletingId, setDeletingId] = useState<number | null>(null);

  // Drawer / Modal form state
  const [formOpen, setFormOpen] = useState(false);
  const [editingId, setEditingId] = useState<number | undefined>(undefined);
  const [name, setName] = useState("");
  const [provider, setProvider] = useState<LLMProviderType>("openai");
  const [baseUrl, setBaseUrl] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [model, setModel] = useState("");
  const [maxTokens, setMaxTokens] = useState(8192);
  const [isActive, setIsActive] = useState(true);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  const loadProfiles = useCallback(async () => {
    setLoading(true);
    try {
      const data = await listLLMProfiles();
      setProfiles(data.profiles);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load LLM profiles");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadProfiles();
  }, [loadProfiles]);

  const openNewForm = (preset?: LLMPreset) => {
    setEditingId(undefined);
    setName(preset?.name ?? "");
    setProvider(preset?.provider ?? "openai");
    setBaseUrl(preset?.base_url ?? "https://api.openai.com/v1");
    setApiKey("");
    setModel(preset?.model ?? "");
    setMaxTokens(preset?.max_tokens ?? 8192);
    setIsActive(profiles.length === 0 ? true : false);
    setSaveError(null);
    setFormOpen(true);
  };

  const openEditForm = (p: LLMProfile) => {
    setEditingId(p.id);
    setName(p.name);
    setProvider(normalizeProvider(p.provider));
    setBaseUrl(p.base_url);
    setApiKey("");
    setModel(p.model);
    setMaxTokens(p.max_tokens || 8192);
    setIsActive(p.is_active);
    setSaveError(null);
    setFormOpen(true);
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    setSaveError(null);
    try {
      await upsertLLMProfile({
        id: editingId,
        name: name.trim(),
        provider,
        base_url: baseUrl.trim(),
        api_key: apiKey.trim(),
        model: model.trim(),
        max_tokens: Number(maxTokens) || 8192,
        is_active: isActive,
      });
      setFormOpen(false);
      await loadProfiles();
      await refreshStatus();
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : "Failed to save profile");
    } finally {
      setSaving(false);
    }
  };

  const handleActivate = async (id: number) => {
    setActivatingId(id);
    setError(null);
    try {
      await activateLLMProfile(id);
      await loadProfiles();
      await refreshStatus();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to activate profile");
    } finally {
      setActivatingId(null);
    }
  };

  const handleTest = async (id: number) => {
    setTestingMap((prev) => ({ ...prev, [id]: true }));
    try {
      const res = await testLLMProfile(id);
      setTestResults((prev) => ({ ...prev, [id]: res }));
    } catch (err) {
      setTestResults((prev) => ({
        ...prev,
        [id]: {
          ok: false,
          latency_ms: 0,
          error: err instanceof Error ? err.message : "Connectivity test failed",
        },
      }));
    } finally {
      setTestingMap((prev) => ({ ...prev, [id]: false }));
    }
  };

  const handleDelete = async (id: number) => {
    if (!window.confirm(t("llm.deleteConfirm"))) return;
    setDeletingId(id);
    setError(null);
    try {
      await deleteLLMProfile(id);
      await loadProfiles();
      await refreshStatus();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to delete profile");
    } finally {
      setDeletingId(null);
    }
  };

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">{t("llm.title")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{t("llm.desc")}</p>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => void loadProfiles()}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-accent transition-colors cursor-pointer"
          >
            <RefreshCw className="h-3.5 w-3.5" />
            {t("common.refresh")}
          </button>
          <button
            type="button"
            onClick={() => openNewForm()}
            className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 transition-opacity cursor-pointer"
          >
            <Plus className="h-3.5 w-3.5" />
            {t("llm.addProfile")}
          </button>
        </div>
      </div>

      {/* Quick Presets Bar */}
      <section className="rounded-xl border border-border bg-card p-4 shadow-xs space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
            {t("llm.presetsTitle")}
          </h2>
          <span className="text-xs text-muted-foreground">{t("llm.presetsDesc")}</span>
        </div>
        <div className="flex flex-wrap gap-2">
          {PRESETS.map((preset) => (
            <button
              key={preset.id}
              type="button"
              onClick={() => openNewForm(preset)}
              className="inline-flex items-center gap-1.5 rounded-md border border-border bg-background px-3 py-1.5 text-xs font-medium hover:border-ring hover:bg-accent transition-colors cursor-pointer"
            >
              <Plus className="h-3 w-3 text-muted-foreground" />
              <span>{preset.label}</span>
              <span className="font-mono text-[10px] text-muted-foreground">({preset.provider})</span>
            </button>
          ))}
        </div>
      </section>

      {error && (
        <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-700 dark:text-rose-300">
          {error}
        </div>
      )}

      {/* Profile Cards */}
      {loading && profiles.length === 0 ? (
        <div className="flex items-center justify-center py-16 text-xs text-muted-foreground">
          <Loader2 className="mr-2 h-4 w-4 animate-spin" />
          {t("common.loading")}
        </div>
      ) : profiles.length === 0 ? (
        <div className="flex flex-col items-center justify-center rounded-xl border border-dashed border-border bg-card px-6 py-16 text-center">
          <Brain className="mb-3 h-8 w-8 text-muted-foreground/50" />
          <p className="text-sm font-medium">{t("llm.emptyTitle")}</p>
          <p className="mt-1 max-w-md text-xs text-muted-foreground">{t("llm.emptyDesc")}</p>
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
          {profiles.map((p) => {
            const testing = Boolean(testingMap[p.id]);
            const testRes = testResults[p.id];
            const activating = activatingId === p.id;
            const deleting = deletingId === p.id;

            return (
              <div
                key={p.id}
                className={`flex flex-col justify-between rounded-xl border bg-card p-4 shadow-xs transition-colors ${
                  p.is_active ? "border-emerald-500/60 ring-1 ring-emerald-500/20" : "border-border"
                }`}
              >
                <div className="space-y-3">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate text-sm font-semibold">{p.name}</span>
                        <span
                          className={`rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase ${
                            p.provider === "anthropic"
                              ? "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300"
                              : p.provider === "openai_responses"
                                ? "border-violet-500/40 bg-violet-500/10 text-violet-700 dark:text-violet-300"
                                : "border-sky-500/40 bg-sky-500/10 text-sky-700 dark:text-sky-300"
                          }`}
                        >
                          {p.provider === "anthropic"
                            ? "Anthropic"
                            : p.provider === "openai_responses"
                              ? "Responses"
                              : "OpenAI"}
                        </span>
                      </div>
                      <div className="mt-1 truncate font-mono text-xs text-foreground">{p.model}</div>
                    </div>

                    {p.is_active && (
                      <span className="inline-flex items-center gap-1 rounded-full border border-emerald-500/40 bg-emerald-500/10 px-2 py-0.5 font-mono text-[10px] font-semibold text-emerald-700 dark:text-emerald-300 shrink-0">
                        <Star className="h-3 w-3 fill-current" />
                        {t("llm.activeBadge")}
                      </span>
                    )}
                  </div>

                  <div className="space-y-1 rounded-md border border-border bg-muted/30 p-2.5 font-mono text-[11px] text-muted-foreground">
                    <div className="truncate" title={p.base_url}>
                      URL: <span className="text-foreground">{p.base_url || "(default)"}</span>
                    </div>
                    <div className="flex items-center justify-between gap-2">
                      <span className="flex items-center gap-1">
                        <KeyRound className="h-3 w-3" />
                        {p.api_key_hint ? (
                          <span className="text-emerald-700 dark:text-emerald-300">{p.api_key_hint}</span>
                        ) : (
                          <span className="text-amber-600 dark:text-amber-400">{t("llm.form.keyMissing")}</span>
                        )}
                      </span>
                      <span>max_tokens: {p.max_tokens}</span>
                    </div>
                  </div>

                  {testRes && (
                    <div
                      className={`rounded-md border px-2.5 py-2 font-mono text-[11px] ${
                        testRes.ok
                          ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-200"
                          : "border-rose-500/40 bg-rose-500/10 text-rose-800 dark:text-rose-200"
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2 font-semibold">
                        <span className="flex items-center gap-1">
                          {testRes.ok ? <CheckCircle2 className="h-3.5 w-3.5" /> : <XCircle className="h-3.5 w-3.5" />}
                          {testRes.ok ? t("llm.testOk") : t("llm.testFail")}
                        </span>
                        <span>
                          {t("llm.latency")}: {testRes.latency_ms} ms
                        </span>
                      </div>
                      {(testRes.reply || testRes.error) && (
                        <div className="mt-1 break-all text-[11px] opacity-90">{testRes.reply || testRes.error}</div>
                      )}
                    </div>
                  )}
                </div>

                {/* Actions */}
                <div className="mt-4 flex flex-wrap items-center justify-between gap-2 border-t border-border pt-3">
                  <div className="flex items-center gap-1.5">
                    {!p.is_active && (
                      <button
                        type="button"
                        disabled={activating}
                        onClick={() => void handleActivate(p.id)}
                        className="inline-flex items-center gap-1 rounded-md bg-primary px-2.5 py-1.5 text-xs font-medium text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
                      >
                        {activating ? <Loader2 className="h-3 w-3 animate-spin" /> : <Star className="h-3 w-3" />}
                        {activating ? t("llm.activating") : t("llm.activate")}
                      </button>
                    )}

                    <button
                      type="button"
                      disabled={testing}
                      onClick={() => void handleTest(p.id)}
                      className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2.5 py-1.5 text-xs font-medium hover:bg-accent disabled:opacity-50 cursor-pointer"
                    >
                      {testing ? <Loader2 className="h-3 w-3 animate-spin" /> : <PlugZap className="h-3 w-3" />}
                      {testing ? t("llm.testing") : t("llm.test")}
                    </button>
                  </div>

                  <div className="flex items-center gap-1">
                    <button
                      type="button"
                      onClick={() => openEditForm(p)}
                      title={t("common.edit")}
                      className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
                    >
                      <Edit3 className="h-3.5 w-3.5" />
                    </button>
                    <button
                      type="button"
                      disabled={deleting}
                      onClick={() => void handleDelete(p.id)}
                      title={t("common.delete")}
                      className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-rose-600 dark:text-rose-400 hover:bg-rose-500/10 disabled:opacity-50 cursor-pointer"
                    >
                      {deleting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                    </button>
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      )}

      {/* Add / Edit Modal */}
      {formOpen && (
        <ModalPortal>
          <div className="fixed inset-0 z-50 flex items-center justify-center overflow-y-auto bg-black/60 p-4 backdrop-blur-xs">
            <div className="my-auto w-full max-w-lg max-h-[calc(100vh-2rem)] overflow-y-auto rounded-xl border border-border bg-card p-5 text-card-foreground shadow-xl">
              <div className="mb-4 flex items-center justify-between border-b border-border pb-3">
                <h2 className="text-base font-semibold">
                  {editingId ? t("llm.editProfile") : t("llm.addProfile")}
                </h2>
                <button
                  type="button"
                  onClick={() => setFormOpen(false)}
                  className="rounded-md p-1 text-muted-foreground hover:bg-accent cursor-pointer"
                >
                  <X className="h-4 w-4" />
                </button>
              </div>

              <form onSubmit={handleSave} className="space-y-3.5">
                <div>
                  <label className="mb-1 block text-xs font-medium">{t("llm.form.name")}</label>
                  <input
                    type="text"
                    required
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder={t("llm.form.namePlaceholder")}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 text-sm focus:border-ring focus:outline-none"
                  />
                </div>

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <div>
                    <label className="mb-1 block text-xs font-medium">{t("llm.form.provider")}</label>
                    <select
                      value={provider}
                      onChange={(e) => {
                        const next = normalizeProvider(e.target.value);
                        setProvider(next);
                        const trimmed = baseUrl.trim();
                        if (
                          !trimmed ||
                          trimmed === "https://api.openai.com/v1" ||
                          trimmed === "https://api.openai.com/v1/responses" ||
                          trimmed === "https://api.anthropic.com"
                        ) {
                          setBaseUrl(defaultBaseURLForProvider(next));
                        }
                      }}
                      className="w-full rounded-md border border-input bg-background px-3 py-2 text-sm focus:border-ring focus:outline-none"
                    >
                      <option value="openai">OpenAI Chat Completions</option>
                      <option value="openai_responses">OpenAI Responses API</option>
                      <option value="anthropic">Anthropic Messages</option>
                    </select>
                  </div>

                  <div>
                    <label className="mb-1 block text-xs font-medium">{t("llm.form.maxTokens")}</label>
                    <input
                      type="number"
                      min={256}
                      max={200000}
                      value={maxTokens}
                      onChange={(e) => setMaxTokens(Number(e.target.value) || 8192)}
                      className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-sm focus:border-ring focus:outline-none"
                    />
                  </div>
                </div>

                <div>
                  <label className="mb-1 block text-xs font-medium">{t("llm.form.baseUrl")}</label>
                  <input
                    type="text"
                    value={baseUrl}
                    onChange={(e) => setBaseUrl(e.target.value)}
                    placeholder={defaultBaseURLForProvider(provider)}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  />
                </div>

                <div>
                  <label className="mb-1 block text-xs font-medium">{t("llm.form.model")}</label>
                  <input
                    type="text"
                    required
                    value={model}
                    onChange={(e) => setModel(e.target.value)}
                    placeholder={t("llm.form.modelPlaceholder")}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  />
                </div>

                <div>
                  <label className="mb-1 block text-xs font-medium">{t("llm.form.apiKey")}</label>
                  <input
                    type="password"
                    value={apiKey}
                    onChange={(e) => setApiKey(e.target.value)}
                    placeholder={editingId ? t("llm.form.apiKeyEditPlaceholder") : t("llm.form.apiKeyNewPlaceholder")}
                    className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
                  />
                </div>

                <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={isActive}
                    onChange={(e) => setIsActive(e.target.checked)}
                    className="h-4 w-4 rounded border-input accent-primary"
                  />
                  <span>{t("llm.form.setActive")}</span>
                </label>

                {saveError && (
                  <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300">
                    {saveError}
                  </div>
                )}

                <div className="flex items-center justify-end gap-2 border-t border-border pt-3">
                  <button
                    type="button"
                    onClick={() => setFormOpen(false)}
                    className="rounded-md border border-border bg-background px-3 py-1.5 text-xs font-medium hover:bg-accent cursor-pointer"
                  >
                    {t("common.cancel")}
                  </button>
                  <button
                    type="submit"
                    disabled={saving}
                    className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
                  >
                    {saving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}
                    {saving ? t("common.saving") : t("common.save")}
                  </button>
                </div>
              </form>
            </div>
          </div>
        </ModalPortal>
      )}
    </div>
  );
}
