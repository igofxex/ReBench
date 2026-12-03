"use client";

import React, { useCallback, useEffect, useMemo, useState } from "react";
import Link from "next/link";
import {
  Activity,
  AlertTriangle,
  ArrowRight,
  ArrowUpRight,
  Binary,
  Brain,
  CheckCircle2,
  Cpu,
  FileText,
  ListTodo,
  Loader2,
  Plug,
  RefreshCw,
  ShieldCheck,
  Terminal,
  Trash2,
  XCircle,
} from "lucide-react";
import { deleteTask, getEnv, getTokenUsageStats, listMCPServers, listTasks } from "@/lib/api";
import { getCached, isPageVisible, setCached } from "@/lib/cache";
import { computeCoverage, formatDateTime, parseToolStatus } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type { EnvInfo, MCPServer, Task, TokenUsageStats } from "@/lib/types";
import { useAppStatus } from "@/components/app-shell";
import { CreateTaskCard } from "@/components/create-task-card";
import { StatusBadge } from "@/components/status-badge";
import { TokenUsageCard } from "@/components/token-usage-card";

const PREFERRED_TOOL_ORDER = [
  "gcc",
  "g++",
  "gdb",
  "objdump",
  "readelf",
  "strings",
  "nm",
  "file",
  "python3",
  "docker",
  "ghidra",
  "r2",
  "radare2",
  "rizin",
];

export default function DashboardPage() {
  const { t } = useI18n();
  const { activeLLM, depsReport, refreshStatus } = useAppStatus();

  const [env, setEnv] = useState<EnvInfo | null>(() => getCached<EnvInfo>("dash_env", 120_000)?.data ?? null);
  const [mcpServers, setMcpServers] = useState<MCPServer[]>(() => getCached<MCPServer[]>("dash_mcp", 30_000)?.data ?? []);
  const [tasks, setTasks] = useState<Task[]>(() => getCached<Task[]>("dash_tasks", 15_000)?.data ?? []);
  const [tokenDays, setTokenDays] = useState<number>(14);
  const [tokenStats, setTokenStats] = useState<TokenUsageStats | null>(
    () => getCached<TokenUsageStats>("dash_tokens_14", 30_000)?.data ?? null,
  );
  const [loading, setLoading] = useState(() => !getCached<Task[]>("dash_tasks", 15_000));
  const [error, setError] = useState<string | null>(null);

  const loadDashboard = useCallback(async (quiet = false, forceEnv = false) => {
    if (!quiet && tasks.length === 0) setLoading(true);
    try {
      const cachedEnv = !forceEnv ? getCached<EnvInfo>("dash_env", 120_000) : null;
      const cachedMcp = !forceEnv ? getCached<MCPServer[]>("dash_mcp", 30_000) : null;

      const [taskList, envRes, mcpRes, tokRes] = await Promise.allSettled([
        listTasks(),
        cachedEnv?.fresh ? Promise.resolve(cachedEnv.data) : getEnv(forceEnv),
        cachedMcp?.fresh && quiet ? Promise.resolve(cachedMcp.data) : listMCPServers(),
        getTokenUsageStats(tokenDays),
      ]);
      if (taskList.status === "fulfilled") {
        setTasks(taskList.value);
        setCached("dash_tasks", taskList.value);
        setError(null);
      } else {
        setError(taskList.reason instanceof Error ? taskList.reason.message : "Failed to load tasks");
      }
      if (envRes.status === "fulfilled") {
        setEnv(envRes.value);
        setCached("dash_env", envRes.value);
      }
      if (mcpRes.status === "fulfilled") {
        setMcpServers(mcpRes.value);
        setCached("dash_mcp", mcpRes.value);
      }
      if (tokRes.status === "fulfilled") {
        setTokenStats(tokRes.value);
        setCached(`dash_tokens_${tokenDays}`, tokRes.value);
      }
    } finally {
      setLoading(false);
    }
  }, [tasks.length, tokenDays]);

  useEffect(() => {
    const cachedTasks = getCached<Task[]>("dash_tasks", 10_000);
    const cachedTok = getCached<TokenUsageStats>(`dash_tokens_${tokenDays}`, 15_000);
    if (!cachedTasks?.fresh || !cachedTok?.fresh) {
      void loadDashboard(Boolean(cachedTasks), false);
    }
  }, [loadDashboard, tokenDays]);

  const runningCount = useMemo(
    () => tasks.filter((x) => x.status === "running" || x.status === "queued").length,
    [tasks],
  );

  useEffect(() => {
    const intervalMs = runningCount > 0 ? 5000 : 15000;
    const timer = window.setInterval(() => {
      if (isPageVisible()) {
        void loadDashboard(true, false);
      }
    }, intervalMs);
    return () => window.clearInterval(timer);
  }, [loadDashboard, runningCount]);
  const connectedMcps = useMemo(
    () => mcpServers.filter((s) => s.status === "connected").length,
    [mcpServers],
  );
  const missingRequiredDeps = useMemo(
    () => (depsReport?.items ?? []).filter((item) => item.required && !item.ok && item.id !== "llm"),
    [depsReport],
  );
  const recentTasks = useMemo(() => tasks.slice(0, 6), [tasks]);

  const orderedTools = useMemo(() => {
    if (!env?.tools) return [];
    const entries = Object.entries(env.tools);
    entries.sort(([a], [b]) => {
      const ia = PREFERRED_TOOL_ORDER.indexOf(a.toLowerCase());
      const ib = PREFERRED_TOOL_ORDER.indexOf(b.toLowerCase());
      if (ia !== -1 && ib !== -1) return ia - ib;
      if (ia !== -1) return -1;
      if (ib !== -1) return 1;
      return a.localeCompare(b);
    });
    return entries;
  }, [env]);

  return (
    <div className="space-y-6">
      {/* Page Title */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">{t("dash.title")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{t("dash.desc")}</p>
        </div>
        <button
          type="button"
          onClick={() => {
            void refreshStatus();
            void loadDashboard(false, true);
          }}
          className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium text-foreground hover:bg-accent transition-colors cursor-pointer"
        >
          <RefreshCw className="h-3.5 w-3.5" />
          {t("common.refresh")}
        </button>
      </div>

      {/* Readiness Alerts */}
      {!activeLLM && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3">
          <div className="flex items-start gap-3">
            <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" />
            <div>
              <div className="text-sm font-semibold text-amber-900 dark:text-amber-200">
                {t("dash.alert.llmMissingTitle")}
              </div>
              <p className="text-xs text-amber-800/90 dark:text-amber-300/90">{t("dash.alert.llmMissingDesc")}</p>
            </div>
          </div>
          <Link
            href="/system/llm"
            className="inline-flex items-center gap-1.5 rounded-md bg-amber-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-amber-500 transition-colors shrink-0"
          >
            {t("dash.alert.llmAction")}
            <ArrowRight className="h-3.5 w-3.5" />
          </Link>
        </div>
      )}

      {missingRequiredDeps.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3">
          <div className="flex items-start gap-3">
            <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-rose-600 dark:text-rose-400" />
            <div>
              <div className="text-sm font-semibold text-rose-900 dark:text-rose-200">
                {t("dash.alert.depsMissingTitle")} ({missingRequiredDeps.map((d) => d.name).join(", ")})
              </div>
              <p className="text-xs text-rose-800/90 dark:text-rose-300/90">{t("dash.alert.depsMissingDesc")}</p>
            </div>
          </div>
          <Link
            href="/system/deps"
            className="inline-flex items-center gap-1.5 rounded-md border border-rose-500/40 bg-background px-3 py-1.5 text-xs font-semibold text-rose-700 dark:text-rose-300 hover:bg-rose-500/15 transition-colors shrink-0"
          >
            {t("dash.alert.depsAction")}
            <ArrowRight className="h-3.5 w-3.5" />
          </Link>
        </div>
      )}

      {/* 4 KPI Cards */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <div className="rounded-xl border border-border bg-card p-4 shadow-xs">
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <span>{t("dash.kpi.totalTasks")}</span>
            <ListTodo className="h-4 w-4 text-muted-foreground" />
          </div>
          <div className="mt-2 font-mono text-2xl font-bold tabular-nums">{tasks.length}</div>
        </div>

        <div className="rounded-xl border border-border bg-card p-4 shadow-xs">
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <span>{t("dash.kpi.runningTasks")}</span>
            <Activity className="h-4 w-4 text-sky-500" />
          </div>
          <div className="mt-2 font-mono text-2xl font-bold tabular-nums text-sky-600 dark:text-sky-400">
            {runningCount}
          </div>
        </div>

        <Link
          href="/system/llm"
          className="rounded-xl border border-border bg-card p-4 shadow-xs hover:border-ring transition-colors block"
        >
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <span>{t("dash.kpi.activeLlm")}</span>
            <Brain className="h-4 w-4 text-violet-500" />
          </div>
          <div className="mt-2 truncate font-mono text-base font-semibold">
            {activeLLM ? activeLLM.model : t("dash.kpi.activeLlmNone")}
          </div>
          {activeLLM && (
            <div className="mt-0.5 truncate font-mono text-[11px] text-muted-foreground">
              {activeLLM.provider} · {activeLLM.name}
            </div>
          )}
        </Link>

        <Link
          href="/system/deps"
          className="rounded-xl border border-border bg-card p-4 shadow-xs hover:border-ring transition-colors block"
        >
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <span>{t("dash.kpi.mcpAndDeps")}</span>
            <Plug className="h-4 w-4 text-emerald-500" />
          </div>
          <div className="mt-2 flex items-baseline gap-2 font-mono text-lg font-semibold">
            <span>
              {connectedMcps}/{mcpServers.length} MCP
            </span>
            <span className="text-border">·</span>
            <span
              className={`text-sm ${
                depsReport?.ready ? "text-emerald-600 dark:text-emerald-400" : "text-amber-600 dark:text-amber-400"
              }`}
            >
              {depsReport?.ready ? t("dash.kpi.ready") : t("dash.kpi.incomplete")}
            </span>
          </div>
        </Link>
      </div>

      {/* Token Usage Telemetry */}
      <TokenUsageCard
        stats={tokenStats}
        days={tokenDays}
        onChangeDays={(d) => {
          setTokenDays(d);
          const cached = getCached<TokenUsageStats>(`dash_tokens_${d}`, 30_000);
          if (cached) setTokenStats(cached.data);
          void getTokenUsageStats(d)
            .then((s) => {
              setTokenStats(s);
              setCached(`dash_tokens_${d}`, s);
            })
            .catch(() => {});
        }}
      />

      {/* Main Content Grid: Quick Task Creation + Recent Tasks */}
      <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
        <div className="lg:col-span-5">
          <CreateTaskCard compact onCreated={() => loadDashboard(true)} />
        </div>

        <section className="lg:col-span-7 rounded-xl border border-border bg-card shadow-xs flex flex-col">
          <div className="flex items-center justify-between border-b border-border px-5 py-3.5">
            <div className="flex items-center gap-2">
              <Binary className="h-4 w-4 text-muted-foreground" />
              <h2 className="text-sm font-semibold">{t("dash.recentTasks.title")}</h2>
              <span className="rounded bg-muted px-2 py-0.5 font-mono text-[11px] text-muted-foreground">
                {tasks.length}
              </span>
            </div>
            <Link
              href="/tasks"
              className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground transition-colors"
            >
              {t("dash.recentTasks.viewAll")}
              <ArrowRight className="h-3.5 w-3.5" />
            </Link>
          </div>

          {error && (
            <div className="m-4 rounded-md border border-rose-500/40 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300">
              {error}
            </div>
          )}

          {loading && tasks.length === 0 ? (
            <div className="flex flex-1 items-center justify-center py-14 text-xs text-muted-foreground">
              <Loader2 className="mr-2 h-4 w-4 animate-spin" />
              {t("common.loading")}
            </div>
          ) : recentTasks.length === 0 ? (
            <div className="flex flex-1 flex-col items-center justify-center px-6 py-14 text-center">
              <Binary className="mb-3 h-8 w-8 text-muted-foreground/50" />
              <p className="text-sm font-medium">{t("tasks.list.emptyTitle")}</p>
              <p className="mt-1 max-w-sm text-xs text-muted-foreground">{t("tasks.list.emptyDesc")}</p>
            </div>
          ) : (
            <div className="divide-y divide-border">
              {recentTasks.map((task) => {
                const sample = task.sample ?? task.samples?.[0] ?? null;
                const cov = task.coverage ? computeCoverage(task.coverage) : null;
                return (
                  <div
                    key={task.id}
                    className="flex flex-wrap items-center justify-between gap-3 px-5 py-3 hover:bg-muted/40 transition-colors"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2">
                        <span className="font-mono text-xs text-muted-foreground">#{task.id}</span>
                        <Link
                          href={`/tasks/detail?id=${task.id}`}
                          className="truncate text-sm font-medium hover:underline"
                        >
                          {task.title}
                        </Link>
                        <StatusBadge status={task.status} />
                      </div>
                      <p className="mt-0.5 truncate text-xs text-muted-foreground">{task.goal}</p>
                      <div className="mt-1 flex flex-wrap items-center gap-3 font-mono text-[11px] text-muted-foreground">
                        {sample && (
                          <span>
                            {sample.name} ({sample.format} {sample.arch})
                          </span>
                        )}
                        {cov && cov.total > 0 && (
                          <span className="text-sky-600 dark:text-sky-400">
                            {cov.analyzed}/{cov.total} ({cov.percent}%)
                          </span>
                        )}
                        <span>{formatDateTime(task.updated_at)}</span>
                      </div>
                    </div>

                    <div className="flex items-center gap-1.5 shrink-0">
                      <Link
                        href={`/tasks/report?id=${task.id}`}
                        className="inline-flex items-center gap-1 rounded-md border border-teal-500/35 bg-teal-50 px-2.5 py-1.5 font-mono text-xs font-medium text-teal-700 dark:bg-teal-500/15 dark:text-teal-300 hover:opacity-90 transition-opacity"
                      >
                        <FileText className="h-3.5 w-3.5" />
                        {t("tasks.reportLink")}
                      </Link>
                      <Link
                        href={`/tasks/detail?id=${task.id}`}
                        className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2.5 py-1.5 font-mono text-xs font-medium hover:bg-accent transition-colors"
                      >
                        {t("tasks.openWorkbench")}
                        <ArrowUpRight className="h-3.5 w-3.5" />
                      </Link>
                      <button
                        type="button"
                        onClick={async () => {
                          if (!window.confirm(`${t("tasks.deleteConfirm")} (#${task.id})`)) return;
                          try {
                            await deleteTask(task.id);
                            setTasks((prev) => prev.filter((x) => x.id !== task.id));
                          } catch (err) {
                            setError(err instanceof Error ? err.message : "Delete failed");
                          }
                        }}
                        title={t("tasks.deleteBtn")}
                        className="inline-flex items-center justify-center rounded-md border border-rose-500/35 bg-rose-50 p-1.5 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300 hover:opacity-90 cursor-pointer"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </section>
      </div>

      {/* Toolchain Summary */}
      <section className="rounded-xl border border-border bg-card p-4 shadow-xs">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2">
            <Terminal className="h-4 w-4 text-muted-foreground" />
            <h2 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
              {t("dash.envSummary.title")}
            </h2>
          </div>

          {env && (
            <div className="flex flex-wrap items-center gap-2 font-mono text-xs">
              <span className="inline-flex items-center gap-1.5 rounded border border-border bg-background px-2 py-0.5">
                <Cpu className="h-3 w-3 text-muted-foreground" />
                {env.os}/{env.arch}
              </span>
              <span
                className={`inline-flex items-center gap-1.5 rounded border px-2 py-0.5 ${
                  env.docker_available
                    ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                    : "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300"
                }`}
              >
                <ShieldCheck className="h-3 w-3" />
                sandbox: {env.sandbox_mode || (env.docker_available ? "docker" : "restricted-process")}
              </span>
            </div>
          )}
        </div>

        {orderedTools.length > 0 && (
          <div className="flex flex-wrap gap-2">
            {orderedTools.map(([name, rawStatus]) => {
              const parsed = parseToolStatus(rawStatus);
              return (
                <div
                  key={name}
                  title={parsed.label}
                  className={`flex items-center gap-1.5 rounded-md border px-2.5 py-1 font-mono text-xs ${
                    parsed.available
                      ? "border-border bg-background text-foreground"
                      : "border-border/60 bg-muted/40 text-muted-foreground"
                  }`}
                >
                  {parsed.available ? (
                    <CheckCircle2 className="h-3.5 w-3.5 text-emerald-500 shrink-0" />
                  ) : (
                    <XCircle className="h-3.5 w-3.5 text-muted-foreground/60 shrink-0" />
                  )}
                  <span className="font-medium">{name}</span>
                  {parsed.label && parsed.label !== "ready" && parsed.label !== "missing" && (
                    <span className="max-w-[140px] truncate text-[11px] text-muted-foreground">{parsed.label}</span>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>
    </div>
  );
}
