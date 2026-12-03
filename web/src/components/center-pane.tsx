"use client";

import React, { useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  Bot,
  Brain,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Cpu,
  Hammer,
  History,
  Layers,
  Loader2,
  Maximize2,
  Minimize2,
  Pause,
  Radio,
  Search,
  ShieldAlert,
  Slash,
  Terminal,
  User,
  Wrench,
  XCircle,
  ZapOff,
} from "lucide-react";
import { extractNodeText, formatJson, formatTime } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type { Activity, AnalysisNode, GraphOverview } from "@/lib/types";
import { Markdown } from "./markdown";

interface CenterPaneProps {
  activities: Activity[];
  graph?: GraphOverview | null;
  taskStatus?: string;
  streamState: "connecting" | "live" | "reconnecting" | "offline";
  lastCursor: number;
  hasMoreEarlier?: boolean;
  loadingEarlier?: boolean;
  onLoadEarlier?: () => void;
  isMaximized?: boolean;
  onToggleMaximize?: () => void;
}

type SessionRole = "all" | "mainagent" | "planner" | "system" | "worker";

interface SessionRow {
  id: string;
  role: SessionRole;
  title: string;
  subtitle?: string;
  intentId?: number | null;
  status: string;
  live: boolean;
  count: number;
  lastCreatedAt?: string;
}

type TimelineItem =
  | {
      type: "single";
      key: string;
      activity: Activity;
    }
  | {
      type: "tool_pair";
      key: string;
      toolUse: Activity;
      toolResult?: Activity;
    }
  | {
      type: "terminal_group";
      key: string;
      kind: "pty_chunk" | "compile_log";
      worker: string;
      tool: string;
      chunks: Activity[];
    };

function SessionStatusIcon({ status, live }: { status: string; live: boolean }) {
  if (live || status === "running") {
    return <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-teal-600 dark:text-teal-400" />;
  }
  switch (status) {
    case "done":
    case "met":
      return <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" />;
    case "paused":
      return <Pause className="h-3.5 w-3.5 shrink-0 text-amber-500" />;
    case "stopped":
      return <Slash className="h-3.5 w-3.5 shrink-0 text-amber-500" />;
    case "blocked":
    case "failed":
    case "abandoned":
      return <XCircle className="h-3.5 w-3.5 shrink-0 text-rose-500" />;
    case "exhausted":
      return <ZapOff className="h-3.5 w-3.5 shrink-0 text-violet-500" />;
    case "open":
    case "queued":
      return <Clock className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />;
    default:
      return <Radio className="h-3.5 w-3.5 shrink-0 text-teal-600/80 dark:text-teal-400/80" />;
  }
}

export function CenterPane({
  activities,
  graph,
  taskStatus,
  streamState,
  lastCursor,
  hasMoreEarlier,
  loadingEarlier,
  onLoadEarlier,
  isMaximized,
  onToggleMaximize,
}: CenterPaneProps) {
  const { t } = useI18n();
  const [workerFilter, setWorkerFilter] = useState<string>("All");
  const [searchQuery, setSearchQuery] = useState<string>("");
  const [listOpen, setListOpen] = useState<boolean>(true);
  const [listWidth, setListWidth] = useState<number>(228);
  const [autoScroll, setAutoScroll] = useState<boolean>(true);
  const [collapsedMap, setCollapsedMap] = useState<Record<string, boolean>>({});
  const [visibleCount, setVisibleCount] = useState<number>(120);

  const scrollRef = useRef<HTMLDivElement | null>(null);
  const atBottomRef = useRef<boolean>(true);
  const prevFilterRef = useRef<string>(workerFilter);
  const initialSnapDoneRef = useRef<boolean>(false);

  const taskIsRunning = taskStatus === "running";

  // Build ARTEX-style session rows with accurate terminal state syncing
  const { groupedRows, activeSession, allRows } = useMemo(() => {
    const intentById = new Map<number, AnalysisNode>();
    const allGraphIntents = [
      ...(graph?.running_intents ?? []),
      ...(graph?.open_intents ?? []),
      ...(graph?.recent_done_intents ?? []),
    ];
    for (const node of allGraphIntents) {
      intentById.set(node.id, node);
    }

    const sortedActs = [...activities].sort((a, b) => a.id - b.id);

    interface Acc {
      id: string;
      role: SessionRole;
      workerName: string;
      count: number;
      lastAt: string;
      lastTsMs: number;
      intentId?: number | null;
      hasError: boolean;
      lastKind: string;
      lastToolUseClosed: boolean;
    }

    const closedToolUses = new Set<string>();
    for (const act of sortedActs) {
      if (act.kind === "tool_result" && act.tool_use_id) {
        closedToolUses.add(act.tool_use_id);
      }
    }

    const stats = new Map<string, Acc>();
    const sessionKeyFor = (act: Activity): { key: string; role: SessionRole } => {
      const w = act.worker || "system";
      if (w === "mainagent" || w === "claudecode") return { key: w, role: "mainagent" };
      if (w === "planner") return { key: "planner", role: "planner" };
      if (w === "system") return { key: "system", role: "system" };
      // Isolate every intent execution into its own fresh session row (zero mixed context).
      if (act.node_id && act.node_id > 0) {
        return { key: `intent:${act.node_id}`, role: "worker" };
      }
      return { key: `worker:${w}`, role: "worker" };
    };

    for (const act of sortedActs) {
      const w = act.worker || "system";
      const { key, role } = sessionKeyFor(act);
      let acc = stats.get(key);
      if (!acc) {
        acc = {
          id: key,
          role,
          workerName: w,
          count: 0,
          lastAt: act.created_at,
          lastTsMs: Date.parse(act.created_at) || 0,
          intentId: act.node_id,
          hasError: false,
          lastKind: act.kind,
          lastToolUseClosed: true,
        };
        stats.set(key, acc);
      }
      acc.count++;
      acc.lastKind = act.kind;
      const ms = Date.parse(act.created_at) || 0;
      if (ms >= acc.lastTsMs) {
        acc.lastTsMs = ms;
        acc.lastAt = act.created_at;
      }
      if (act.node_id && (!acc.intentId || act.node_id !== acc.intentId)) {
        acc.intentId = act.node_id;
      }
      if (act.kind === "result") {
        acc.hasError = Boolean(act.is_error);
        acc.lastToolUseClosed = true;
      } else if (act.kind === "tool_use" && act.tool_use_id) {
        acc.lastToolUseClosed = closedToolUses.has(act.tool_use_id);
      }
    }

    const toRow = (key: string): SessionRow => {
      const acc = stats.get(key)!;
      const role = acc.role;
      const node = acc.intentId ? intentById.get(acc.intentId) : undefined;
      const title =
        key === "claudecode"
          ? "Claude Code 总Agent"
          : key === "mainagent"
            ? t("wb.center.group.main")
            : key === "planner"
              ? t("wb.center.group.planner")
              : key === "system"
                ? t("wb.center.group.system")
                : acc.workerName;

      if (role === "system") {
        return {
          id: key,
          role,
          title,
          status: "done",
          live: false,
          count: acc.count,
          lastCreatedAt: acc.lastAt,
        };
      }

      const terminalByResult = acc.lastKind === "result";
      let status = node?.state || (terminalByResult ? (acc.hasError ? "blocked" : "done") : "running");

      if (terminalByResult) {
        status = acc.hasError ? "blocked" : status === "exhausted" || status === "stopped" ? status : "done";
      }

      // Sync with global task lifecycle: when task is paused/done/failed/timeout, nothing is live-spinning.
      let live = false;
      if (!taskIsRunning) {
        if (status === "running") {
          status = taskStatus === "paused" ? "paused" : taskStatus === "failed" || taskStatus === "timeout" ? "blocked" : "done";
        }
      } else if (!terminalByResult) {
        if (role === "worker") {
          live = status === "running" || !acc.lastToolUseClosed;
        } else if (role === "planner" || role === "mainagent") {
          live = !acc.lastToolUseClosed;
          if (!live && status === "running") {
            status = "done";
          }
        }
      }

      return {
        id: key,
        role,
        title,
        subtitle: node ? extractNodeText(node.payload).title || extractNodeText(node.payload).body || undefined : undefined,
        intentId: acc.intentId,
        status,
        live,
        count: acc.count,
        lastCreatedAt: acc.lastAt,
      };
    };

    const allRow: SessionRow = {
      id: "All",
      role: "all",
      title: t("wb.center.allWorkers"),
      status: taskIsRunning && streamState === "live" ? "active" : "done",
      live: false,
      count: activities.length,
    };

    const mainRows: SessionRow[] = [];
    if (stats.has("claudecode")) mainRows.push(toRow("claudecode"));
    if (stats.has("mainagent")) mainRows.push(toRow("mainagent"));
    const plannerRows: SessionRow[] = stats.has("planner") ? [toRow("planner")] : [];
    const systemRows: SessionRow[] = stats.has("system") ? [toRow("system")] : [];

    const workerKeys = Array.from(stats.keys())
      .filter((k) => stats.get(k)?.role === "worker")
      .sort((a, b) => {
        const ra = stats.get(a);
        const rb = stats.get(b);
        return (ra?.intentId ?? 0) - (rb?.intentId ?? 0) || a.localeCompare(b, undefined, { numeric: true });
      });

    const workerRows = workerKeys.map((k) => toRow(k));

    const q = searchQuery.trim().toLowerCase();
    const filterFn = (r: SessionRow) => {
      if (!q) return true;
      return (
        r.id.toLowerCase().includes(q) ||
        r.title.toLowerCase().includes(q) ||
        (r.subtitle && r.subtitle.toLowerCase().includes(q)) ||
        (r.intentId && `#${r.intentId}`.includes(q))
      );
    };

    const groups = {
      mainagent: mainRows.filter(filterFn),
      planner: plannerRows.filter(filterFn),
      system: systemRows.filter(filterFn),
      worker: workerRows.filter(filterFn),
    };

    const flat = [allRow, ...mainRows, ...plannerRows, ...systemRows, ...workerRows];
    const current = flat.find((r) => r.id === workerFilter) ?? allRow;

    return { groupedRows: groups, activeSession: current, allRows: flat };
  }, [activities, graph, searchQuery, streamState, t, taskIsRunning, taskStatus, workerFilter]);

  const filteredActivities = useMemo(() => {
    const sorted = [...activities].sort((a, b) => a.id - b.id);
    if (workerFilter === "All") return sorted;
    if (workerFilter.startsWith("intent:")) {
      const targetIntent = Number(workerFilter.slice("intent:".length));
      return sorted.filter((a) => a.node_id === targetIntent);
    }
    if (workerFilter.startsWith("worker:")) {
      const targetWorker = workerFilter.slice("worker:".length);
      return sorted.filter((a) => (a.worker || "system") === targetWorker && !a.node_id);
    }
    return sorted.filter((a) => (a.worker || "system") === workerFilter);
  }, [activities, workerFilter]);

  // Pair tool_use + tool_result by tool_use_id and group contiguous pty_chunk / compile_log
  const timeline = useMemo<TimelineItem[]>(() => {
    const resultMap = new Map<string, Activity>();
    const toolUseIds = new Set<string>();
    for (const act of filteredActivities) {
      if (act.kind === "tool_result" && act.tool_use_id) {
        resultMap.set(act.tool_use_id, act);
      } else if (act.kind === "tool_use" && act.tool_use_id) {
        toolUseIds.add(act.tool_use_id);
      }
    }

    const items: TimelineItem[] = [];
    const consumedResultIds = new Set<number>();

    for (const act of filteredActivities) {
      if (act.kind === "tool_result" && act.tool_use_id) {
        if (consumedResultIds.has(act.id) || toolUseIds.has(act.tool_use_id)) {
          continue;
        }
      }

      if (act.kind === "tool_use") {
        const matchedResult = act.tool_use_id ? resultMap.get(act.tool_use_id) : undefined;
        if (matchedResult) consumedResultIds.add(matchedResult.id);
        items.push({
          type: "tool_pair",
          key: `tool-${act.id}`,
          toolUse: act,
          toolResult: matchedResult,
        });
        continue;
      }

      if (act.kind === "pty_chunk" || act.kind === "compile_log") {
        const last = items[items.length - 1];
        if (
          last &&
          last.type === "terminal_group" &&
          last.kind === act.kind &&
          last.worker === act.worker &&
          last.tool === act.tool
        ) {
          last.chunks.push(act);
        } else {
          items.push({
            type: "terminal_group",
            key: `term-${act.kind}-${act.id}`,
            kind: act.kind,
            worker: act.worker,
            tool: act.tool,
            chunks: [act],
          });
        }
        continue;
      }

      items.push({
        type: "single",
        key: `act-${act.id}`,
        activity: act,
      });
    }

    return items;
  }, [filteredActivities]);

  // Snap instantly to bottom on initial open or switching sessions; stay sticky when pinned at bottom.
  const handleScroll = useCallback(() => {
    const el = scrollRef.current;
    if (!el) return;
    atBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 72;
  }, []);

  const hiddenEarlierCount = Math.max(0, timeline.length - visibleCount);
  const visibleTimeline = useMemo(
    () => (hiddenEarlierCount > 0 ? timeline.slice(-visibleCount) : timeline),
    [timeline, hiddenEarlierCount, visibleCount],
  );

  useLayoutEffect(() => {
    const el = scrollRef.current;
    if (!el) return;
    const filterChanged = prevFilterRef.current !== workerFilter;
    prevFilterRef.current = workerFilter;

    if (filterChanged) {
      setVisibleCount(120);
    }

    if (filterChanged || (!initialSnapDoneRef.current && visibleTimeline.length > 0)) {
      el.scrollTop = el.scrollHeight;
      atBottomRef.current = true;
      if (visibleTimeline.length > 0) {
        initialSnapDoneRef.current = true;
      }
      return;
    }

    if (autoScroll && atBottomRef.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [visibleTimeline.length, workerFilter, autoScroll]);

  // Resizable inner divider between Session List and Timeline
  const startListResize = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      e.preventDefault();
      const startX = e.clientX;
      const startW = listWidth;
      const onMove = (ev: PointerEvent) => {
        const next = Math.min(380, Math.max(176, startW + (ev.clientX - startX)));
        setListWidth(next);
      };
      const onUp = () => {
        window.removeEventListener("pointermove", onMove);
        window.removeEventListener("pointerup", onUp);
      };
      window.addEventListener("pointermove", onMove);
      window.addEventListener("pointerup", onUp);
    },
    [listWidth],
  );

  const isCollapsed = (key: string, defaultCollapsed = true) => {
    if (key in collapsedMap) return collapsedMap[key];
    return defaultCollapsed;
  };

  const toggleCollapsed = (key: string, defaultCollapsed = true) => {
    setCollapsedMap((prev) => ({
      ...prev,
      [key]: !(key in prev ? prev[key] : defaultCollapsed),
    }));
  };

  const sseLabel =
    streamState === "live"
      ? t("wb.center.sseLive")
      : streamState === "connecting"
        ? t("wb.center.sseConnecting")
        : streamState === "reconnecting"
          ? t("wb.center.sseReconnecting")
          : t("wb.center.sseOffline");

  const hasAnyGroupMatch =
    groupedRows.mainagent.length > 0 ||
    groupedRows.planner.length > 0 ||
    groupedRows.system.length > 0 ||
    groupedRows.worker.length > 0;

  return (
    <div className="flex h-full min-w-0 flex-col overflow-hidden bg-background">
      {/* Top Workbench Stream Status Bar */}
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border bg-card/80 px-3 py-2">
        <div className="flex items-center gap-2 min-w-0">
          <button
            type="button"
            onClick={() => setListOpen((o) => !o)}
            title={t("wb.center.toggleList")}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-secondary/60 px-2 py-1 text-xs font-medium text-secondary-foreground hover:bg-accent transition-all duration-150 active:scale-[0.98] cursor-pointer"
          >
            {listOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
            <span>{t("wb.center.sessionsTitle")}</span>
            <span className="rounded-full bg-primary/15 px-1.5 py-0.2 font-mono text-[10px] font-semibold text-primary">
              {Math.max(0, allRows.length - 1)}
            </span>
          </button>

          <div className="flex items-center gap-1.5 min-w-0 text-xs">
            <span className="font-semibold text-foreground truncate">{activeSession.title}</span>
            {activeSession.intentId ? (
              <span className="rounded bg-secondary px-1.5 py-0.5 font-mono text-[10px] text-secondary-foreground shrink-0">
                #{activeSession.intentId}
              </span>
            ) : null}
          </div>
        </div>

        <div className="flex items-center gap-2 font-mono text-[11px]">
          <label className="flex items-center gap-1.5 text-muted-foreground cursor-pointer select-none">
            <input
              type="checkbox"
              checked={autoScroll}
              onChange={(e) => setAutoScroll(e.target.checked)}
              className="h-3.5 w-3.5 accent-primary"
            />
            {t("wb.center.autoScroll")}
          </label>
          <span className="text-border">|</span>
          <span className="text-muted-foreground hidden sm:inline">
            {t("wb.center.cursor")} #{lastCursor}
          </span>
          <span
            className={`inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 transition-colors ${
              streamState === "live"
                ? "border-teal-500/40 bg-teal-50 text-teal-700 dark:bg-teal-500/15 dark:text-teal-300"
                : streamState === "connecting" || streamState === "reconnecting"
                  ? "border-amber-500/40 bg-amber-50 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300"
                  : "border-rose-500/40 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300"
            }`}
          >
            <span
              className={`h-1.5 w-1.5 rounded-full ${
                streamState === "live"
                  ? "bg-teal-500 animate-pulse"
                  : streamState === "offline"
                    ? "bg-rose-500"
                    : "bg-amber-500 animate-pulse"
              }`}
            />
            {sseLabel}
          </span>
          {onToggleMaximize && (
            <button
              type="button"
              onClick={onToggleMaximize}
              title={isMaximized ? t("wb.focusRestore") : t("wb.focusMaximize")}
              className="inline-flex h-6 w-6 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground transition-colors cursor-pointer"
            >
              {isMaximized ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
            </button>
          )}
        </div>
      </div>

      {/* ARTEX-style Split: Left Grouped Agent/Worker List + Resizer + Right Transcript */}
      <div className="flex min-h-0 min-w-0 flex-1 flex-col md:flex-row overflow-hidden">
        {listOpen && (
          <>
            <aside
              style={{ "--rb-session-w": `${listWidth}px` } as React.CSSProperties}
              className="rb-enter flex w-full md:w-[var(--rb-session-w)] shrink-0 flex-col border-b md:border-b-0 md:border-r border-border bg-sidebar/60 max-h-56 md:max-h-none overflow-hidden"
            >
              <div className="border-b border-border/80 p-2">
                <div className="relative">
                  <Search className="pointer-events-none absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
                  <input
                    type="text"
                    value={searchQuery}
                    onChange={(e) => setSearchQuery(e.target.value)}
                    placeholder={t("wb.center.searchWorkers")}
                    className="w-full rounded-md border border-border bg-card pl-7 pr-2 py-1 text-[11px] text-foreground placeholder:text-muted-foreground focus:border-primary focus:outline-none transition-colors"
                  />
                </div>
              </div>

              <div className="flex-1 overflow-y-auto p-2 space-y-3">
                <button
                  type="button"
                  onClick={() => setWorkerFilter("All")}
                  className={`group flex w-full items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-left transition-all duration-150 cursor-pointer ${
                    workerFilter === "All"
                      ? "border-primary/40 bg-accent text-accent-foreground shadow-2xs translate-x-[1px]"
                      : "border-transparent hover:bg-accent/50 text-foreground"
                  }`}
                >
                  <span className="flex min-w-0 items-center gap-2 text-xs font-medium">
                    <Layers className="h-3.5 w-3.5 shrink-0 text-primary" />
                    <span className="truncate">{t("wb.center.allWorkers")}</span>
                  </span>
                  <span className="rounded-full bg-background/80 border border-border px-1.5 py-0.2 font-mono text-[10px] text-muted-foreground tabular-nums">
                    {activities.length}
                  </span>
                </button>

                {(
                  [
                    { key: "mainagent", label: t("wb.center.group.main"), icon: User, rows: groupedRows.mainagent },
                    { key: "planner", label: t("wb.center.group.planner"), icon: Brain, rows: groupedRows.planner },
                    { key: "system", label: t("wb.center.group.system"), icon: History, rows: groupedRows.system },
                    { key: "worker", label: t("wb.center.group.workers"), icon: Radio, rows: groupedRows.worker },
                  ] as const
                ).map((grp) => {
                  if (grp.rows.length === 0) return null;
                  const GrpIcon = grp.icon;
                  return (
                    <div key={grp.key} className="space-y-1">
                      <div className="flex items-center justify-between px-2 py-0.5 text-[11px] font-medium text-muted-foreground">
                        <span className="flex items-center gap-1.5">
                          <GrpIcon className="h-3 w-3 text-primary/80" />
                          <span>{grp.label}</span>
                        </span>
                        <span className="font-mono text-[10px]">{grp.rows.length}</span>
                      </div>

                      <div className="space-y-0.5">
                        {grp.rows.map((row) => {
                          const active = workerFilter === row.id;
                          return (
                            <button
                              key={row.id}
                              type="button"
                              onClick={() => setWorkerFilter(row.id)}
                              title={row.subtitle || row.title}
                              className={`group flex w-full flex-col gap-0.5 rounded-lg border px-2.5 py-1.5 text-left transition-all duration-150 cursor-pointer ${
                                active
                                  ? "border-primary/40 bg-accent text-accent-foreground shadow-2xs translate-x-[1px]"
                                  : "border-transparent hover:bg-accent/50 text-foreground"
                              }`}
                            >
                              <div className="flex w-full min-w-0 items-center gap-1.5">
                                <SessionStatusIcon status={row.status} live={row.live} />
                                {row.intentId ? (
                                  <span className="shrink-0 rounded bg-background/90 border border-border px-1 py-0.2 font-mono text-[10px] tabular-nums text-muted-foreground">
                                    #{row.intentId}
                                  </span>
                                ) : null}
                                <span className="min-w-0 flex-1 truncate font-mono text-xs font-medium">
                                  {row.title}
                                </span>
                                {row.live ? (
                                  <span className="inline-flex items-center gap-1 rounded-full bg-teal-500/15 px-1.5 py-0.2 text-[10px] font-medium text-teal-700 dark:text-teal-300 shrink-0">
                                    <span className="h-1 w-1 rounded-full bg-teal-500 animate-pulse" />
                                    {t("wb.center.liveTag")}
                                  </span>
                                ) : (
                                  <span className="rounded-full bg-muted px-1.5 py-0.2 font-mono text-[10px] text-muted-foreground tabular-nums shrink-0">
                                    {row.count}
                                  </span>
                                )}
                              </div>
                              {row.subtitle && (
                                <p className="line-clamp-1 pl-5 text-[11px] text-muted-foreground">{row.subtitle}</p>
                              )}
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  );
                })}

                {!hasAnyGroupMatch && activities.length > 0 && (
                  <div className="px-2 py-4 text-center text-[11px] text-muted-foreground">
                    {t("wb.center.noMatchWorkers")}
                  </div>
                )}
              </div>
            </aside>

            {/* Draggable vertical resizer between Session List & Timeline */}
            <div
              onPointerDown={startListResize}
              title={t("wb.resizeHint")}
              className="hidden md:flex w-1.5 shrink-0 cursor-col-resize items-center justify-center bg-transparent hover:bg-teal-500/25 active:bg-teal-500/40 transition-colors"
            >
              <div className="h-8 w-0.5 rounded-full bg-border" />
            </div>
          </>
        )}

        {/* Right: Active Session Transcript */}
        <div className="flex min-w-0 min-h-0 flex-1 flex-col overflow-hidden">
          {activeSession.subtitle && (
            <div className="rb-enter shrink-0 border-b border-border bg-secondary/45 px-3.5 py-2 text-xs text-secondary-foreground flex items-center justify-between gap-2 min-w-0">
              <div className="min-w-0 flex-1 truncate font-medium" title={activeSession.subtitle}>
                {activeSession.subtitle}
              </div>
              <span className="shrink-0 font-mono text-[10px] text-muted-foreground">
                {activeSession.count} {t("wb.center.eventsCount")}
              </span>
            </div>
          )}

          <div
            ref={scrollRef}
            onScroll={handleScroll}
            className="flex-1 min-w-0 overflow-y-auto overflow-x-hidden p-3 space-y-2.5"
          >
            {visibleTimeline.length === 0 ? (
              <div className="flex h-full flex-col items-center justify-center text-center py-12">
                <Terminal className="mb-2 h-7 w-7 text-teal-500/60" />
                <p className="font-mono text-xs text-muted-foreground">{t("wb.center.waiting")}</p>
                <p className="mt-1 font-mono text-[11px] text-muted-foreground/80 max-w-sm">
                  {t("wb.center.waitingHint")}
                </p>
              </div>
            ) : (
              <>
                {hiddenEarlierCount > 0 ? (
                  <div className="flex justify-center pb-1">
                    <button
                      type="button"
                      onClick={() => setVisibleCount((n) => n + 120)}
                      className="rounded-full border border-border bg-card px-3 py-1 font-mono text-[11px] text-muted-foreground hover:bg-accent hover:text-foreground transition-colors cursor-pointer"
                    >
                      还有 {hiddenEarlierCount} 条更早记录 · 点击展开 +120
                    </button>
                  </div>
                ) : (
                  hasMoreEarlier &&
                  onLoadEarlier && (
                    <div className="flex justify-center pb-1">
                      <button
                        type="button"
                        disabled={loadingEarlier}
                        onClick={onLoadEarlier}
                        className="inline-flex items-center gap-1.5 rounded-full border border-border bg-card px-3 py-1 font-mono text-[11px] text-muted-foreground hover:bg-accent hover:text-foreground transition-colors disabled:opacity-50 cursor-pointer"
                      >
                        {loadingEarlier && <Loader2 className="h-3 w-3 animate-spin" />}
                        加载更早数据库历史记录 (+200)
                      </button>
                    </div>
                  )
                )}
                {visibleTimeline.map((item) => {
                  if (item.type === "tool_pair") {
                    return (
                      <ToolPairCard
                        key={item.key}
                        toolUse={item.toolUse}
                        toolResult={item.toolResult}
                        collapsed={isCollapsed(item.key, true)}
                        onToggle={() => toggleCollapsed(item.key, true)}
                      />
                    );
                  }

                  if (item.type === "terminal_group") {
                    return (
                      <TerminalGroupCard
                        key={item.key}
                        item={item}
                        collapsed={isCollapsed(item.key, false)}
                        onToggle={() => toggleCollapsed(item.key, false)}
                      />
                    );
                  }

                  return (
                    <SingleActivityCard
                      key={item.key}
                      activity={item.activity}
                      collapsed={isCollapsed(item.key, true)}
                      onToggle={() => toggleCollapsed(item.key, true)}
                    />
                  );
                })}
              </>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}

const MAX_INLINE_PREVIEW = 8000;

function BoundedTextBlock({
  text,
  formatAsJson = false,
  className,
}: {
  text: string;
  formatAsJson?: boolean;
  className: string;
}) {
  const [expanded, setExpanded] = useState(false);
  const tooLong = text.length > MAX_INLINE_PREVIEW;
  const displayRaw = tooLong && !expanded ? text.slice(0, MAX_INLINE_PREVIEW) : text;
  const rendered = formatAsJson && !tooLong ? formatJson(displayRaw) : displayRaw;

  return (
    <div>
      <pre className={className}>{rendered}</pre>
      {tooLong && (
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          className="mt-1 font-mono text-[10px] text-primary hover:underline cursor-pointer"
        >
          {expanded ? "收起超长文本" : `内容较大 (${Math.round(text.length / 1024)} KB)，仅显示前 8KB · 点击查看全部`}
        </button>
      )}
    </div>
  );
}

function BoundedMarkdown({ text, compact = true }: { text: string; compact?: boolean }) {
  const [expanded, setExpanded] = useState(false);
  const tooLong = text.length > MAX_INLINE_PREVIEW;
  const slice = tooLong && !expanded ? text.slice(0, MAX_INLINE_PREVIEW) + "\n\n…" : text;
  return (
    <div>
      <Markdown text={slice} compact={compact} />
      {tooLong && (
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          className="mt-1 font-mono text-[10px] text-primary hover:underline cursor-pointer"
        >
          {expanded ? "收起超长正文" : `正文较大 (${Math.round(text.length / 1024)} KB) · 点击展开全部`}
        </button>
      )}
    </div>
  );
}

function WorkerTag({ worker, nodeId }: { worker: string; nodeId?: number | null }) {
  return (
    <span className="inline-flex shrink-0 items-center gap-1 font-mono text-[11px]">
      {worker && (
        <span className="rounded border border-teal-500/25 bg-teal-50 px-1.5 py-0.5 text-teal-700 dark:bg-teal-500/15 dark:text-teal-300">
          {worker}
        </span>
      )}
      {nodeId ? <span className="text-muted-foreground">#{nodeId}</span> : null}
    </span>
  );
}

const ToolPairCard = React.memo(function ToolPairCard({
  toolUse,
  toolResult,
  collapsed,
  onToggle,
}: {
  toolUse: Activity;
  toolResult?: Activity;
  collapsed: boolean;
  onToggle: () => void;
}) {
  const { t } = useI18n();
  const isRunning = !toolResult;
  const isError = Boolean(toolResult?.is_error);

  return (
    <div
      className={`rb-enter rb-card-hover min-w-0 overflow-hidden rounded-lg border bg-card transition-all duration-200 ${
        isError
          ? "border-rose-400/50"
          : isRunning
            ? "border-teal-500/50 ring-1 ring-teal-500/15"
            : "border-border"
      }`}
    >
      <button
        type="button"
        onClick={onToggle}
        className="flex w-full min-w-0 items-center justify-between gap-2 px-3 py-2 text-left cursor-pointer hover:bg-accent/35 transition-colors rounded-lg"
      >
        <div className="flex min-w-0 flex-1 items-center gap-2 overflow-hidden">
          {collapsed ? (
            <ChevronRight className="h-3.5 w-3.5 text-muted-foreground shrink-0 transition-transform duration-150" />
          ) : (
            <ChevronDown className="h-3.5 w-3.5 text-teal-600 shrink-0 transition-transform duration-150" />
          )}
          <Wrench className="h-3.5 w-3.5 text-teal-600 dark:text-teal-400 shrink-0" />
          <span className="font-mono text-xs font-semibold text-foreground shrink-0">
            {toolUse.tool || "tool"}
          </span>
          <WorkerTag worker={toolUse.worker} nodeId={toolUse.node_id} />
          <span className="min-w-0 flex-1 truncate font-mono text-xs text-muted-foreground">
            {toolResult?.summary || toolUse.summary}
          </span>
        </div>

        <div className="flex items-center gap-2 shrink-0 font-mono text-[11px]">
          {isRunning ? (
            <span className="inline-flex items-center gap-1 rounded-full border border-teal-500/40 bg-teal-50 px-2 py-0.5 text-teal-700 dark:bg-teal-500/15 dark:text-teal-300">
              <Loader2 className="h-3 w-3 animate-spin" />
              {t("wb.center.running")}
            </span>
          ) : isError ? (
            <span className="inline-flex items-center gap-1 rounded-full border border-rose-500/40 bg-rose-50 px-2 py-0.5 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300">
              <XCircle className="h-3 w-3" />
              {t("wb.center.error")}
            </span>
          ) : (
            <span className="inline-flex items-center gap-1 rounded-full border border-emerald-500/40 bg-emerald-50 px-2 py-0.5 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300">
              <CheckCircle2 className="h-3 w-3" />
              {t("wb.center.ok")}
            </span>
          )}
          <span className="text-muted-foreground">{formatTime(toolUse.created_at)}</span>
        </div>
      </button>

      {!collapsed && (
        <div className="border-t border-border bg-muted/25 p-3 space-y-2 min-w-0 overflow-hidden">
          <div className="min-w-0">
            <div className="mb-1 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
              {t("wb.center.toolInput")} {toolUse.tool_use_id ? `(${toolUse.tool_use_id})` : ""}
            </div>
            <BoundedTextBlock
              text={toolUse.detail || toolUse.summary || "{}"}
              formatAsJson={Boolean(toolUse.detail)}
              className="max-h-48 overflow-auto rounded-md border border-border bg-background p-2 font-mono text-[11px] text-foreground whitespace-pre-wrap [overflow-wrap:anywhere]"
            />
          </div>

          {toolResult && (
            <div className="min-w-0">
              <div className="mb-1 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                {t("wb.center.toolResult")} {toolResult.is_error ? "(ERROR)" : ""}
              </div>
              <BoundedTextBlock
                text={toolResult.detail || toolResult.summary || t("wb.center.emptyOutput")}
                className={`max-h-64 overflow-auto rounded-md border p-2 font-mono text-[11px] whitespace-pre-wrap [overflow-wrap:anywhere] ${
                  toolResult.is_error
                    ? "border-rose-500/35 bg-rose-50 text-rose-800 dark:bg-rose-500/10 dark:text-rose-200"
                    : "border-border bg-background text-foreground"
                }`}
              />
            </div>
          )}
        </div>
      )}
    </div>
  );
});

const TerminalGroupCard = React.memo(function TerminalGroupCard({
  item,
  collapsed,
  onToggle,
}: {
  item: Extract<TimelineItem, { type: "terminal_group" }>;
  collapsed: boolean;
  onToggle: () => void;
}) {
  const { t } = useI18n();
  const isCompile = item.kind === "compile_log";
  const combinedText = item.chunks
    .map((c) => c.detail || c.summary)
    .filter(Boolean)
    .join("");
  const lineCount = combinedText ? combinedText.split("\n").length : item.chunks.length;
  const lastChunk = item.chunks[item.chunks.length - 1];

  return (
    <div className="rb-enter min-w-0 rounded-lg border border-border bg-card overflow-hidden">
      <button
        type="button"
        onClick={onToggle}
        className="flex w-full min-w-0 items-center justify-between gap-2 bg-secondary/45 px-3 py-1.5 text-left hover:bg-secondary/75 transition-colors cursor-pointer"
      >
        <div className="flex min-w-0 flex-1 items-center gap-2 font-mono text-xs overflow-hidden">
          {collapsed ? (
            <ChevronRight className="h-3.5 w-3.5 text-muted-foreground shrink-0" />
          ) : (
            <ChevronDown className="h-3.5 w-3.5 text-teal-600 shrink-0" />
          )}
          {isCompile ? (
            <Hammer className="h-3.5 w-3.5 text-amber-600 shrink-0" />
          ) : (
            <Terminal className="h-3.5 w-3.5 text-teal-600 shrink-0" />
          )}
          <span
            className={`shrink-0 font-semibold ${
              isCompile ? "text-amber-700 dark:text-amber-300" : "text-teal-700 dark:text-teal-300"
            }`}
          >
            {isCompile ? "compile_log" : "pty_chunk"}
          </span>
          <WorkerTag worker={item.worker} nodeId={lastChunk?.node_id} />
          {item.tool && <span className="truncate text-muted-foreground">[{item.tool}]</span>}
        </div>

        <div className="flex shrink-0 items-center gap-2 font-mono text-[11px] text-muted-foreground">
          <span>
            {item.chunks.length} {t("wb.center.chunks")} · {lineCount} {t("wb.center.lines")}
          </span>
          <span>{formatTime(lastChunk?.created_at)}</span>
        </div>
      </button>

      {!collapsed && (
        <div className="border-t border-border bg-slate-900 p-3">
          <BoundedTextBlock
            text={combinedText || t("wb.center.noTermOutput")}
            className="max-h-72 overflow-auto font-mono text-[11px] leading-relaxed text-teal-200 whitespace-pre-wrap [overflow-wrap:anywhere]"
          />
        </div>
      )}
    </div>
  );
});

const SingleActivityCard = React.memo(function SingleActivityCard({
  activity,
  collapsed,
  onToggle,
}: {
  activity: Activity;
  collapsed: boolean;
  onToggle: () => void;
}) {
  const { t } = useI18n();

  if (activity.kind === "round") {
    return (
      <div className="rb-enter flex min-w-0 items-center gap-2 py-1">
        <div className="h-px flex-1 bg-border" />
        <span className="inline-flex max-w-full items-center gap-1.5 rounded-full border border-teal-500/30 bg-teal-50/80 dark:bg-teal-500/10 px-2.5 py-0.5 font-mono text-[11px] text-teal-800 dark:text-teal-200 truncate">
          <Cpu className="h-3 w-3 shrink-0 text-teal-600 dark:text-teal-400" />
          {activity.worker ? `${activity.worker} · ` : ""}
          {activity.summary || `Round #${activity.id}`}
          <span className="opacity-70">{formatTime(activity.created_at)}</span>
        </span>
        <div className="h-px flex-1 bg-border" />
      </div>
    );
  }

  if (activity.kind === "thinking") {
    return (
      <div className="rb-enter min-w-0 overflow-hidden rounded-lg border border-border bg-card">
        <button
          type="button"
          onClick={onToggle}
          className="flex w-full min-w-0 items-center justify-between gap-2 px-3 py-1.5 text-left hover:bg-accent/35 transition-colors cursor-pointer rounded-lg"
        >
          <div className="flex min-w-0 flex-1 items-center gap-2 font-mono text-xs text-muted-foreground overflow-hidden">
            {collapsed ? (
              <ChevronRight className="h-3.5 w-3.5 shrink-0" />
            ) : (
              <ChevronDown className="h-3.5 w-3.5 text-teal-600 shrink-0" />
            )}
            <Brain className="h-3.5 w-3.5 text-cyan-600 dark:text-cyan-400 shrink-0" />
            <span className="text-cyan-700 dark:text-cyan-300 font-medium shrink-0">{t("wb.center.thinking")}</span>
            <WorkerTag worker={activity.worker} nodeId={activity.node_id} />
            <span className="min-w-0 flex-1 truncate">{activity.summary}</span>
          </div>
          <span className="font-mono text-[11px] text-muted-foreground shrink-0">{formatTime(activity.created_at)}</span>
        </button>
        {!collapsed && (
          <div className="border-t border-border bg-muted/25 px-3 py-2">
            <BoundedTextBlock
              text={activity.detail || activity.summary}
              className="font-mono text-xs text-muted-foreground whitespace-pre-wrap [overflow-wrap:anywhere] leading-relaxed"
            />
          </div>
        )}
      </div>
    );
  }

  if (activity.kind === "intercept_request") {
    return (
      <div className="rb-enter min-w-0 overflow-hidden rounded-lg border border-amber-500/40 bg-amber-50 dark:bg-amber-500/10 p-3">
        <div className="flex flex-wrap items-center justify-between gap-2 mb-1 min-w-0">
          <div className="flex min-w-0 flex-1 items-center gap-2 font-mono text-xs font-semibold text-amber-800 dark:text-amber-300">
            <ShieldAlert className="h-4 w-4 shrink-0" />
            <span className="truncate">{t("wb.center.interceptGateReq")}</span>
            <WorkerTag worker={activity.worker} nodeId={activity.node_id} />
          </div>
          <span className="font-mono text-[11px] text-amber-700/80 dark:text-amber-200/70 shrink-0">
            {formatTime(activity.created_at)}
          </span>
        </div>
        <p className="text-xs text-amber-900 dark:text-amber-100 whitespace-pre-wrap [overflow-wrap:anywhere]">
          {activity.summary}
        </p>
        {activity.detail && (
          <pre className="mt-2 max-h-36 overflow-auto rounded-md border border-amber-500/30 bg-background/90 p-2 font-mono text-[11px] text-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">
            {formatJson(activity.detail)}
          </pre>
        )}
      </div>
    );
  }

  if (activity.kind === "usage") {
    return (
      <div className="rb-enter flex min-w-0 flex-wrap items-center justify-between gap-2 rounded-md border border-border/80 bg-muted/35 px-2.5 py-1 font-mono text-[11px] text-muted-foreground">
        <div className="flex min-w-0 items-center gap-2 overflow-hidden">
          <span className="shrink-0">{t("wb.center.usage")}</span>
          <WorkerTag worker={activity.worker} nodeId={activity.node_id} />
          <span className="truncate">{activity.summary}</span>
        </div>
        <span className="shrink-0">
          in: {activity.input_tokens ?? 0} / out: {activity.output_tokens ?? 0} · {formatTime(activity.created_at)}
        </span>
      </div>
    );
  }

  if (activity.kind === "result") {
    return (
      <div
        className={`rb-enter min-w-0 overflow-hidden rounded-lg border p-3 ${
          activity.is_error
            ? "border-rose-500/40 bg-rose-50 dark:bg-rose-500/10"
            : "border-emerald-500/40 bg-emerald-50 dark:bg-emerald-500/10"
        }`}
      >
        <div className="flex flex-wrap items-start justify-between gap-2 mb-1.5 font-mono text-xs min-w-0">
          <div className="flex min-w-0 flex-1 items-start gap-2">
            {activity.is_error ? (
              <AlertTriangle className="mt-0.5 h-4 w-4 text-rose-500 shrink-0" />
            ) : (
              <CheckCircle2 className="mt-0.5 h-4 w-4 text-emerald-600 shrink-0" />
            )}
            <div className="min-w-0 flex-1 space-y-1">
              <div className="flex flex-wrap items-center gap-1.5">
                <WorkerTag worker={activity.worker} nodeId={activity.node_id} />
                <span className="text-[11px] text-muted-foreground">{formatTime(activity.created_at)}</span>
              </div>
              <div
                className={`whitespace-pre-wrap [overflow-wrap:anywhere] font-semibold ${
                  activity.is_error
                    ? "text-rose-800 dark:text-rose-200"
                    : "text-emerald-800 dark:text-emerald-200"
                }`}
              >
                {activity.summary || t("wb.center.execResult")}
              </div>
            </div>
          </div>
        </div>
        {activity.detail && activity.detail !== activity.summary && (
          <div className="mt-1.5 border-t border-black/5 dark:border-white/10 pt-1.5">
            <BoundedMarkdown text={activity.detail} compact />
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="rb-enter min-w-0 overflow-hidden rounded-lg border border-border bg-card p-3 shadow-2xs">
      <div className="mb-1.5 flex items-center justify-between gap-2 min-w-0">
        <div className="flex min-w-0 items-center gap-2 font-mono text-xs overflow-hidden">
          <Bot className="h-3.5 w-3.5 text-teal-600 dark:text-teal-400 shrink-0" />
          <span className="text-foreground font-medium shrink-0">{activity.kind}</span>
          <WorkerTag worker={activity.worker} nodeId={activity.node_id} />
        </div>
        <span className="font-mono text-[11px] text-muted-foreground shrink-0">{formatTime(activity.created_at)}</span>
      </div>
      <BoundedMarkdown text={activity.detail || activity.summary} compact />
    </div>
  );
});
