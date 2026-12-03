"use client";

import React, { useCallback, useEffect, useMemo, useState } from "react";
import Link from "next/link";
import {
  Activity,
  ArrowUpRight,
  Binary,
  FileText,
  Loader2,
  Pause,
  Play,
  RefreshCw,
  RotateCw,
  Search,
  Trash2,
} from "lucide-react";
import { controlTask, deleteTask, listTasks } from "@/lib/api";
import { getCached, isPageVisible, setCached } from "@/lib/cache";
import { computeCoverage, formatDateTime } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type { Task } from "@/lib/types";
import { CreateTaskCard } from "@/components/create-task-card";
import { StatusBadge } from "@/components/status-badge";

const STATUS_FILTERS = ["all", "running", "queued", "paused", "done", "failed"] as const;

export default function TasksPage() {
  const { t } = useI18n();

  const [tasks, setTasks] = useState<Task[]>(() => getCached<Task[]>("dash_tasks", 15_000)?.data ?? []);
  const [loading, setLoading] = useState(() => !getCached<Task[]>("dash_tasks", 15_000));
  const [error, setError] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [busyMap, setBusyMap] = useState<Record<number, string>>({});
  const [selectedIds, setSelectedIds] = useState<Set<number>>(new Set());
  const [batchDeleting, setBatchDeleting] = useState(false);

  const fetchTasks = useCallback(async (quiet = false) => {
    if (!quiet && tasks.length === 0) setLoading(true);
    try {
      const list = await listTasks();
      setTasks(list);
      setCached("dash_tasks", list);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load tasks");
    } finally {
      setLoading(false);
    }
  }, [tasks.length]);

  useEffect(() => {
    const cached = getCached<Task[]>("dash_tasks", 8_000);
    if (!cached?.fresh) {
      void fetchTasks(Boolean(cached));
    }
  }, [fetchTasks]);

  const hasActiveTasks = useMemo(
    () => tasks.some((item) => item.status === "running" || item.status === "queued"),
    [tasks],
  );

  useEffect(() => {
    const intervalMs = hasActiveTasks ? 4000 : 12000;
    const timer = window.setInterval(() => {
      if (isPageVisible()) {
        void fetchTasks(true);
      }
    }, intervalMs);
    return () => window.clearInterval(timer);
  }, [fetchTasks, hasActiveTasks]);

  const handleControl = async (taskId: number, action: "start" | "pause" | "resume") => {
    setBusyMap((prev) => ({ ...prev, [taskId]: action }));
    setError(null);
    try {
      await controlTask(taskId, action);
      await fetchTasks(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : `Failed to ${action} task #${taskId}`);
    } finally {
      setBusyMap((prev) => {
        const next = { ...prev };
        delete next[taskId];
        return next;
      });
    }
  };

  const handleDelete = async (taskId: number) => {
    if (!window.confirm(`${t("tasks.deleteConfirm")} (#${taskId})`)) return;
    setBusyMap((prev) => ({ ...prev, [taskId]: "delete" }));
    setError(null);
    try {
      await deleteTask(taskId);
      setTasks((prev) => prev.filter((item) => item.id !== taskId));
      setSelectedIds((prev) => {
        const next = new Set(prev);
        next.delete(taskId);
        return next;
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : `Failed to delete task #${taskId}`);
    } finally {
      setBusyMap((prev) => {
        const next = { ...prev };
        delete next[taskId];
        return next;
      });
    }
  };

  const filteredTasks = useMemo(() => {
    const q = search.trim().toLowerCase();
    return tasks.filter((item) => {
      if (statusFilter !== "all" && item.status.toLowerCase() !== statusFilter) return false;
      if (!q) return true;
      return (
        item.title.toLowerCase().includes(q) ||
        item.goal.toLowerCase().includes(q) ||
        String(item.id) === q
      );
    });
  }, [tasks, search, statusFilter]);

  const allVisibleSelected =
    filteredTasks.length > 0 && filteredTasks.every((item) => selectedIds.has(item.id));

  const toggleSelectAllVisible = () => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (allVisibleSelected) {
        for (const item of filteredTasks) next.delete(item.id);
      } else {
        for (const item of filteredTasks) next.add(item.id);
      }
      return next;
    });
  };

  const toggleSelectOne = (id: number) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const handleBatchDelete = async () => {
    const ids = Array.from(selectedIds);
    if (ids.length === 0 || batchDeleting) return;
    if (!window.confirm(`${t("tasks.deleteConfirm")} (${ids.length} tasks)`)) return;
    setBatchDeleting(true);
    setError(null);
    try {
      for (const id of ids) {
        await deleteTask(id);
      }
      setTasks((prev) => prev.filter((item) => !selectedIds.has(item.id)));
      setSelectedIds(new Set());
    } catch (err) {
      setError(err instanceof Error ? err.message : "Batch delete failed");
      await fetchTasks(true);
    } finally {
      setBatchDeleting(false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">{t("tasks.title")}</h1>
          <p className="mt-0.5 text-xs text-muted-foreground">{t("tasks.desc")}</p>
        </div>
        <div className="flex items-center gap-2">
          {selectedIds.size > 0 && (
            <button
              type="button"
              disabled={batchDeleting}
              onClick={() => void handleBatchDelete()}
              className="inline-flex items-center gap-1.5 rounded-md border border-rose-500/40 bg-rose-50 px-3 py-1.5 text-xs font-semibold text-rose-700 dark:bg-rose-500/15 dark:text-rose-300 hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {batchDeleting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
              {t("tasks.deleteBtn")} ({selectedIds.size})
            </button>
          )}
          <button
            type="button"
            onClick={() => void fetchTasks()}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-card px-3 py-1.5 text-xs font-medium hover:bg-accent transition-colors cursor-pointer"
          >
            <RefreshCw className="h-3.5 w-3.5" />
            {t("common.refresh")}
          </button>
        </div>
      </div>

      <div className="grid grid-cols-1 gap-6 xl:grid-cols-12">
        <div className="xl:col-span-4 min-w-0">
          <CreateTaskCard onCreated={() => fetchTasks(true)} />
        </div>

        <section className="xl:col-span-8 min-w-0 rounded-xl border border-border bg-card shadow-xs flex flex-col overflow-hidden">
          {/* Header & Filters */}
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-4 py-3.5">
            <div className="flex items-center gap-2">
              <Activity className="h-4 w-4 text-primary" />
              <h2 className="text-sm font-semibold">{t("tasks.list.title")}</h2>
              <span className="rounded bg-muted px-2 py-0.5 font-mono text-[11px] text-muted-foreground">
                {filteredTasks.length}
              </span>
            </div>
            <span className="font-mono text-[11px] text-muted-foreground">{t("tasks.list.polling")}</span>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border bg-muted/20 px-4 py-2.5">
            <div className="flex flex-wrap items-center gap-1">
              {STATUS_FILTERS.map((st) => {
                const active = statusFilter === st;
                return (
                  <button
                    key={st}
                    type="button"
                    onClick={() => setStatusFilter(st)}
                    className={`rounded-md px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                      active
                        ? "bg-primary text-primary-foreground"
                        : "text-muted-foreground hover:bg-accent hover:text-foreground"
                    }`}
                  >
                    {st === "all" ? t("common.all") : t(`status.${st}` as Parameters<typeof t>[0])}
                  </button>
                );
              })}
            </div>

            <div className="relative min-w-[180px] flex-1 sm:flex-initial">
              <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-muted-foreground" />
              <input
                type="text"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder={t("tasks.list.searchPlaceholder")}
                className="w-full rounded-md border border-input bg-background pl-8 pr-3 py-1.5 text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
              />
            </div>
          </div>

          {error && (
            <div className="m-4 rounded-md border border-rose-500/40 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300">
              {error}
            </div>
          )}

          {loading && tasks.length === 0 ? (
            <div className="flex flex-1 items-center justify-center py-16 text-xs text-muted-foreground">
              <Loader2 className="mr-2 h-4 w-4 animate-spin" />
              {t("common.loading")}
            </div>
          ) : filteredTasks.length === 0 ? (
            <div className="flex flex-1 flex-col items-center justify-center px-6 py-16 text-center">
              <Binary className="mb-3 h-8 w-8 text-muted-foreground/50" />
              <p className="text-sm font-medium">{t("tasks.list.emptyTitle")}</p>
              <p className="mt-1 max-w-sm text-xs text-muted-foreground">{t("tasks.list.emptyDesc")}</p>
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse">
                <thead>
                  <tr className="border-b border-border bg-muted/30 font-mono text-[11px] uppercase tracking-wider text-muted-foreground">
                    <th className="pl-3 pr-1 py-2.5 w-8">
                      <input
                        type="checkbox"
                        checked={allVisibleSelected}
                        onChange={toggleSelectAllVisible}
                        className="h-3.5 w-3.5 accent-primary cursor-pointer"
                      />
                    </th>
                    <th className="px-2 py-2.5">{t("tasks.col.id")}</th>
                    <th className="px-2.5 py-2.5">{t("tasks.col.taskGoal")}</th>
                    <th className="px-2.5 py-2.5">{t("tasks.col.status")}</th>
                    <th className="px-2.5 py-2.5 hidden sm:table-cell">{t("tasks.col.sample")}</th>
                    <th className="px-3 py-2.5 text-right">{t("tasks.col.action")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border text-sm">
                  {filteredTasks.map((task) => {
                    const primarySample = task.sample ?? task.samples?.[0] ?? null;
                    const cov = task.coverage ? computeCoverage(task.coverage) : null;
                    const busy = busyMap[task.id];
                    return (
                      <tr key={task.id} className="hover:bg-muted/30 transition-colors">
                        <td className="pl-3 pr-1 py-2.5">
                          <input
                            type="checkbox"
                            checked={selectedIds.has(task.id)}
                            onChange={() => toggleSelectOne(task.id)}
                            className="h-3.5 w-3.5 accent-primary cursor-pointer"
                          />
                        </td>
                        <td className="px-2 py-2.5 font-mono text-xs text-muted-foreground whitespace-nowrap">#{task.id}</td>
                        <td className="px-2.5 py-2.5 max-w-[200px]">
                          <Link
                            href={`/tasks/detail?id=${task.id}`}
                            className="font-medium hover:underline block truncate text-xs sm:text-sm"
                            title={task.title}
                          >
                            {task.title}
                          </Link>
                          <p className="mt-0.5 truncate text-[11px] text-muted-foreground" title={task.goal}>
                            {task.goal}
                          </p>
                        </td>
                        <td className="px-2.5 py-2.5 whitespace-nowrap">
                          <StatusBadge status={task.status} />
                          <div className="mt-1 font-mono text-[10px] text-muted-foreground">
                            {formatDateTime(task.updated_at)}
                          </div>
                        </td>
                        <td className="px-2.5 py-2.5 font-mono text-xs text-muted-foreground hidden sm:table-cell">
                          {primarySample ? (
                            <div>
                              <div className="text-foreground truncate max-w-[120px]">{primarySample.name}</div>
                              <div className="text-[10px]">
                                {primarySample.format} {primarySample.arch}
                              </div>
                            </div>
                          ) : (
                            <div className="text-[11px]">
                              {task.max_workers}w / {task.max_turns}t
                            </div>
                          )}
                          {cov && cov.total > 0 && (
                            <div className="mt-0.5 text-[10px] text-teal-700 dark:text-teal-300">
                              cov {cov.analyzed}/{cov.total} ({cov.percent}%)
                            </div>
                          )}
                        </td>
                        <td className="px-3 py-2.5 text-right">
                          <div className="inline-flex flex-wrap items-center justify-end gap-1">
                            {task.status === "queued" && (
                              <button
                                type="button"
                                disabled={Boolean(busy)}
                                onClick={() => void handleControl(task.id, "start")}
                                title={t("tasks.ctrl.start")}
                                className="inline-flex items-center gap-1 rounded-md border border-emerald-500/40 bg-emerald-50 px-2 py-1 font-mono text-[11px] text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300 hover:opacity-90 disabled:opacity-40 cursor-pointer"
                              >
                                {busy === "start" ? <Loader2 className="h-3 w-3 animate-spin" /> : <Play className="h-3 w-3" />}
                                {t("tasks.ctrl.start")}
                              </button>
                            )}
                            {task.status === "running" && (
                              <button
                                type="button"
                                disabled={Boolean(busy)}
                                onClick={() => void handleControl(task.id, "pause")}
                                title={t("tasks.ctrl.pause")}
                                className="inline-flex items-center gap-1 rounded-md border border-amber-500/40 bg-amber-50 px-2 py-1 font-mono text-[11px] text-amber-700 dark:bg-amber-500/15 dark:text-amber-300 hover:opacity-90 disabled:opacity-40 cursor-pointer"
                              >
                                {busy === "pause" ? <Loader2 className="h-3 w-3 animate-spin" /> : <Pause className="h-3 w-3" />}
                                {t("tasks.ctrl.pause")}
                              </button>
                            )}
                            {task.status === "paused" && (
                              <button
                                type="button"
                                disabled={Boolean(busy)}
                                onClick={() => void handleControl(task.id, "resume")}
                                title={t("tasks.ctrl.resume")}
                                className="inline-flex items-center gap-1 rounded-md border border-teal-500/40 bg-teal-50 px-2 py-1 font-mono text-[11px] text-teal-700 dark:bg-teal-500/15 dark:text-teal-300 hover:opacity-90 disabled:opacity-40 cursor-pointer"
                              >
                                {busy === "resume" ? (
                                  <Loader2 className="h-3 w-3 animate-spin" />
                                ) : (
                                  <RotateCw className="h-3 w-3" />
                                )}
                                {t("tasks.ctrl.resume")}
                              </button>
                            )}
                            <Link
                              href={`/tasks/report?id=${task.id}`}
                              className="inline-flex items-center gap-1 rounded-md border border-teal-500/35 bg-teal-50 px-2 py-1 font-mono text-[11px] font-medium text-teal-700 dark:bg-teal-500/15 dark:text-teal-300 hover:opacity-90 transition-opacity"
                            >
                              <FileText className="h-3 w-3" />
                              {t("tasks.reportLink")}
                            </Link>
                            <Link
                              href={`/tasks/detail?id=${task.id}`}
                              className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2 py-1 font-mono text-[11px] font-medium hover:bg-accent transition-colors"
                            >
                              {t("tasks.openWorkbench")}
                              <ArrowUpRight className="h-3 w-3" />
                            </Link>
                            <button
                              type="button"
                              disabled={Boolean(busy)}
                              onClick={() => void handleDelete(task.id)}
                              title={t("tasks.deleteBtn")}
                              className="inline-flex items-center gap-1 rounded-md border border-rose-500/40 bg-rose-50 px-2 py-1 font-mono text-[11px] font-medium text-rose-700 dark:bg-rose-500/15 dark:text-rose-300 hover:opacity-90 disabled:opacity-40 cursor-pointer"
                            >
                              {busy === "delete" ? <Loader2 className="h-3 w-3 animate-spin" /> : <Trash2 className="h-3 w-3" />}
                              {t("tasks.deleteBtn")}
                            </button>
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </section>
      </div>
    </div>
  );
}
