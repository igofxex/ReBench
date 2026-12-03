"use client";

import React, { useCallback, useEffect, useState } from "react";
import { ArrowRightLeft, CheckCircle2, Database, Loader2, RefreshCw, Save, Settings2, Sparkles, XCircle } from "lucide-react";
import {
  getSettings,
  getSystemDBStatus,
  inspectLegacyDB,
  migrateLegacyDB,
  testClaudeCodeConnection,
  updateSettings,
} from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import type { AppSettings, DBInspectReport, DBMigrateReport, TestClaudeCodeResult } from "@/lib/types";

export default function SystemSettingsPage() {
  const { setLang, t } = useI18n();

  const [form, setForm] = useState<AppSettings>({
    max_workers: 3,
    max_turns: 200,
    unlimited_turns: false,
    run_timeout_sec: 900,
    use_docker: true,
    language: "zh",
    permission_mode: "balanced",
    claude_code_base_url: "",
    claude_code_model: "",
  });
  const [testingCc, setTestingCc] = useState(false);
  const [ccTestResult, setCcTestResult] = useState<TestClaudeCodeResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [savedNotice, setSavedNotice] = useState(false);

  const [dbStatus, setDbStatus] = useState<DBInspectReport | null>(null);
  const [sourceDSN, setSourceDSN] = useState("");
  const [migMode, setMigMode] = useState<"replace" | "merge">("replace");
  const [inspectingDB, setInspectingDB] = useState(false);
  const [migratingDB, setMigratingDB] = useState(false);
  const [sourceInspect, setSourceInspect] = useState<DBInspectReport | null>(null);
  const [migrateResult, setMigrateResult] = useState<DBMigrateReport | null>(null);
  const [migrateError, setMigrateError] = useState<string | null>(null);

  const loadSettings = useCallback(async () => {
    setLoading(true);
    try {
      const [data, status] = await Promise.all([
        getSettings(),
        getSystemDBStatus().catch(() => null),
      ]);
      setForm(data);
      if (status) {
        setDbStatus(status);
        if ((status.tables?.tasks ?? 0) > 0) {
          setMigMode("merge");
        }
      }
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load settings");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadSettings();
  }, [loadSettings]);

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    setError(null);
    setSavedNotice(false);
    try {
      const saved = await updateSettings({
        max_workers: Math.max(1, Number(form.max_workers) || 1),
        max_turns: form.unlimited_turns ? 0 : Math.max(1, Number(form.max_turns) || 200),
        unlimited_turns: Boolean(form.unlimited_turns),
        run_timeout_sec: Math.max(10, Number(form.run_timeout_sec) || 900),
        use_docker: Boolean(form.use_docker),
        language: form.language === "en" ? "en" : "zh",
        permission_mode: form.permission_mode || "balanced",
        claude_code_base_url: (form.claude_code_base_url || "").trim(),
        claude_code_model: (form.claude_code_model || "").trim(),
      });
      setForm(saved);
      setLang(saved.language === "en" ? "en" : "zh", false);
      setSavedNotice(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to update settings");
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">{t("settings.title")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{t("settings.desc")}</p>
        </div>
        <button
          type="button"
          onClick={() => void loadSettings()}
          className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-accent transition-colors cursor-pointer"
        >
          <RefreshCw className="h-3.5 w-3.5" />
          {t("common.refresh")}
        </button>
      </div>

      {error && (
        <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-700 dark:text-rose-300">
          {error}
        </div>
      )}

      {savedNotice && (
        <div className="flex items-center gap-2 rounded-md border border-emerald-500/40 bg-emerald-500/10 px-4 py-2.5 text-xs font-medium text-emerald-800 dark:text-emerald-200">
          <CheckCircle2 className="h-4 w-4 text-emerald-500" />
          {t("settings.saveSuccess")}
        </div>
      )}

      {loading ? (
        <div className="flex items-center justify-center py-16 text-xs text-muted-foreground">
          <Loader2 className="mr-2 h-4 w-4 animate-spin" />
          {t("common.loading")}
        </div>
      ) : (
        <form
          onSubmit={handleSave}
          className="max-w-2xl rounded-xl border border-border bg-card p-6 text-card-foreground shadow-xs space-y-5"
        >
          <div className="flex items-center gap-2 border-b border-border pb-3">
            <Settings2 className="h-4 w-4 text-muted-foreground" />
            <span className="text-sm font-semibold">{t("settings.title")}</span>
          </div>

          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium">{t("settings.maxWorkers")}</label>
              <input
                type="number"
                min={1}
                max={32}
                value={form.max_workers}
                onChange={(e) => setForm((f) => ({ ...f, max_workers: Number(e.target.value) || 1 }))}
                className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-sm focus:border-ring focus:outline-none"
              />
              <p className="mt-1 text-[11px] text-muted-foreground">{t("settings.maxWorkersHint")}</p>
            </div>

            <div>
              <label className="mb-1 block text-xs font-medium">{t("settings.maxTurns")}</label>
              <input
                type="number"
                min={1}
                max={5000}
                disabled={Boolean(form.unlimited_turns)}
                value={form.unlimited_turns ? 0 : form.max_turns}
                onChange={(e) => setForm((f) => ({ ...f, max_turns: Number(e.target.value) || 1 }))}
                className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-sm focus:border-ring focus:outline-none disabled:opacity-50"
              />
              <p className="mt-1 text-[11px] text-muted-foreground">{t("settings.maxTurnsHint")}</p>
              <label className="mt-2 flex items-start gap-2 cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={Boolean(form.unlimited_turns)}
                  onChange={(e) =>
                    setForm((f) => ({
                      ...f,
                      unlimited_turns: e.target.checked,
                      max_turns: e.target.checked ? 0 : f.max_turns > 0 ? f.max_turns : 200,
                    }))
                  }
                  className="mt-0.5 h-4 w-4 rounded border-input accent-primary"
                />
                <div>
                  <div className="text-xs font-medium">{t("settings.unlimitedTurns")}</div>
                  <p className="text-[11px] text-muted-foreground">{t("settings.unlimitedTurnsHint")}</p>
                </div>
              </label>
            </div>
          </div>

          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div>
              <label className="mb-1 block text-xs font-medium">{t("settings.timeout")}</label>
              <input
                type="number"
                min={10}
                max={86400}
                value={form.run_timeout_sec}
                onChange={(e) => setForm((f) => ({ ...f, run_timeout_sec: Number(e.target.value) || 60 }))}
                className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-sm focus:border-ring focus:outline-none"
              />
              <p className="mt-1 text-[11px] text-muted-foreground">{t("settings.timeoutHint")}</p>
            </div>

            <div>
              <label className="mb-1 block text-xs font-medium">{t("settings.language")}</label>
              <select
                value={form.language === "en" ? "en" : "zh"}
                onChange={(e) => setForm((f) => ({ ...f, language: e.target.value }))}
                className="w-full rounded-md border border-input bg-background px-3 py-2 text-sm focus:border-ring focus:outline-none"
              >
                <option value="zh">{t("settings.langZh")}</option>
                <option value="en">{t("settings.langEn")}</option>
              </select>
              <p className="mt-1 text-[11px] text-muted-foreground">{t("settings.languageHint")}</p>
            </div>
          </div>

          <div className="rounded-lg border border-border bg-muted/30 p-3.5 space-y-2.5">
            <div>
              <div className="text-xs font-semibold">{t("perm.title")}</div>
              <p className="mt-0.5 text-[11px] text-muted-foreground">{t("perm.desc")}</p>
            </div>
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
              {(
                [
                  { id: "full_auto", title: t("perm.fullAuto"), desc: t("perm.fullAutoDesc") },
                  { id: "balanced", title: t("perm.balanced"), desc: t("perm.balancedDesc") },
                  { id: "strict", title: t("perm.strict"), desc: t("perm.strictDesc") },
                ] as const
              ).map((opt) => {
                const active = (form.permission_mode || "balanced") === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    onClick={() => setForm((f) => ({ ...f, permission_mode: opt.id }))}
                    className={`rounded-lg border p-2.5 text-left transition-all cursor-pointer ${
                      active
                        ? "border-primary bg-accent text-accent-foreground ring-1 ring-primary/30"
                        : "border-border bg-card hover:bg-accent/50"
                    }`}
                  >
                    <div className="text-xs font-semibold">{opt.title}</div>
                    <p className="mt-1 text-[11px] text-muted-foreground leading-snug">{opt.desc}</p>
                  </button>
                );
              })}
            </div>
          </div>

          <div className="rounded-lg border border-teal-500/30 bg-teal-50/40 dark:bg-teal-500/10 p-3.5 space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Sparkles className="h-4 w-4 text-primary" />
                <span className="text-xs font-semibold">{t("cc.modeClaude")}</span>
              </div>
              <button
                type="button"
                disabled={testingCc}
                onClick={async () => {
                  setTestingCc(true);
                  setCcTestResult(null);
                  try {
                    const res = await testClaudeCodeConnection();
                    setCcTestResult(res);
                  } catch (err) {
                    setCcTestResult({
                      ok: false,
                      base_url: form.claude_code_base_url || "",
                      model: form.claude_code_model || "",
                      latency_ms: 0,
                      error: err instanceof Error ? err.message : "Test failed",
                    });
                  } finally {
                    setTestingCc(false);
                  }
                }}
                className="inline-flex items-center gap-1.5 rounded-md border border-teal-500/40 bg-card px-2.5 py-1 text-[11px] font-medium text-teal-700 dark:text-teal-300 hover:bg-accent cursor-pointer disabled:opacity-50"
              >
                {testingCc ? <Loader2 className="h-3 w-3 animate-spin" /> : <Sparkles className="h-3 w-3" />}
                {t("cc.testConn")}
              </button>
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-medium text-muted-foreground">{t("cc.baseUrl")}</label>
              <input
                type="text"
                value={form.claude_code_base_url ?? ""}
                onChange={(e) => setForm((f) => ({ ...f, claude_code_base_url: e.target.value }))}
                placeholder="https://api.anthropic.com/v1/messages"
                className="w-full rounded-md border border-input bg-background px-3 py-1.5 font-mono text-xs focus:border-ring focus:outline-none"
              />
            </div>
            <div>
              <label className="mb-1 block text-[11px] font-medium text-muted-foreground">{t("cc.model")}</label>
              <input
                type="text"
                value={form.claude_code_model ?? ""}
                onChange={(e) => setForm((f) => ({ ...f, claude_code_model: e.target.value }))}
                placeholder="claude-sonnet-4-20250514 (blank = inherit active)"
                className="w-full rounded-md border border-input bg-background px-3 py-1.5 font-mono text-xs focus:border-ring focus:outline-none"
              />
            </div>
            {ccTestResult && (
              <div
                className={`flex items-center gap-2 rounded border px-2.5 py-1.5 font-mono text-[11px] ${
                  ccTestResult.ok
                    ? "border-emerald-500/40 bg-emerald-50 text-emerald-800 dark:bg-emerald-500/15 dark:text-emerald-200"
                    : "border-rose-500/40 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300"
                }`}
              >
                {ccTestResult.ok ? <CheckCircle2 className="h-3.5 w-3.5 shrink-0" /> : <XCircle className="h-3.5 w-3.5 shrink-0" />}
                <span className="truncate">
                  {ccTestResult.ok
                    ? `OK (${ccTestResult.model} · ${ccTestResult.latency_ms}ms): ${ccTestResult.reply}`
                    : `${ccTestResult.model}: ${ccTestResult.error}`}
                </span>
              </div>
            )}
          </div>

          <div className="rounded-lg border border-border bg-muted/30 p-3.5">
            <label className="flex items-start gap-2.5 cursor-pointer select-none">
              <input
                type="checkbox"
                checked={form.use_docker}
                onChange={(e) => setForm((f) => ({ ...f, use_docker: e.target.checked }))}
                className="mt-0.5 h-4 w-4 rounded border-input accent-primary"
              />
              <div>
                <div className="text-xs font-semibold">{t("settings.useDocker")}</div>
                <p className="mt-0.5 text-[11px] text-muted-foreground">{t("settings.useDockerHint")}</p>
              </div>
            </label>
          </div>

          <div className="flex justify-end border-t border-border pt-4">
            <button
              type="submit"
              disabled={saving}
              className="inline-flex items-center gap-1.5 rounded-md bg-primary px-4 py-2 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {saving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}
              {saving ? t("common.saving") : t("common.save")}
            </button>
          </div>
        </form>
      )}

      {!loading && (
        <section className="max-w-2xl rounded-xl border border-border bg-card p-6 text-card-foreground shadow-xs space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border pb-3">
            <div className="flex items-center gap-2">
              <Database className="h-4 w-4 text-primary" />
              <span className="text-sm font-semibold">{t("dbmig.title")}</span>
            </div>
            {dbStatus && (
              <span className="rounded bg-muted px-2 py-0.5 font-mono text-[11px] text-muted-foreground">
                {t("dbmig.currentDb")}: {dbStatus.database_name} ({dbStatus.total_rows} rows · {dbStatus.version_hint})
              </span>
            )}
          </div>

          <p className="text-xs text-muted-foreground leading-relaxed">{t("dbmig.desc")}</p>

          <div>
            <label className="mb-1 block text-xs font-medium">{t("dbmig.sourceDsn")}</label>
            <input
              type="text"
              value={sourceDSN}
              onChange={(e) => setSourceDSN(e.target.value)}
              placeholder="postgres://rebench:rebench_pass@127.0.0.1:5436/rebench?sslmode=disable"
              className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs focus:border-ring focus:outline-none"
            />
          </div>

          <div className="space-y-1.5">
            <div className="text-xs font-medium">{t("dbmig.mode")}</div>
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
              {(["replace", "merge"] as const).map((m) => {
                const active = migMode === m;
                return (
                  <button
                    key={m}
                    type="button"
                    onClick={() => setMigMode(m)}
                    className={`rounded-lg border p-2.5 text-left transition-all cursor-pointer ${
                      active
                        ? "border-primary bg-accent text-accent-foreground ring-1 ring-primary/30"
                        : "border-border bg-background hover:bg-accent/50"
                    }`}
                  >
                    <div className="text-xs font-semibold">
                      {m === "replace" ? t("dbmig.modeReplace") : t("dbmig.modeMerge")}
                    </div>
                    <p className="mt-1 text-[11px] text-muted-foreground leading-snug">
                      {m === "replace" ? t("dbmig.modeReplaceDesc") : t("dbmig.modeMergeDesc")}
                    </p>
                  </button>
                );
              })}
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={!sourceDSN.trim() || inspectingDB || migratingDB}
              onClick={async () => {
                setInspectingDB(true);
                setMigrateError(null);
                setMigrateResult(null);
                try {
                  const rep = await inspectLegacyDB(sourceDSN.trim());
                  setSourceInspect(rep);
                } catch (err) {
                  setSourceInspect(null);
                  setMigrateError(err instanceof Error ? err.message : "Failed to inspect database");
                } finally {
                  setInspectingDB(false);
                }
              }}
              className="inline-flex items-center gap-1.5 rounded-md border border-border bg-background px-3 py-1.5 text-xs font-medium hover:bg-accent disabled:opacity-50 cursor-pointer"
            >
              {inspectingDB ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Database className="h-3.5 w-3.5" />}
              {inspectingDB ? t("dbmig.inspecting") : t("dbmig.inspect")}
            </button>

            <button
              type="button"
              disabled={!sourceDSN.trim() || inspectingDB || migratingDB}
              onClick={async () => {
                if (migMode === "replace" && !window.confirm(t("dbmig.confirmReplace"))) {
                  return;
                }
                setMigratingDB(true);
                setMigrateError(null);
                try {
                  const res = await migrateLegacyDB(sourceDSN.trim(), migMode, false);
                  setMigrateResult(res);
                  setSourceInspect(res.source);
                  await loadSettings();
                } catch (err) {
                  setMigrateError(err instanceof Error ? err.message : "Database migration failed");
                } finally {
                  setMigratingDB(false);
                }
              }}
              className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3.5 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {migratingDB ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <ArrowRightLeft className="h-3.5 w-3.5" />}
              {migratingDB ? t("dbmig.migrating") : t("dbmig.migrate")}
            </button>
          </div>

          {migrateError && (
            <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300">
              {migrateError}
            </div>
          )}

          {sourceInspect && (
            <div className="rounded-lg border border-border bg-muted/30 p-3 space-y-2 font-mono text-[11px]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-semibold">
                  Source: {sourceInspect.database_name} ({sourceInspect.version_hint})
                </span>
                <span className="text-muted-foreground">total={sourceInspect.total_rows} rows</span>
              </div>
              <div className="flex flex-wrap gap-1.5">
                {Object.entries(sourceInspect.tables)
                  .filter(([, cnt]) => cnt > 0)
                  .map(([tbl, cnt]) => (
                    <span key={tbl} className="rounded bg-background px-1.5 py-0.5 border border-border">
                      {tbl}: {cnt}
                    </span>
                  ))}
              </div>
              {sourceInspect.conflicts && sourceInspect.conflicts.length > 0 && (
                <div className="text-amber-700 dark:text-amber-300">
                  Compatibility items: {sourceInspect.conflicts.join("; ")}
                </div>
              )}
            </div>
          )}

          {migrateResult && (
            <div className="rounded-lg border border-emerald-500/40 bg-emerald-500/10 p-3 space-y-1.5 text-xs text-emerald-900 dark:text-emerald-200">
              <div className="flex items-center gap-2 font-semibold">
                <CheckCircle2 className="h-4 w-4 text-emerald-500" />
                <span>
                  {t("dbmig.done")} ({migrateResult.mode} · {migrateResult.duration_ms}ms · +{migrateResult.backfilled_tokens} token telemetry rows)
                </span>
              </div>
              <div className="flex flex-wrap gap-1.5 font-mono text-[11px]">
                {Object.entries(migrateResult.copied)
                  .filter(([, cnt]) => cnt > 0)
                  .map(([tbl, cnt]) => (
                    <span key={tbl} className="rounded bg-card px-1.5 py-0.5 border border-emerald-500/30">
                      {tbl}: {cnt}
                    </span>
                  ))}
              </div>
            </div>
          )}
        </section>
      )}
    </div>
  );
}
