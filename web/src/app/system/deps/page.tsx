"use client";

import React, { useCallback, useEffect, useState } from "react";
import Link from "next/link";
import {
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  Cpu,
  Hammer,
  Loader2,
  RefreshCw,
  Sparkles,
  Terminal,
  XCircle,
} from "lucide-react";
import { getSystemDeps, repairAllSystemDeps, repairSystemDep } from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import type { AutoCompleteDepsReport, DepsReport, RepairDepResult } from "@/lib/types";
import { useAppStatus } from "@/components/app-shell";

export default function SystemDepsPage() {
  const { t } = useI18n();
  const { refreshStatus } = useAppStatus();

  const [report, setReport] = useState<DepsReport | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [repairingId, setRepairingId] = useState<string | null>(null);
  const [repairingAll, setRepairingAll] = useState(false);
  const [repairLog, setRepairLog] = useState<{ id: string; res: RepairDepResult } | null>(null);
  const [autoReport, setAutoReport] = useState<AutoCompleteDepsReport | null>(null);

  const loadDeps = useCallback(async () => {
    setLoading(true);
    try {
      const data = await getSystemDeps();
      setReport(data);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to check dependencies");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadDeps();
  }, [loadDeps]);

  const handleRepair = async (id: string) => {
    setRepairingId(id);
    setError(null);
    try {
      const res = await repairSystemDep(id);
      setRepairLog({ id, res });
      await loadDeps();
      await refreshStatus();
    } catch (err) {
      setRepairLog({
        id,
        res: {
          ok: false,
          output: "",
          error: err instanceof Error ? err.message : "Repair request failed",
        },
      });
    } finally {
      setRepairingId(null);
    }
  };

  const handleRepairAll = async () => {
    setRepairingAll(true);
    setError(null);
    setAutoReport(null);
    try {
      const res = await repairAllSystemDeps(true);
      setAutoReport(res);
      if (res.report) {
        setReport(res.report);
      } else {
        await loadDeps();
      }
      await refreshStatus();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Auto-completion failed");
    } finally {
      setRepairingAll(false);
    }
  };

  const hasRepairableMissing = Boolean(
    report?.items.some((it) => !it.ok && it.repairable && it.id !== "mcp"),
  );

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">{t("deps.title")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{t("deps.desc")}</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            disabled={loading || repairingAll || repairingId !== null}
            onClick={() => void handleRepairAll()}
            className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3.5 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
          >
            {repairingAll ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Sparkles className="h-3.5 w-3.5" />}
            {repairingAll ? t("deps.repairAllRunning") : t("deps.repairAllBtn")}
          </button>
          <button
            type="button"
            disabled={loading || repairingAll}
            onClick={() => {
              void loadDeps();
              void refreshStatus();
            }}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-accent disabled:opacity-50 transition-colors cursor-pointer"
          >
            {loading ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <RefreshCw className="h-3.5 w-3.5" />}
            {t("common.refresh")}
          </button>
        </div>
      </div>

      {hasRepairableMissing && !repairingAll && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-xs">
          <div className="flex items-center gap-2 text-amber-900 dark:text-amber-200">
            <AlertTriangle className="h-4 w-4 shrink-0 text-amber-500" />
            <span>{t("deps.repairAllHint")}</span>
          </div>
          <button
            type="button"
            disabled={repairingId !== null}
            onClick={() => void handleRepairAll()}
            className="inline-flex items-center gap-1.5 rounded-md bg-amber-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-amber-700 disabled:opacity-50 cursor-pointer shrink-0"
          >
            <Hammer className="h-3.5 w-3.5" />
            {t("deps.repairAllBtn")}
          </button>
        </div>
      )}

      {/* Summary Banner */}
      {report && (
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
          <div className="rounded-xl border border-border bg-card p-4 shadow-xs flex items-center justify-between">
            <div>
              <div className="text-xs text-muted-foreground">{t("common.status")}</div>
              <div
                className={`mt-1 text-base font-semibold ${
                  report.ready ? "text-emerald-600 dark:text-emerald-400" : "text-amber-600 dark:text-amber-400"
                }`}
              >
                {report.ready ? t("deps.overallReady") : t("deps.overallNotReady")}
              </div>
            </div>
            {report.ready ? (
              <CheckCircle2 className="h-6 w-6 text-emerald-500" />
            ) : (
              <AlertTriangle className="h-6 w-6 text-amber-500" />
            )}
          </div>

          <div className="rounded-xl border border-border bg-card p-4 shadow-xs flex items-center justify-between">
            <div>
              <div className="text-xs text-muted-foreground">{t("deps.osInfo")}</div>
              <div className="mt-1 font-mono text-base font-semibold">{report.os}</div>
            </div>
            <Cpu className="h-6 w-6 text-muted-foreground" />
          </div>

          <div className="rounded-xl border border-border bg-card p-4 shadow-xs flex items-center justify-between">
            <div>
              <div className="text-xs text-muted-foreground">{t("deps.wslInfo")}</div>
              <div className="mt-1 font-mono text-sm font-semibold">
                {report.wsl_available
                  ? `${t("deps.wslAvailable")}${report.wsl_distro ? ` (${report.wsl_distro})` : ""}`
                  : t("deps.wslUnavailable")}
              </div>
            </div>
            <Terminal className="h-6 w-6 text-muted-foreground" />
          </div>
        </div>
      )}

      {error && (
        <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-4 py-2.5 font-mono text-xs text-rose-700 dark:text-rose-300">
          {error}
        </div>
      )}

      {autoReport && (
        <section
          className={`rounded-xl border p-4 space-y-3 ${
            autoReport.reboot_required
              ? "border-amber-500/40 bg-amber-500/5"
              : autoReport.ok
                ? "border-emerald-500/40 bg-emerald-500/5"
                : "border-rose-500/40 bg-rose-500/5"
          }`}
        >
          <div className="flex items-center justify-between gap-2 text-xs">
            <span className="font-mono font-semibold">
              {t("deps.repairAllBtn")} —{" "}
              {autoReport.reboot_required ? "REBOOT REQUIRED" : autoReport.ok ? "COMPLETE" : "PARTIAL / ERROR"}
            </span>
            <button
              type="button"
              onClick={() => setAutoReport(null)}
              className="text-muted-foreground hover:text-foreground cursor-pointer"
            >
              {t("common.close")}
            </button>
          </div>
          {autoReport.reboot_required && (
            <div className="rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200">
              {t("deps.rebootNeeded")}
            </div>
          )}
          <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
            {autoReport.steps.map((st) => (
              <div key={st.id} className="rounded-md border border-border bg-card px-3 py-2 text-xs space-y-0.5">
                <div className="flex items-center justify-between gap-2 font-mono">
                  <span className="font-semibold text-foreground">{st.name}</span>
                  <span
                    className={`rounded border px-1.5 py-0.5 text-[10px] uppercase ${
                      st.status === "ok" || st.status === "installed"
                        ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                        : st.status === "skipped"
                          ? "border-border bg-muted text-muted-foreground"
                          : st.status === "reboot_required"
                            ? "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300"
                            : "border-rose-500/40 bg-rose-500/10 text-rose-700 dark:text-rose-300"
                    }`}
                  >
                    {st.status}
                  </span>
                </div>
                <div className="font-mono text-[11px] text-muted-foreground break-all">{st.detail}</div>
              </div>
            ))}
          </div>
          {autoReport.output && (
            <pre className="max-h-56 overflow-auto rounded-md border border-border bg-slate-900 p-3 font-mono text-[11px] text-teal-200 whitespace-pre-wrap break-all">
              {autoReport.output}
            </pre>
          )}
        </section>
      )}

      {/* Repair Live Output Panel */}
      {repairLog && (
        <section
          className={`rounded-xl border p-4 space-y-2 ${
            repairLog.res.ok ? "border-emerald-500/40 bg-emerald-500/5" : "border-rose-500/40 bg-rose-500/5"
          }`}
        >
          <div className="flex items-center justify-between font-mono text-xs">
            <span className="font-semibold">
              {t("deps.repairOutput")} · [{repairLog.id}] — {repairLog.res.ok ? "OK" : "FAILED"}
            </span>
            <button
              type="button"
              onClick={() => setRepairLog(null)}
              className="text-muted-foreground hover:text-foreground cursor-pointer"
            >
              {t("common.close")}
            </button>
          </div>
          {repairLog.res.error && (
            <div className="font-mono text-xs text-rose-600 dark:text-rose-400">{repairLog.res.error}</div>
          )}
          <pre className="max-h-56 overflow-auto rounded-md border border-border bg-slate-900 p-3 font-mono text-[11px] text-teal-200 whitespace-pre-wrap break-all">
            {repairLog.res.output || "(no output)"}
          </pre>
        </section>
      )}

      {/* Dependency Items */}
      {loading && !report ? (
        <div className="flex items-center justify-center py-16 text-xs text-muted-foreground">
          <Loader2 className="mr-2 h-4 w-4 animate-spin" />
          {t("common.loading")}
        </div>
      ) : (
        <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
          {(report?.items ?? []).map((item) => {
            const busy = repairingId === item.id;
            return (
              <div
                key={item.id}
                className="flex flex-col justify-between rounded-xl border border-border bg-card p-4 shadow-xs gap-3"
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      {item.ok ? (
                        <CheckCircle2 className="h-4 w-4 text-emerald-500 shrink-0" />
                      ) : (
                        <XCircle className="h-4 w-4 text-rose-500 shrink-0" />
                      )}
                      <span className="text-sm font-semibold">{item.name}</span>
                      <span className="rounded border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] uppercase text-muted-foreground">
                        {item.category}
                      </span>
                      <span
                        className={`rounded border px-1.5 py-0.5 font-mono text-[10px] ${
                          item.required
                            ? "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300"
                            : "border-border bg-muted text-muted-foreground"
                        }`}
                      >
                        {item.required ? t("deps.requiredBadge") : t("deps.optionalBadge")}
                      </span>
                    </div>

                    <div className="font-mono text-xs text-muted-foreground break-all">{item.detail}</div>
                    {!item.ok && item.repair_hint && (
                      <div className="rounded bg-muted/40 px-2 py-1 font-mono text-[11px] text-foreground break-all">
                        {item.repair_hint}
                      </div>
                    )}
                  </div>

                  <span
                    className={`rounded border px-2 py-0.5 font-mono text-[11px] shrink-0 ${
                      item.ok
                        ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                        : "border-rose-500/40 bg-rose-500/10 text-rose-700 dark:text-rose-300"
                    }`}
                  >
                    {item.ok ? t("deps.okBadge") : t("deps.missingBadge")}
                  </span>
                </div>

                {/* Action row for non-OK or repairable items */}
                {(!item.ok || item.id === "llm" || item.id === "mcp") && (
                  <div className="flex flex-wrap items-center justify-end gap-2 border-t border-border pt-2.5">
                    {item.id === "llm" && (
                      <Link
                        href="/system/llm"
                        className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2.5 py-1 text-xs font-medium hover:bg-accent"
                      >
                        {t("deps.goToLlm")}
                        <ArrowRight className="h-3.5 w-3.5" />
                      </Link>
                    )}
                    {item.id === "mcp" && (
                      <Link
                        href="/system/mcp"
                        className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2.5 py-1 text-xs font-medium hover:bg-accent"
                      >
                        {t("deps.goToMcp")}
                        <ArrowRight className="h-3.5 w-3.5" />
                      </Link>
                    )}
                    {!item.ok && item.repairable && (
                      <button
                        type="button"
                        disabled={repairingId !== null}
                        onClick={() => void handleRepair(item.id)}
                        className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
                      >
                        {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Hammer className="h-3.5 w-3.5" />}
                        {busy ? t("deps.repairing") : t("deps.repairBtn")}
                      </button>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
