"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import Link from "next/link";
import {
  FileText,
  LayoutGrid,
  Loader2,
  Pause,
  Play,
  RefreshCw,
  RotateCw,
  ShieldCheck,
  Upload,
} from "lucide-react";
import {
  cancelClaudeCodeChat,
  controlTask,
  decideInterceptPending,
  getActivityHistory,
  getClaudeCodeThread,
  getSettings,
  getTask,
  getTaskArtifacts,
  getTaskChatHistory,
  getTaskGraph,
  getTaskSymbols,
  listInterceptAudit,
  listInterceptPending,
  listTaskDeliverables,
  sendClaudeCodeChatAsync,
  sendTaskChat,
  steerTaskIntent,
  updateSettings,
  uploadTaskSamples,
} from "@/lib/api";
import { getCached, isPageVisible, setCached } from "@/lib/cache";
import { computeCoverage } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type {
  Activity,
  AppSettings,
  BuildArtifact,
  ChatTurn,
  ChatTurnTrace,
  CoverageStats,
  GraphOverview,
  InterceptAudit,
  InterceptPending,
  LiveChatSnapshot,
  StreamProgress,
  SymbolItem,
  Task,
  TaskDeliverablesResponse,
} from "@/lib/types";
import { CenterPane } from "./center-pane";
import { LeftPane } from "./left-pane";
import { applyStreamProgress } from "./live-agent-trace";
import { RightPane } from "./right-pane";
import { StatusBadge } from "./status-badge";

const SPLIT_STORAGE_KEY = "rebench_wb_split_v1";
const DEFAULT_SPLITS: [number, number, number] = [26, 48, 26];

export function TaskWorkbench({ taskId }: { taskId: string }) {
  const { t } = useI18n();

  const [task, setTask] = useState<Task | null>(() => getCached<Task>(`wb_${taskId}_task`, 15_000)?.data ?? null);
  const [graph, setGraph] = useState<GraphOverview | null>(() => getCached<GraphOverview>(`wb_${taskId}_graph`, 15_000)?.data ?? null);
  const [symbols, setSymbols] = useState<SymbolItem[]>(() => getCached<SymbolItem[]>(`wb_${taskId}_symbols`, 20_000)?.data ?? []);
  const [symbolsTotal, setSymbolsTotal] = useState<number>(() => getCached<number>(`wb_${taskId}_sym_total`, 20_000)?.data ?? 0);
  const [symbolsCoverage, setSymbolsCoverage] = useState<CoverageStats | null>(null);
  const [symbolKind, setSymbolKind] = useState<string>("");
  const [symbolQuery, setSymbolQuery] = useState<string>("");

  const [artifacts, setArtifacts] = useState<BuildArtifact[]>(() => getCached<BuildArtifact[]>(`wb_${taskId}_arts`, 20_000)?.data ?? []);
  const [deliverables, setDeliverables] = useState<TaskDeliverablesResponse | null>(null);
  const [uploadingSamples, setUploadingSamples] = useState(false);
  const uploadInputRef = useRef<HTMLInputElement | null>(null);
  const [pendingItems, setPendingItems] = useState<InterceptPending[]>([]);
  const [auditItems, setAuditItems] = useState<InterceptAudit[]>([]);
  const [chatAgentMode, setChatAgentMode] = useState<"claudecode" | "mainagent">("claudecode");
  const [claudeTurns, setClaudeTurns] = useState<ChatTurn[]>([]);
  const [claudeBusy, setClaudeBusy] = useState<boolean>(false);
  const [claudeCancelling, setClaudeCancelling] = useState<boolean>(false);
  const [mainTurns, setMainTurns] = useState<ChatTurn[]>([]);
  const [liveClaudeTrace, setLiveClaudeTrace] = useState<LiveChatSnapshot | null>(null);
  const [liveMainTrace, setLiveMainTrace] = useState<LiveChatSnapshot | null>(null);

  const [activities, setActivities] = useState<Activity[]>(() => getCached<Activity[]>(`wb_${taskId}_acts`, 15_000)?.data ?? []);
  const activityMapRef = useRef<Map<number, Activity>>(new Map());
  const lastCursorRef = useRef<number>(0);
  const initialCursorRef = useRef<number>(0);
  const oldestIdRef = useRef<number>(0);
  const [lastCursor, setLastCursor] = useState<number>(0);
  const [hasMoreEarlier, setHasMoreEarlier] = useState<boolean>(false);
  const [loadingEarlier, setLoadingEarlier] = useState<boolean>(false);
  const [streamState, setStreamState] = useState<"connecting" | "live" | "reconnecting" | "offline">("connecting");

  const [loading, setLoading] = useState<boolean>(() => !getCached<Task>(`wb_${taskId}_task`, 15_000));
  const [loadError, setLoadError] = useState<string | null>(null);
  const [controlBusy, setControlBusy] = useState<string | null>(null);
  const [controlError, setControlError] = useState<string | null>(null);

  // Modular Resizable Panes + Focus Maximize + Permission Mode
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [paneSplits, setPaneSplits] = useState<[number, number, number]>(DEFAULT_SPLITS);
  const [focusedPane, setFocusedPane] = useState<"left" | "center" | "right" | null>(null);
  const [settings, setSettings] = useState<AppSettings | null>(null);
  const [permBusy, setPermBusy] = useState(false);

  useEffect(() => {
    try {
      const raw = window.localStorage.getItem(SPLIT_STORAGE_KEY);
      if (raw) {
        const arr = JSON.parse(raw) as unknown;
        if (
          Array.isArray(arr) &&
          arr.length === 3 &&
          arr.every((n) => typeof n === "number" && Number.isFinite(n) && n >= 14 && n <= 72)
        ) {
          setPaneSplits([arr[0], arr[1], arr[2]]);
        }
      }
    } catch {
      // ignore invalid saved split
    }
    getSettings()
      .then((s) => setSettings(s))
      .catch(() => {});
  }, []);

  const persistSplits = (next: [number, number, number]) => {
    setPaneSplits(next);
    try {
      window.localStorage.setItem(SPLIT_STORAGE_KEY, JSON.stringify(next));
    } catch {
      // ignore
    }
  };

  const resetLayout = () => {
    setFocusedPane(null);
    persistSplits(DEFAULT_SPLITS);
  };

  const startPaneDrag = useCallback(
    (which: "left-center" | "center-right", e: React.PointerEvent<HTMLDivElement>) => {
      e.preventDefault();
      const box = containerRef.current;
      if (!box) return;
      const totalWidth = box.getBoundingClientRect().width;
      if (totalWidth <= 0) return;

      const startX = e.clientX;
      const [s0, s1, s2] = paneSplits;

      const onMove = (ev: PointerEvent) => {
        const deltaPct = ((ev.clientX - startX) / totalWidth) * 100;
        const minPct = 15;
        if (which === "left-center") {
          const sum = s0 + s1;
          const next0 = Math.min(sum - minPct, Math.max(minPct, s0 + deltaPct));
          const next1 = sum - next0;
          persistSplits([Number(next0.toFixed(2)), Number(next1.toFixed(2)), s2]);
        } else {
          const sum = s1 + s2;
          const next1 = Math.min(sum - minPct, Math.max(minPct, s1 + deltaPct));
          const next2 = sum - next1;
          persistSplits([s0, Number(next1.toFixed(2)), Number(next2.toFixed(2))]);
        }
      };

      const onUp = () => {
        window.removeEventListener("pointermove", onMove);
        window.removeEventListener("pointerup", onUp);
      };

      window.addEventListener("pointermove", onMove);
      window.addEventListener("pointerup", onUp);
    },
    [paneSplits],
  );

  const handlePermissionModeChange = async (nextMode: string) => {
    if (!settings || permBusy) return;
    setPermBusy(true);
    try {
      const saved = await updateSettings({ ...settings, permission_mode: nextMode });
      setSettings(saved);
    } catch (err) {
      setControlError(err instanceof Error ? err.message : "Failed to switch permission mode");
    } finally {
      setPermBusy(false);
    }
  };

  const symbolFilterRef = useRef({ kind: "", q: "" });
  symbolFilterRef.current = { kind: symbolKind, q: symbolQuery };

  const refreshSymbols = useCallback(
    async (kindOverride?: string, qOverride?: string) => {
      const k = kindOverride !== undefined ? kindOverride : symbolFilterRef.current.kind;
      const q = qOverride !== undefined ? qOverride : symbolFilterRef.current.q;
      try {
        const res = await getTaskSymbols(taskId, { kind: k, q });
        setSymbols(res.symbols);
        setSymbolsTotal(res.total);
        setSymbolsCoverage(res.coverage);
        if (!k && !q) {
          setCached(`wb_${taskId}_symbols`, res.symbols);
          setCached(`wb_${taskId}_sym_total`, res.total);
        }
      } catch {
        // Keep last good symbols on transient refresh error
      }
    },
    [taskId],
  );

  const refreshDeliverables = useCallback(async () => {
    try {
      const data = await listTaskDeliverables(taskId);
      setDeliverables(data);
    } catch {
      // ignore transient error
    }
  }, [taskId]);

  const refreshAllData = useCallback(async () => {
    try {
      const [taskData, graphData, artifactsData, pendingData, auditData, delivData] = await Promise.all([
        getTask(taskId),
        getTaskGraph(taskId),
        getTaskArtifacts(taskId),
        listInterceptPending(taskId),
        listInterceptAudit(taskId),
        listTaskDeliverables(taskId).catch(() => null),
      ]);
      setTask(taskData);
      setGraph(graphData);
      setArtifacts(artifactsData);
      setPendingItems(pendingData);
      setAuditItems(auditData);
      if (delivData) setDeliverables(delivData);
      setCached(`wb_${taskId}_task`, taskData);
      setCached(`wb_${taskId}_graph`, graphData);
      setCached(`wb_${taskId}_arts`, artifactsData);
      setLoadError(null);
      await refreshSymbols();
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : "Failed to load task data");
    } finally {
      setLoading(false);
    }
  }, [taskId, refreshSymbols]);

  const refreshInterceptOnly = useCallback(async () => {
    try {
      const [pendingData, auditData] = await Promise.all([
        listInterceptPending(taskId),
        listInterceptAudit(taskId),
      ]);
      setPendingItems(pendingData);
      setAuditItems(auditData);
    } catch {
      // ignore transient error
    }
  }, [taskId]);

  useEffect(() => {
    void refreshAllData();
    getTaskChatHistory(taskId)
      .then((items) => {
        setMainTurns(
          items.map((m) => ({
            id: `db-${m.id}`,
            role: m.role,
            content: m.content,
            timestamp: m.created_at,
          })),
        );
      })
      .catch(() => {});
    getClaudeCodeThread(taskId)
      .then((res) => {
        setClaudeBusy(res.busy);
        if (res.live?.busy) {
          setLiveClaudeTrace(res.live);
        }
        setClaudeTurns(
          res.messages.map((m) => ({
            id: `cc-${m.id}`,
            role: m.role === "assistant" ? "assistant" : "user",
            content: m.content,
            timestamp: m.created_at,
            trace: (m.metadata as ChatTurnTrace | undefined) ?? undefined,
          })),
        );
      })
      .catch(() => {});
  }, [taskId, refreshAllData]);

  useEffect(() => {
    if (!claudeBusy) return;
    const timer = window.setInterval(() => {
      if (!isPageVisible()) return;
      getClaudeCodeThread(taskId)
        .then((res) => {
          setClaudeBusy(res.busy);
          if (res.live?.busy) {
            setLiveClaudeTrace((prev) => {
              if (!prev || (res.live!.updated_at || 0) >= (prev.updated_at || 0)) {
                return res.live!;
              }
              return prev;
            });
          } else if (!res.busy) {
            setLiveClaudeTrace(null);
            setClaudeCancelling(false);
          }
          setClaudeTurns(
            res.messages.map((m) => ({
              id: `cc-${m.id}`,
              role: m.role === "assistant" ? "assistant" : "user",
              content: m.content,
              timestamp: m.created_at,
              trace: (m.metadata as ChatTurnTrace | undefined) ?? undefined,
            })),
          );
        })
        .catch(() => {});
    }, 3000);
    return () => window.clearInterval(timer);
  }, [claudeBusy, taskId]);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      void refreshSymbols(symbolKind, symbolQuery);
    }, 150);
    return () => window.clearTimeout(timer);
  }, [symbolKind, symbolQuery, refreshSymbols]);

  // History + Single-Source SSE Stream
  useEffect(() => {
    let cancelled = false;
    let eventSource: EventSource | null = null;
    let reconnectTimer: number | null = null;
    let debounceRefreshTimer: number | null = null;

    let pendingSSE: Activity[] = [];
    let flushTimer: number | null = null;

    activityMapRef.current = new Map<number, Activity>();
    const cachedActs = getCached<Activity[]>(`wb_${taskId}_acts`, 15_000)?.data ?? [];
    if (cachedActs.length > 0) {
      for (const act of cachedActs) {
        activityMapRef.current.set(act.id, act);
        if (act.id > lastCursorRef.current) lastCursorRef.current = act.id;
      }
      setActivities(cachedActs);
      setLastCursor(lastCursorRef.current);
    } else {
      lastCursorRef.current = 0;
      setActivities([]);
      setLastCursor(0);
    }
    initialCursorRef.current = lastCursorRef.current;
    oldestIdRef.current = cachedActs.length > 0 ? cachedActs[0].id : 0;
    setHasMoreEarlier(false);
    setStreamState("connecting");

    const scheduleDataRefresh = () => {
      if (debounceRefreshTimer !== null) return;
      debounceRefreshTimer = window.setTimeout(() => {
        debounceRefreshTimer = null;
        if (!cancelled) {
          void refreshAllData();
        }
      }, 1500);
    };

    const mergeActivities = (incoming: Activity[]) => {
      let changed = false;
      for (const act of incoming) {
        if (!act || typeof act.id !== "number") continue;
        const existing = activityMapRef.current.get(act.id);
        if (!existing || existing !== act) {
          activityMapRef.current.set(act.id, act);
          changed = true;
        }
        if (act.id > lastCursorRef.current) {
          lastCursorRef.current = act.id;
        }
        if (oldestIdRef.current === 0 || act.id < oldestIdRef.current) {
          oldestIdRef.current = act.id;
        }
      }
      if (changed && !cancelled) {
        // Cap in-memory timeline window to the latest 600 events so huge runs never stall the browser.
        if (activityMapRef.current.size > 600) {
          const allSorted = Array.from(activityMapRef.current.values()).sort((a, b) => a.id - b.id);
          const trimmed = allSorted.slice(-500);
          const nextMap = new Map<number, Activity>();
          for (const item of trimmed) {
            nextMap.set(item.id, item);
          }
          activityMapRef.current = nextMap;
          oldestIdRef.current = trimmed.length > 0 ? trimmed[0].id : 0;
        }
        const arr = Array.from(activityMapRef.current.values());
        setLastCursor(lastCursorRef.current);
        setActivities(arr);
        setCached(`wb_${taskId}_acts`, arr.slice(-200));
      }
    };

    const queueSSEActivity = (act: Activity) => {
      pendingSSE.push(act);
      if (flushTimer !== null) return;
      flushTimer = window.setTimeout(() => {
        flushTimer = null;
        if (cancelled || pendingSSE.length === 0) return;
        const batch = pendingSSE;
        pendingSSE = [];
        mergeActivities(batch);
      }, 100);
    };

    const connectStream = (since: number) => {
      if (cancelled) return;
      if (eventSource) {
        eventSource.close();
        eventSource = null;
      }

      const url = `/api/tasks/${taskId}/activity/stream?since=${since}`;
      const es = new EventSource(url);
      eventSource = es;

      es.onopen = () => {
        if (!cancelled) setStreamState("live");
      };

      es.addEventListener("live_delta", (evt) => {
        if (cancelled) return;
        try {
          const ev = JSON.parse((evt as MessageEvent).data) as StreamProgress;
          if (!ev || !ev.kind) return;
          if (ev.kind === "intercept_request") {
            void refreshInterceptOnly();
            return;
          }
          if (ev.worker === "claudecode") {
            setLiveClaudeTrace((prev) => applyStreamProgress(prev, ev));
            if (ev.kind === "done" || ev.kind === "error" || ev.kind === "cancelled") {
              setClaudeBusy(false);
              setClaudeCancelling(false);
              void getClaudeCodeThread(taskId)
                .then((res) => {
                  setClaudeTurns(
                    res.messages.map((m) => ({
                      id: `cc-${m.id}`,
                      role: m.role === "assistant" ? "assistant" : "user",
                      content: m.content,
                      timestamp: m.created_at,
                      trace: (m.metadata as ChatTurnTrace | undefined) ?? undefined,
                    })),
                  );
                })
                .catch(() => {});
              scheduleDataRefresh();
            } else {
              setClaudeBusy(true);
            }
          } else if (ev.worker === "mainagent") {
            setLiveMainTrace((prev) => applyStreamProgress(prev, ev));
          }
        } catch {
          // ignore malformed delta
        }
      });

      es.onmessage = (evt) => {
        if (cancelled) return;
        try {
          const parsed = JSON.parse(evt.data) as Activity;
          if (!parsed || typeof parsed.id !== "number") return;
          queueSSEActivity(parsed);

          if (parsed.id <= initialCursorRef.current) {
            return;
          }
          if (parsed.kind === "intercept_request") {
            void refreshInterceptOnly();
          } else if (
            parsed.kind === "tool_result" ||
            parsed.kind === "result" ||
            parsed.kind === "round" ||
            parsed.kind === "compile_log"
          ) {
            scheduleDataRefresh();
          }
        } catch {
          // Ignore keepalive frames
        }
      };

      es.onerror = () => {
        if (cancelled) return;
        if (es.readyState === EventSource.CLOSED) {
          setStreamState("reconnecting");
          es.close();
          if (reconnectTimer === null) {
            reconnectTimer = window.setTimeout(() => {
              reconnectTimer = null;
              connectStream(lastCursorRef.current);
            }, 2000);
          }
        } else {
          setStreamState("reconnecting");
        }
      };
    };

    const bootstrap = async () => {
      try {
        const hist = await getActivityHistory(taskId, 200, { tail: true });
        if (cancelled) return;
        mergeActivities(hist.items);
        setHasMoreEarlier(Boolean(hist.has_more));
        if (hist.oldest_id && hist.oldest_id > 0) {
          oldestIdRef.current = hist.oldest_id;
        }
        const startCursor = Math.max(hist.cursor || 0, lastCursorRef.current);
        initialCursorRef.current = startCursor;
        lastCursorRef.current = startCursor;
        setLastCursor(startCursor);
        connectStream(startCursor);
      } catch {
        if (!cancelled) {
          setStreamState("reconnecting");
          connectStream(lastCursorRef.current);
        }
      }
    };

    void bootstrap();

    return () => {
      cancelled = true;
      if (eventSource) eventSource.close();
      if (reconnectTimer !== null) window.clearTimeout(reconnectTimer);
      if (debounceRefreshTimer !== null) window.clearTimeout(debounceRefreshTimer);
      if (flushTimer !== null) window.clearTimeout(flushTimer);
    };
  }, [taskId, refreshAllData, refreshInterceptOnly]);

  const handleLoadEarlier = useCallback(async () => {
    if (loadingEarlier || oldestIdRef.current <= 1) return;
    setLoadingEarlier(true);
    try {
      const older = await getActivityHistory(taskId, 200, { before: oldestIdRef.current });
      if (older.items.length > 0) {
        for (const act of older.items) {
          activityMapRef.current.set(act.id, act);
        }
        oldestIdRef.current = older.items[0].id;
        setActivities(Array.from(activityMapRef.current.values()));
      }
      setHasMoreEarlier(Boolean(older.has_more));
    } finally {
      setLoadingEarlier(false);
    }
  }, [loadingEarlier, taskId]);

  useEffect(() => {
    const timer = window.setInterval(() => {
      if (!isPageVisible()) return;
      if (task?.status === "running" || task?.status === "queued" || task?.status === "paused" || streamState !== "live") {
        void refreshInterceptOnly();
        void refreshAllData();
      }
    }, 6000);
    return () => window.clearInterval(timer);
  }, [task?.status, streamState, refreshAllData, refreshInterceptOnly]);

  const handleControl = async (action: "start" | "pause" | "resume") => {
    setControlBusy(action);
    setControlError(null);
    try {
      await controlTask(taskId, action);
      await refreshAllData();
    } catch (err) {
      setControlError(err instanceof Error ? err.message : `Failed to ${action} task`);
    } finally {
      setControlBusy(null);
    }
  };

  const handleDecideIntercept = async (pendingId: number, action: "approve" | "deny") => {
    await decideInterceptPending(pendingId, action, "operator");
    await refreshInterceptOnly();
  };

  const handleCancelClaude = async () => {
    if (claudeCancelling) return;
    setClaudeCancelling(true);
    try {
      await cancelClaudeCodeChat(Number(taskId));
    } catch (err) {
      setControlError(err instanceof Error ? err.message : "Failed to cancel Claude Code");
      setClaudeCancelling(false);
    }
  };

  const handleUploadMoreSamples = async (files: FileList | null) => {
    if (!files || files.length === 0 || uploadingSamples) return;
    setUploadingSamples(true);
    setControlError(null);
    try {
      await uploadTaskSamples(taskId, Array.from(files));
      await refreshAllData();
    } catch (err) {
      setControlError(err instanceof Error ? err.message : "Failed to upload files");
    } finally {
      setUploadingSamples(false);
      if (uploadInputRef.current) uploadInputRef.current.value = "";
    }
  };

  const handleSendChat = async (message: string) => {
    const modeAtSend = chatAgentMode;
    const setter = modeAtSend === "claudecode" ? setClaudeTurns : setMainTurns;
    const setLive = modeAtSend === "claudecode" ? setLiveClaudeTrace : setLiveMainTrace;
    const userTurn: ChatTurn = {
      id: `u-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
      role: "user",
      content: message,
      timestamp: new Date().toISOString(),
    };
    setter((prev) => [...prev, userTurn]);
    setLive({
      task_id: Number(taskId),
      worker: modeAtSend,
      busy: true,
      turn: 1,
      phase: "thinking",
      thinking: "",
      text: "",
      tools: [],
      started_at: Date.now(),
      updated_at: Date.now(),
    });

    if (modeAtSend === "claudecode") {
      try {
        const res = await sendClaudeCodeChatAsync(message, Number(taskId));
        if (res.messages && res.messages.length > 0) {
          setClaudeTurns(
            res.messages.map((m) => ({
              id: `cc-${m.id}`,
              role: m.role === "assistant" ? "assistant" : "user",
              content: m.content,
              timestamp: m.created_at,
              trace: (m.metadata as ChatTurnTrace | undefined) ?? undefined,
            })),
          );
        }
        if (res.accepted || res.busy) {
          setClaudeBusy(true);
        } else {
          if (res.reply && (!res.messages || res.messages.length === 0)) {
            setClaudeTurns((prev) => [
              ...prev,
              {
                id: `cc-a-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
                role: "assistant",
                content: res.reply!,
                timestamp: new Date().toISOString(),
              },
            ]);
          }
          setClaudeBusy(false);
          setLiveClaudeTrace(null);
          await refreshAllData();
        }
      } catch (err) {
        const thread = await getClaudeCodeThread(taskId).catch(() => null);
        if (thread?.busy) {
          setClaudeBusy(true);
          if (thread.live?.busy) setLiveClaudeTrace(thread.live);
        } else {
          setLiveClaudeTrace(null);
          throw err;
        }
      }
      return;
    }

    try {
      const res = await sendTaskChat(taskId, message);
      setMainTurns((prev) => [
        ...prev,
        {
          id: `a-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`,
          role: "assistant",
          content: res.reply,
          timestamp: new Date().toISOString(),
        },
      ]);
      await refreshAllData();
    } finally {
      setLiveMainTrace(null);
    }
  };

  const handleSteerIntent = async (intentId: number, message: string) => {
    await steerTaskIntent(taskId, intentId, message);
    await refreshAllData();
  };

  const cov = computeCoverage(graph?.coverage ?? symbolsCoverage ?? task?.coverage);
  const toggleFocus = (pane: "left" | "center" | "right") => {
    setFocusedPane((cur) => (cur === pane ? null : pane));
  };

  if (loading && !task) {
    return (
      <div className="flex min-h-[calc(100vh-3rem)] items-center justify-center bg-background font-mono text-xs text-muted-foreground">
        <Loader2 className="mr-2 h-4 w-4 animate-spin text-primary" />
        {t("wb.loading")} #{taskId}...
      </div>
    );
  }

  if (loadError && !task) {
    return (
      <div className="flex min-h-[calc(100vh-3rem)] flex-col items-center justify-center gap-4 bg-background px-4">
        <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-4 py-3 font-mono text-xs text-rose-700 dark:text-rose-300">
          {t("wb.loadFailed")} #{taskId}: {loadError}
        </div>
        <div className="flex gap-3">
          <button
            type="button"
            onClick={() => void refreshAllData()}
            className="rounded-md border border-border bg-card px-3 py-1.5 font-mono text-xs text-foreground hover:bg-accent cursor-pointer"
          >
            {t("common.retry")}
          </button>
          <Link
            href="/"
            className="rounded-md border border-border bg-primary px-3 py-1.5 font-mono text-xs text-primary-foreground hover:opacity-90"
          >
            {t("wb.backHome")}
          </Link>
        </div>
      </div>
    );
  }

  const showLeft = focusedPane === null || focusedPane === "left";
  const showCenter = focusedPane === null || focusedPane === "center";
  const showRight = focusedPane === null || focusedPane === "right";

  return (
    <div className="flex min-h-[calc(100vh-3rem)] lg:h-[calc(100vh-3rem)] flex-col bg-background text-foreground overflow-x-hidden lg:overflow-hidden">
      {/* Task Control Bar */}
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-2.5 border-b border-border bg-card/80 px-4 py-2">
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2">
            <span className="font-mono text-xs text-muted-foreground">#{task?.id ?? taskId}</span>
            <h1 className="truncate text-sm font-semibold">{task?.title || `Task #${taskId}`}</h1>
            {task?.status && <StatusBadge status={task.status} />}
          </div>
          {task?.goal && (
            <p className="truncate text-xs text-muted-foreground max-w-2xl" title={task.goal}>
              {task.goal}
            </p>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {/* Quick Permission Mode Switcher */}
          {settings && (
            <div className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2 py-1 text-xs">
              <ShieldCheck className="h-3.5 w-3.5 text-teal-600 shrink-0" />
              <select
                value={settings.permission_mode || "balanced"}
                disabled={permBusy}
                onChange={(e) => void handlePermissionModeChange(e.target.value)}
                title={t("perm.desc")}
                className="bg-transparent font-mono text-[11px] font-medium text-foreground focus:outline-none cursor-pointer"
              >
                <option value="full_auto">{t("perm.fullAuto")}</option>
                <option value="balanced">{t("perm.balanced")}</option>
                <option value="strict">{t("perm.strict")}</option>
              </select>
            </div>
          )}

          {/* Coverage Meter */}
          <div className="hidden sm:flex items-center gap-2 rounded-md border border-border bg-background px-2.5 py-1 font-mono text-xs">
            <span className="text-muted-foreground">{t("wb.coverage")}</span>
            <div className="h-2 w-16 overflow-hidden rounded-full bg-muted border border-border">
              <div
                className="h-full bg-gradient-to-r from-teal-500 to-cyan-500 transition-all duration-300"
                style={{ width: `${cov.percent}%` }}
              />
            </div>
            <span className="text-teal-700 dark:text-teal-300 font-semibold">
              {cov.analyzed}/{cov.total} ({cov.percent}%)
            </span>
          </div>

          {/* Control Buttons */}
          <div className="flex items-center gap-1.5 font-mono text-xs">
            <button
              type="button"
              disabled={controlBusy !== null || task?.status === "running"}
              onClick={() => void handleControl("start")}
              className="inline-flex items-center gap-1 rounded-md border border-emerald-500/40 bg-emerald-50 px-2.5 py-1 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300 hover:opacity-90 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
            >
              {controlBusy === "start" ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Play className="h-3.5 w-3.5" />}
              {t("tasks.ctrl.start")}
            </button>
            <button
              type="button"
              disabled={controlBusy !== null || task?.status !== "running"}
              onClick={() => void handleControl("pause")}
              className="inline-flex items-center gap-1 rounded-md border border-amber-500/40 bg-amber-50 px-2.5 py-1 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300 hover:opacity-90 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
            >
              {controlBusy === "pause" ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Pause className="h-3.5 w-3.5" />}
              {t("tasks.ctrl.pause")}
            </button>
            <button
              type="button"
              disabled={controlBusy !== null || task?.status !== "paused"}
              onClick={() => void handleControl("resume")}
              className="inline-flex items-center gap-1 rounded-md border border-teal-500/40 bg-teal-50 px-2.5 py-1 text-teal-700 dark:bg-teal-500/15 dark:text-teal-300 hover:opacity-90 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
            >
              {controlBusy === "resume" ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <RotateCw className="h-3.5 w-3.5" />
              )}
              {t("tasks.ctrl.resume")}
            </button>

            <input
              ref={uploadInputRef}
              type="file"
              multiple
              onChange={(e) => void handleUploadMoreSamples(e.target.files)}
              className="hidden"
            />
            <button
              type="button"
              disabled={uploadingSamples}
              onClick={() => uploadInputRef.current?.click()}
              className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-2.5 py-1 text-foreground hover:bg-accent disabled:opacity-50 cursor-pointer"
            >
              {uploadingSamples ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Upload className="h-3.5 w-3.5" />}
              {uploadingSamples ? t("wb.uploading") : t("wb.uploadMore")}
            </button>

            <Link
              href={`/tasks/report?id=${task?.id ?? taskId}`}
              className="inline-flex items-center gap-1 rounded-md bg-primary px-2.5 py-1 text-primary-foreground font-semibold hover:opacity-90 transition-opacity"
            >
              <FileText className="h-3.5 w-3.5" />
              {t("wb.openReport")}
            </Link>

            <button
              type="button"
              onClick={resetLayout}
              title={t("wb.resetLayout")}
              className="hidden lg:inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
            >
              <LayoutGrid className="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              onClick={() => void refreshAllData()}
              title={t("wb.refreshAll")}
              className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
            >
              <RefreshCw className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      </div>

      {controlError && (
        <div className="shrink-0 border-b border-rose-500/40 bg-rose-500/10 px-4 py-1.5 font-mono text-xs text-rose-700 dark:text-rose-300">
          {controlError}
        </div>
      )}

      {/* Modular Resizable 3-Pane Workbench Body */}
      <div
        ref={containerRef}
        className="flex flex-1 flex-col lg:flex-row min-h-0 overflow-x-hidden lg:overflow-hidden"
      >
        {showLeft && (
          <div
            style={
              focusedPane === "left"
                ? { flexBasis: "100%" }
                : ({ "--rb-pane-w": `${paneSplits[0]}%` } as React.CSSProperties)
            }
            className={`min-h-[380px] min-w-0 lg:h-full lg:overflow-hidden ${
              focusedPane === "left" ? "w-full flex-1" : "lg:w-[var(--rb-pane-w)] shrink-0"
            }`}
          >
            <LeftPane
              taskId={task?.id ?? taskId}
              graph={graph}
              symbols={symbols}
              symbolsTotal={symbolsTotal}
              symbolsCoverage={symbolsCoverage}
              symbolKind={symbolKind}
              symbolQuery={symbolQuery}
              onSymbolKindChange={setSymbolKind}
              onSymbolQueryChange={setSymbolQuery}
              artifacts={artifacts}
              deliverables={deliverables}
              onRefreshDeliverables={refreshDeliverables}
              isMaximized={focusedPane === "left"}
              onToggleMaximize={() => toggleFocus("left")}
            />
          </div>
        )}

        {focusedPane === null && (
          <div
            onPointerDown={(e) => startPaneDrag("left-center", e)}
            title={t("wb.resizeHint")}
            className="hidden lg:flex w-1.5 shrink-0 cursor-col-resize items-center justify-center border-x border-border/60 bg-muted/50 hover:bg-teal-500/25 active:bg-teal-500/40 transition-colors"
          >
            <div className="h-10 w-0.5 rounded-full bg-teal-600/40" />
          </div>
        )}

        {showCenter && (
          <div
            style={
              focusedPane === "center"
                ? { flexBasis: "100%" }
                : ({ "--rb-pane-w": `${paneSplits[1]}%` } as React.CSSProperties)
            }
            className={`min-h-[480px] min-w-0 lg:h-full lg:overflow-hidden ${
              focusedPane === "center" ? "w-full flex-1" : "lg:w-[var(--rb-pane-w)] shrink-0"
            }`}
          >
            <CenterPane
              activities={activities}
              graph={graph}
              taskStatus={task?.status}
              streamState={streamState}
              lastCursor={lastCursor}
              hasMoreEarlier={hasMoreEarlier}
              loadingEarlier={loadingEarlier}
              onLoadEarlier={() => void handleLoadEarlier()}
              isMaximized={focusedPane === "center"}
              onToggleMaximize={() => toggleFocus("center")}
            />
          </div>
        )}

        {focusedPane === null && (
          <div
            onPointerDown={(e) => startPaneDrag("center-right", e)}
            title={t("wb.resizeHint")}
            className="hidden lg:flex w-1.5 shrink-0 cursor-col-resize items-center justify-center border-x border-border/60 bg-muted/50 hover:bg-teal-500/25 active:bg-teal-500/40 transition-colors"
          >
            <div className="h-10 w-0.5 rounded-full bg-teal-600/40" />
          </div>
        )}

        {showRight && (
          <div
            style={
              focusedPane === "right"
                ? { flexBasis: "100%" }
                : ({ "--rb-pane-w": `${paneSplits[2]}%` } as React.CSSProperties)
            }
            className={`min-h-[420px] min-w-0 lg:h-full lg:overflow-hidden ${
              focusedPane === "right" ? "w-full flex-1" : "lg:w-[var(--rb-pane-w)] lg:flex-1"
            }`}
          >
            <RightPane
              pendingItems={pendingItems}
              auditItems={auditItems}
              runningIntents={graph?.running_intents ?? []}
              openIntents={graph?.open_intents ?? []}
              onDecideIntercept={handleDecideIntercept}
              onSendChat={handleSendChat}
              onCancelChat={handleCancelClaude}
              chatCancelling={claudeCancelling}
              onSteerIntent={handleSteerIntent}
              chatTurns={chatAgentMode === "claudecode" ? claudeTurns : mainTurns}
              chatMode={chatAgentMode}
              onChangeChatMode={setChatAgentMode}
              chatBusy={claudeBusy}
              liveTrace={chatAgentMode === "claudecode" ? liveClaudeTrace : liveMainTrace}
              isMaximized={focusedPane === "right"}
              onToggleMaximize={() => toggleFocus("right")}
            />
          </div>
        )}
      </div>
    </div>
  );
}
