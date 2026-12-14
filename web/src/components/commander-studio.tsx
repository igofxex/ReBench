"use client";

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import Link from "next/link";
import {
  Check,
  CheckCircle2,
  ExternalLink,
  Layers,
  Loader2,
  RefreshCw,
  Send,
  ShieldAlert,
  Sparkles,
  Square,
  Trash2,
  X,
  XCircle,
} from "lucide-react";
import {
  cancelClaudeCodeChat,
  clearClaudeCodeMessages,
  decideInterceptPending,
  getClaudeCodeStatus,
  getClaudeCodeThread,
  getTaskGraph,
  listGlobalInterceptPending,
  listInterceptPending,
  listTasks,
  sendClaudeCodeChatAsync,
  testClaudeCodeConnection,
} from "@/lib/api";
import { getCached, isPageVisible, setCached } from "@/lib/cache";
import { extractNodeText, formatJson, formatTime } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type {
  ChatTurnTrace,
  ClaudeCodeStatus,
  CommanderMessage,
  GraphOverview,
  InterceptPending,
  LiveChatSnapshot,
  StreamProgress,
  Task,
  TestClaudeCodeResult,
} from "@/lib/types";
import { applyStreamProgress, CompletedTraceDisclosure, LiveAgentTraceCard } from "./live-agent-trace";
import { Markdown } from "./markdown";
import { StatusBadge } from "./status-badge";

export function CommanderStudio() {
  const { t } = useI18n();

  const [status, setStatus] = useState<ClaudeCodeStatus | null>(
    () => getCached<ClaudeCodeStatus>("cc_status", 30_000)?.data ?? null,
  );
  const [tasks, setTasks] = useState<Task[]>(
    () => getCached<Task[]>("dash_tasks", 15_000)?.data ?? [],
  );
  const [selectedTaskId, setSelectedTaskId] = useState<number>(0);
  const [boundGraph, setBoundGraph] = useState<GraphOverview | null>(null);

  const [messages, setMessages] = useState<CommanderMessage[]>(
    () => getCached<CommanderMessage[]>("cc_msgs_0", 15_000)?.data ?? [],
  );
  const [loading, setLoading] = useState(() => !getCached<CommanderMessage[]>("cc_msgs_0", 15_000));
  const [sending, setSending] = useState(false);
  const [cancelling, setCancelling] = useState(false);
  const [serverBusy, setServerBusy] = useState(false);
  const [liveTrace, setLiveTrace] = useState<LiveChatSnapshot | null>(null);
  const [pendingApprovals, setPendingApprovals] = useState<InterceptPending[]>([]);
  const [decidingId, setDecidingId] = useState<number | null>(null);
  const [input, setInput] = useState("");
  const [error, setError] = useState<string | null>(null);

  const [testing, setTesting] = useState(false);
  const [testRes, setTestRes] = useState<TestClaudeCodeResult | null>(null);

  const scrollRef = useRef<HTMLDivElement | null>(null);

  const refreshPendingApprovals = useCallback(async (tid: number) => {
    try {
      const items = tid > 0 ? await listInterceptPending(tid) : await listGlobalInterceptPending(0, "pending");
      setPendingApprovals(items.filter((x) => x.status === "pending"));
    } catch {
      // ignore
    }
  }, []);

  const loadHeaderAndTasks = useCallback(async () => {
    const [stRes, tRes] = await Promise.allSettled([getClaudeCodeStatus(), listTasks()]);
    if (stRes.status === "fulfilled") {
      setStatus(stRes.value);
      setCached("cc_status", stRes.value);
    }
    if (tRes.status === "fulfilled") {
      setTasks(tRes.value);
      setCached("dash_tasks", tRes.value);
    }
  }, []);

  const loadScopeData = useCallback(async (tid: number) => {
    const cachedMsgs = getCached<CommanderMessage[]>(`cc_msgs_${tid}`, 15_000);
    if (cachedMsgs) {
      setMessages(cachedMsgs.data);
      setLoading(false);
    } else {
      setLoading(true);
    }
    setError(null);
    try {
      const [thread, graph] = await Promise.all([
        getClaudeCodeThread(tid),
        tid > 0 ? getTaskGraph(tid).catch(() => null) : Promise.resolve(null),
      ]);
      setMessages(thread.messages);
      setCached(`cc_msgs_${tid}`, thread.messages);
      setServerBusy(thread.busy);
      setLiveTrace(thread.live?.busy ? thread.live : null);
      setBoundGraph(graph);
      await refreshPendingApprovals(tid);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load Claude Code session");
    } finally {
      setLoading(false);
    }
  }, [refreshPendingApprovals]);

  useEffect(() => {
    void loadHeaderAndTasks();
  }, [loadHeaderAndTasks]);

  useEffect(() => {
    void loadScopeData(selectedTaskId);
  }, [selectedTaskId, loadScopeData]);

  // Real-time SSE stream for thinking, tool calls, partial text, and intercept approval requests
  useEffect(() => {
    let cancelled = false;
    let es: EventSource | null = null;
    let reconnectTimer: number | null = null;

    const connect = () => {
      if (cancelled) return;
      if (es) es.close();
      const url = `/api/claude-code/stream${selectedTaskId > 0 ? `?task_id=${selectedTaskId}` : ""}`;
      es = new EventSource(url);

      es.addEventListener("snapshot", (evt) => {
        if (cancelled) return;
        try {
          const snap = JSON.parse((evt as MessageEvent).data) as LiveChatSnapshot;
          if (snap?.busy) {
            setLiveTrace(snap);
            setServerBusy(true);
          }
        } catch {
          // ignore
        }
      });

      es.addEventListener("live_delta", (evt) => {
        if (cancelled) return;
        try {
          const ev = JSON.parse((evt as MessageEvent).data) as StreamProgress;
          if (!ev || !ev.kind) return;
          if (ev.kind === "intercept_request") {
            void refreshPendingApprovals(selectedTaskId);
            return;
          }
          if (ev.worker === "claudecode") {
            setLiveTrace((prev) => applyStreamProgress(prev, ev));
            if (ev.kind === "done" || ev.kind === "error" || ev.kind === "cancelled") {
              setServerBusy(false);
              setCancelling(false);
              void getClaudeCodeThread(selectedTaskId)
                .then((t) => {
                  setMessages(t.messages);
                  setCached(`cc_msgs_${selectedTaskId}`, t.messages);
                })
                .catch(() => {});
              void loadHeaderAndTasks();
              if (selectedTaskId > 0) {
                void getTaskGraph(selectedTaskId)
                  .then((freshGraph) => setBoundGraph(freshGraph))
                  .catch(() => {});
              }
            } else {
              setServerBusy(true);
            }
          }
        } catch {
          // ignore
        }
      });

      es.onerror = () => {
        if (cancelled) return;
        if (es && es.readyState === EventSource.CLOSED) {
          es.close();
          if (reconnectTimer === null) {
            reconnectTimer = window.setTimeout(() => {
              reconnectTimer = null;
              connect();
            }, 2500);
          }
        }
      };
    };

    connect();
    return () => {
      cancelled = true;
      if (es) es.close();
      if (reconnectTimer !== null) window.clearTimeout(reconnectTimer);
    };
  }, [selectedTaskId, refreshPendingApprovals]);

  // Fallback poll while busy or awaiting approval
  useEffect(() => {
    if (!serverBusy && !sending && pendingApprovals.length === 0) return;
    const timer = window.setInterval(() => {
      if (!isPageVisible()) return;
      void refreshPendingApprovals(selectedTaskId);
      if (serverBusy || sending) {
        getClaudeCodeThread(selectedTaskId)
          .then((thread) => {
            if (thread.messages.length >= messages.length) {
              setMessages(thread.messages);
              setCached(`cc_msgs_${selectedTaskId}`, thread.messages);
            }
            setServerBusy(thread.busy);
            if (thread.live?.busy) {
              setLiveTrace((prev) => {
                if (!prev || (thread.live!.updated_at || 0) >= (prev.updated_at || 0)) {
                  return thread.live!;
                }
                return prev;
              });
            } else if (!thread.busy) {
              setLiveTrace(null);
              setCancelling(false);
            }
          })
          .catch(() => {});
      }
    }, 3000);
    return () => window.clearInterval(timer);
  }, [serverBusy, sending, pendingApprovals.length, selectedTaskId, messages.length, refreshPendingApprovals]);

  useEffect(() => {
    const el = scrollRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [messages.length, liveTrace?.thinking?.length, liveTrace?.text?.length, liveTrace?.tools?.length, liveTrace?.busy]);

  const handleDecideApproval = async (pendingId: number, action: "approve" | "deny") => {
    setDecidingId(pendingId);
    try {
      await decideInterceptPending(pendingId, action, "operator");
      await refreshPendingApprovals(selectedTaskId);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to decide approval");
    } finally {
      setDecidingId(null);
    }
  };

  const handleCancel = async () => {
    if (cancelling) return;
    setCancelling(true);
    try {
      await cancelClaudeCodeChat(selectedTaskId);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to cancel Claude Code");
      setCancelling(false);
    }
  };

  const handleSend = async (rawText: string) => {
    const trimmed = rawText.trim();
    if (!trimmed || sending || serverBusy) return;
    setSending(true);
    setError(null);

    const optimistic: CommanderMessage = {
      id: Date.now(),
      task_id: selectedTaskId > 0 ? selectedTaskId : null,
      role: "user",
      agent_kind: "claudecode",
      content: trimmed,
      created_at: new Date().toISOString(),
    };
    setMessages((prev) => [...prev, optimistic]);
    setInput("");
    setLiveTrace({
      task_id: selectedTaskId,
      worker: "claudecode",
      busy: true,
      turn: 1,
      phase: "thinking",
      thinking: "",
      text: "",
      tools: [],
      started_at: Date.now(),
      updated_at: Date.now(),
    });

    try {
      const res = await sendClaudeCodeChatAsync(trimmed, selectedTaskId);
      if (res.messages && res.messages.length > 0) {
        setMessages(res.messages);
        setCached(`cc_msgs_${selectedTaskId}`, res.messages);
      }
      if (res.accepted || res.busy) {
        setServerBusy(true);
      } else {
        if (res.reply && (!res.messages || res.messages.length === 0)) {
          setMessages((prev) => [
            ...prev,
            {
              id: Date.now() + 1,
              task_id: selectedTaskId > 0 ? selectedTaskId : null,
              role: "assistant",
              agent_kind: "claudecode",
              content: res.reply!,
              created_at: new Date().toISOString(),
            },
          ]);
        }
        setServerBusy(false);
        setLiveTrace(null);
        await loadHeaderAndTasks();
        if (selectedTaskId > 0) {
          const freshGraph = await getTaskGraph(selectedTaskId).catch(() => null);
          if (freshGraph) setBoundGraph(freshGraph);
        }
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to chat with Claude Code");
      // Check if server is actually running before clearing liveTrace
      const thread = await getClaudeCodeThread(selectedTaskId).catch(() => null);
      if (thread?.busy) {
        setServerBusy(true);
        if (thread.live?.busy) setLiveTrace(thread.live);
      } else {
        setLiveTrace(null);
        setInput(trimmed);
      }
    } finally {
      setSending(false);
    }
  };

  const handleClear = async () => {
    if (!window.confirm(t("cc.clearConfirm"))) return;
    try {
      await clearClaudeCodeMessages(selectedTaskId);
      setMessages([]);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to clear thread");
    }
  };

  const handleTest = async () => {
    setTesting(true);
    setTestRes(null);
    try {
      const res = await testClaudeCodeConnection();
      setTestRes(res);
    } catch (err) {
      setTestRes({
        ok: false,
        base_url: status?.base_url ?? "",
        model: status?.model ?? "",
        latency_ms: 0,
        error: err instanceof Error ? err.message : "Connectivity check failed",
      });
    } finally {
      setTesting(false);
    }
  };

  const facts = useMemo(
    () => (boundGraph?.recent_facts ?? []).filter((f) => f.state !== "origin"),
    [boundGraph],
  );
  const conclusions = boundGraph?.conclusions ?? [];

  // Extract task links mentioned in assistant replies (e.g. /tasks/detail?id=68 or task_id: 68)
  const extractTaskIds = (text: string): number[] => {
    const ids = new Set<number>();
    const reRoute = /\/tasks\/(?:detail|report)\?id=(\d+)/g;
    let m: RegExpExecArray | null;
    while ((m = reRoute.exec(text)) !== null) {
      const n = Number(m[1]);
      if (n > 0) ids.add(n);
    }
    return Array.from(ids);
  };

  return (
    <div className="flex flex-col gap-4 min-h-[calc(100vh-5.5rem)]">
      {/* Header */}
      <div className="rounded-xl border border-border bg-card p-4 shadow-xs">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="space-y-1 min-w-0">
            <div className="flex items-center gap-2">
              <span className="inline-flex h-8 w-8 items-center justify-center rounded-lg bg-teal-50 text-primary dark:bg-teal-500/15">
                <Sparkles className="h-4 w-4" />
              </span>
              <h1 className="text-lg font-semibold tracking-tight">{t("cc.title")}</h1>
            </div>
            <p className="text-xs text-muted-foreground max-w-3xl">{t("cc.subtitle")}</p>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={handleTest}
              disabled={testing}
              className="inline-flex items-center gap-1.5 rounded-md border border-teal-500/40 bg-teal-50/60 px-3 py-1.5 text-xs font-medium text-teal-800 hover:bg-teal-100 dark:bg-teal-500/15 dark:text-teal-200 cursor-pointer disabled:opacity-50"
            >
              {testing ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Sparkles className="h-3.5 w-3.5" />}
              {t("cc.testConn")}
            </button>
            <button
              type="button"
              onClick={() => void loadScopeData(selectedTaskId)}
              className="inline-flex items-center gap-1.5 rounded-md border border-border bg-background px-3 py-1.5 text-xs font-medium hover:bg-accent cursor-pointer"
            >
              <RefreshCw className="h-3.5 w-3.5" />
              {t("common.refresh")}
            </button>
            <button
              type="button"
              onClick={handleClear}
              disabled={messages.length === 0}
              className="inline-flex items-center gap-1.5 rounded-md border border-rose-500/35 bg-rose-50/70 px-3 py-1.5 text-xs font-medium text-rose-700 hover:bg-rose-100 dark:bg-rose-500/15 dark:text-rose-300 disabled:opacity-40 cursor-pointer"
            >
              <Trash2 className="h-3.5 w-3.5" />
              {t("cc.clearChat")}
            </button>
          </div>
        </div>

        {/* Status Pills */}
        <div className="mt-3 flex flex-wrap items-center gap-2 border-t border-border/70 pt-3 font-mono text-[11px]">
          <span className="rounded-md border border-border bg-muted/40 px-2 py-0.5 text-muted-foreground">
            Endpoint: <span className="text-foreground">{status?.base_url || "(unconfigured)"}</span>
          </span>
          <span className="rounded-md border border-border bg-muted/40 px-2 py-0.5 text-muted-foreground">
            Model: <span className="text-foreground font-semibold">{status?.model || "-"}</span>
          </span>
          <span
            className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 ${
              status?.has_api_key
                ? "border-emerald-500/35 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300"
                : "border-rose-500/35 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300"
            }`}
          >
            {status?.has_api_key ? <CheckCircle2 className="h-3 w-3" /> : <XCircle className="h-3 w-3" />}
            API Key: {status?.has_api_key ? `${status.active_profile || "configured"} (${status.api_key_hint || "active"})` : "missing"}
          </span>
          {testRes && (
            <span
              className={`rounded-md border px-2 py-0.5 ${
                testRes.ok
                  ? "border-emerald-500/40 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300"
                  : "border-rose-500/40 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300"
              }`}
            >
              {testRes.ok ? `LIVE OK (${testRes.latency_ms}ms): ${testRes.reply}` : testRes.error}
            </span>
          )}
        </div>
      </div>

      {/* Main Split Workspace */}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-12 flex-1 min-h-[540px]">
        {/* Left Context & Scope Selector */}
        <aside className="lg:col-span-4 flex flex-col gap-3 rounded-xl border border-border bg-card p-3.5 shadow-xs overflow-hidden">
          <div className="space-y-2">
            <label className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
              <Layers className="h-3.5 w-3.5 text-primary" />
              {t("cc.scopeTask")}
            </label>
            <select
              value={String(selectedTaskId)}
              onChange={(e) => setSelectedTaskId(Number(e.target.value) || 0)}
              className="w-full rounded-md border border-input bg-background px-2.5 py-2 text-xs font-medium text-foreground focus:border-ring focus:outline-none"
            >
              <option value="0">{t("cc.scopeGlobal")}</option>
              {tasks.map((tk) => (
                <option key={tk.id} value={String(tk.id)}>
                  #{tk.id} · {tk.title} ({tk.status})
                </option>
              ))}
            </select>
          </div>

          {selectedTaskId > 0 && boundGraph?.task && (
            <div className="rounded-lg border border-border bg-muted/25 p-2.5 space-y-1.5 text-xs">
              <div className="flex items-center justify-between gap-2">
                <span className="font-semibold truncate">#{boundGraph.task.id} {boundGraph.task.title}</span>
                <StatusBadge status={boundGraph.task.status} />
              </div>
              <p className="text-[11px] text-muted-foreground line-clamp-3">{boundGraph.task.goal}</p>
              <div className="flex items-center gap-2 pt-1">
                <Link
                  href={`/tasks/detail?id=${boundGraph.task.id}`}
                  className="inline-flex items-center gap-1 rounded border border-border bg-card px-2 py-0.5 text-[11px] hover:bg-accent"
                >
                  <ExternalLink className="h-3 w-3" />
                  工作台
                </Link>
                <Link
                  href={`/tasks/report?id=${boundGraph.task.id}`}
                  className="inline-flex items-center gap-1 rounded border border-teal-500/35 bg-teal-50/70 px-2 py-0.5 text-[11px] text-teal-800 hover:bg-teal-100 dark:bg-teal-500/15 dark:text-teal-200"
                >
                  {t("tasks.reportLink")}
                </Link>
              </div>
            </div>
          )}

          {/* Facts & Conclusions Preview */}
          <div className="flex-1 overflow-y-auto space-y-2 border-t border-border pt-2.5">
            <div className="text-[11px] font-semibold text-muted-foreground">{t("cc.contextPanel")}</div>
            {selectedTaskId === 0 ? (
              <div className="space-y-1.5">
                {tasks.slice(0, 8).map((tk) => (
                  <button
                    key={tk.id}
                    type="button"
                    onClick={() => setSelectedTaskId(tk.id)}
                    className="flex w-full items-center justify-between gap-2 rounded-lg border border-border bg-background px-2.5 py-2 text-left hover:bg-accent/60 transition-colors cursor-pointer"
                  >
                    <div className="min-w-0">
                      <div className="truncate text-xs font-medium">#{tk.id} {tk.title}</div>
                      <div className="truncate text-[10px] text-muted-foreground">{tk.goal}</div>
                    </div>
                    <StatusBadge status={tk.status} />
                  </button>
                ))}
              </div>
            ) : (
              <div className="space-y-2">
                {conclusions.map((c) => {
                  const info = extractNodeText(c.payload);
                  return (
                    <div key={c.id} className="rounded-md border border-emerald-500/35 bg-emerald-50/60 p-2 text-[11px] dark:bg-emerald-500/10">
                      <div className="font-mono text-[10px] font-semibold text-emerald-700 dark:text-emerald-300">
                        Conclusion #{c.id}
                      </div>
                      <div className="mt-0.5 text-foreground line-clamp-3">{info.body || info.title}</div>
                    </div>
                  );
                })}
                {facts.map((f) => {
                  const info = extractNodeText(f.payload);
                  return (
                    <div key={f.id} className="rounded-md border border-border bg-background p-2 text-[11px]">
                      <div className="font-mono text-[10px] text-primary font-semibold">Fact #{f.id}</div>
                      <div className="mt-0.5 text-foreground line-clamp-3">{info.body || info.title}</div>
                    </div>
                  );
                })}
                {facts.length === 0 && conclusions.length === 0 && (
                  <p className="text-[11px] text-muted-foreground">{t("common.noData")}</p>
                )}
              </div>
            )}
          </div>
        </aside>

        {/* Right Interactive Chat */}
        <section className="lg:col-span-8 flex flex-col rounded-xl border border-border bg-card shadow-xs overflow-hidden min-h-[540px]">
          <div className="flex flex-wrap gap-1.5 border-b border-border bg-secondary/35 px-3.5 py-2.5">
            {[
              t("cc.quickFacts"),
              t("cc.quickDebug"),
              t("cc.quickDispatch"),
              t("cc.quickAudit"),
            ].map((q) => (
              <button
                key={q}
                type="button"
                disabled={sending}
                onClick={() => void handleSend(q)}
                className="rounded-full border border-teal-500/35 bg-background px-2.5 py-1 text-[11px] font-medium text-teal-800 dark:text-teal-300 hover:bg-accent transition-colors disabled:opacity-50 cursor-pointer"
              >
                {q}
              </button>
            ))}
          </div>

          <div ref={scrollRef} className="flex-1 overflow-y-auto p-4 space-y-3 bg-background/50">
            {loading && messages.length === 0 ? (
              <div className="flex h-full items-center justify-center py-12 font-mono text-xs text-muted-foreground">
                <Loader2 className="mr-2 h-4 w-4 animate-spin text-primary" />
                {t("common.loading")}
              </div>
            ) : messages.length === 0 && !liveTrace?.busy ? (
              <div className="flex h-full flex-col items-center justify-center py-14 text-center space-y-2">
                <Sparkles className="h-7 w-7 text-primary/60" />
                <p className="text-xs text-muted-foreground max-w-md">{t("cc.placeholder")}</p>
              </div>
            ) : (
              <>
                {messages.map((m) => {
                  const taskLinks = m.role === "assistant" ? extractTaskIds(m.content) : [];
                  const trace = m.metadata as ChatTurnTrace | undefined;
                  return (
                    <div
                      key={m.id}
                      className={`rb-enter rounded-xl border p-3.5 text-xs leading-relaxed ${
                        m.role === "user"
                          ? "ml-10 border-teal-500/35 bg-teal-50/75 text-foreground dark:bg-teal-500/15"
                          : "mr-6 border-border bg-card text-foreground shadow-2xs"
                      }`}
                    >
                      <div className="mb-1.5 flex items-center justify-between font-mono text-[10px] text-muted-foreground">
                        <span
                          className={
                            m.role === "user"
                              ? "font-semibold text-teal-700 dark:text-teal-300"
                              : "font-semibold text-emerald-700 dark:text-emerald-300"
                          }
                        >
                          {m.role === "user" ? t("wb.right.operator") : t("cc.agentTag")}
                        </span>
                        <span>{formatTime(m.created_at)}</span>
                      </div>
                      {m.role === "assistant" ? (
                        <>
                          {trace && <CompletedTraceDisclosure trace={trace} />}
                          <Markdown text={m.content} compact />
                          {taskLinks.length > 0 && (
                            <div className="mt-2.5 flex flex-wrap gap-2 border-t border-border/70 pt-2">
                              {taskLinks.map((tid) => (
                                <Link
                                  key={tid}
                                  href={`/tasks/detail?id=${tid}`}
                                  className="inline-flex items-center gap-1 rounded-md border border-teal-500/40 bg-teal-50 px-2.5 py-1 font-mono text-[11px] font-medium text-teal-800 hover:bg-teal-100 dark:bg-teal-500/15 dark:text-teal-200"
                                >
                                  <ExternalLink className="h-3 w-3" />
                                  打开派发任务 #{tid}
                                </Link>
                              ))}
                            </div>
                          )}
                        </>
                      ) : (
                        <div className="whitespace-pre-wrap [overflow-wrap:anywhere]">{m.content}</div>
                      )}
                    </div>
                  );
                })}
                {liveTrace?.busy && (
                  <LiveAgentTraceCard
                    live={liveTrace}
                    onCancel={() => void handleCancel()}
                    cancelling={cancelling}
                  />
                )}
              </>
            )}

            {/* Pending High-Risk Intercept Approvals */}
            {pendingApprovals.length > 0 && (
              <div className="space-y-2 pt-2">
                {pendingApprovals.map((item) => {
                  const busy = decidingId === item.id;
                  return (
                    <div
                      key={item.id}
                      className="rounded-lg border border-amber-500/50 bg-amber-500/10 p-3 space-y-2"
                    >
                      <div className="flex items-center justify-between gap-2 font-mono text-xs">
                        <span className="inline-flex items-center gap-1.5 font-semibold text-amber-800 dark:text-amber-300">
                          <ShieldAlert className="h-4 w-4 animate-pulse" />
                          安全审批请求 #{item.id} · {item.tool_name} ({item.rule_name})
                        </span>
                        <span className="text-[10px] text-muted-foreground">{formatTime(item.created_at)}</span>
                      </div>
                      {item.reason && <p className="text-xs text-foreground">{item.reason}</p>}
                      <pre className="max-h-24 overflow-auto rounded border border-border bg-background p-2 font-mono text-[11px] whitespace-pre-wrap break-all">
                        {formatJson(item.tool_input)}
                      </pre>
                      <div className="flex items-center gap-2">
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => void handleDecideApproval(item.id, "approve")}
                          className="inline-flex flex-1 items-center justify-center gap-1 rounded bg-emerald-600 px-3 py-1.5 font-mono text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50 cursor-pointer"
                        >
                          <Check className="h-3.5 w-3.5" />
                          {t("wb.right.approve")}
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => void handleDecideApproval(item.id, "deny")}
                          className="inline-flex flex-1 items-center justify-center gap-1 rounded border border-rose-500/50 bg-rose-500/15 px-3 py-1.5 font-mono text-xs font-semibold text-rose-700 dark:text-rose-300 hover:bg-rose-500/25 disabled:opacity-50 cursor-pointer"
                        >
                          <X className="h-3.5 w-3.5" />
                          {t("wb.right.deny")}
                        </button>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>

          <form
            onSubmit={(e) => {
              e.preventDefault();
              void handleSend(input);
            }}
            className="shrink-0 border-t border-border bg-card p-3.5 space-y-2"
          >
            {error && (
              <div className="rounded border border-rose-500/40 bg-rose-50 px-3 py-1.5 font-mono text-[11px] text-rose-700 dark:bg-rose-500/15 dark:text-rose-300">
                {error}
              </div>
            )}
            {(sending || serverBusy) && (
              <div className="flex items-center gap-1.5 font-mono text-[11px] text-teal-700 dark:text-teal-300">
                <Loader2 className="h-3 w-3 animate-spin" />
                <span>Claude Code 正在后台协同推理与调用工具，回复完成后将自动刷新...</span>
              </div>
            )}
            <div className="flex gap-2">
              <textarea
                rows={2}
                value={input}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
                    e.preventDefault();
                    void handleSend(input);
                  }
                }}
                placeholder={`${t("cc.placeholder")} (Shift+Enter 换行)`}
                className="min-w-0 flex-1 resize-y max-h-40 rounded-lg border border-input bg-background px-3 py-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
              />
              {(sending || serverBusy) && (
                <button
                  type="button"
                  disabled={cancelling}
                  onClick={() => void handleCancel()}
                  className="inline-flex items-center gap-1.5 self-end rounded-lg border border-rose-500/45 bg-rose-500/15 px-3.5 py-2.5 font-mono text-xs font-semibold text-rose-700 hover:bg-rose-500/25 dark:text-rose-300 disabled:opacity-50 cursor-pointer"
                >
                  <Square className="h-3.5 w-3.5 fill-current" />
                  {cancelling ? t("cc.stopping") : t("cc.stop")}
                </button>
              )}
              <button
                type="submit"
                disabled={sending || serverBusy || !input.trim()}
                className="inline-flex items-center gap-1.5 self-end rounded-lg bg-primary px-4 py-2.5 font-mono text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
              >
                {sending || serverBusy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Send className="h-3.5 w-3.5" />}
                {t("cc.send")}
              </button>
            </div>
          </form>
        </section>
      </div>
    </div>
  );
}
