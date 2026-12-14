"use client";

import React, { useEffect, useMemo, useRef, useState } from "react";
import {
  Check,
  Compass,
  History,
  Loader2,
  Maximize2,
  MessageSquare,
  Minimize2,
  Send,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Square,
  X,
} from "lucide-react";
import { extractNodeText, formatJson, formatTime } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type { AnalysisNode, ChatTurn, InterceptAudit, InterceptPending, LiveChatSnapshot } from "@/lib/types";
import { CompletedTraceDisclosure, LiveAgentTraceCard } from "./live-agent-trace";
import { Markdown } from "./markdown";
import { StatusBadge } from "./status-badge";

interface RightPaneProps {
  pendingItems: InterceptPending[];
  auditItems: InterceptAudit[];
  runningIntents: AnalysisNode[];
  openIntents: AnalysisNode[];
  onDecideIntercept: (pendingId: number, action: "approve" | "deny") => Promise<void>;
  onSendChat: (message: string) => Promise<void>;
  onCancelChat?: () => Promise<void> | void;
  chatCancelling?: boolean;
  onSteerIntent: (intentId: number, message: string) => Promise<void>;
  chatTurns: ChatTurn[];
  chatMode?: "claudecode" | "mainagent";
  onChangeChatMode?: (mode: "claudecode" | "mainagent") => void;
  chatBusy?: boolean;
  liveTrace?: LiveChatSnapshot | null;
  isMaximized?: boolean;
  onToggleMaximize?: () => void;
}

export function RightPane({
  pendingItems,
  auditItems,
  runningIntents,
  openIntents,
  onDecideIntercept,
  onSendChat,
  onCancelChat,
  chatCancelling = false,
  onSteerIntent,
  chatTurns,
  chatMode = "claudecode",
  onChangeChatMode,
  chatBusy = false,
  liveTrace = null,
  isMaximized,
  onToggleMaximize,
}: RightPaneProps) {
  const { t } = useI18n();
  const chatScrollRef = useRef<HTMLDivElement | null>(null);
  const [interceptTab, setInterceptTab] = useState<"pending" | "audit">("pending");
  const [decidingId, setDecidingId] = useState<number | null>(null);
  const [interceptErr, setInterceptErr] = useState<string | null>(null);

  const [chatInput, setChatInput] = useState("");
  const [chatSending, setChatSending] = useState(false);
  const [chatErr, setChatErr] = useState<string | null>(null);

  const selectableIntents = useMemo(() => {
    return [...runningIntents, ...openIntents];
  }, [runningIntents, openIntents]);

  const [selectedIntentId, setSelectedIntentId] = useState<string>("");
  const [steerMsg, setSteerMsg] = useState("");
  const [steerSending, setSteerSending] = useState(false);
  const [steerStatus, setSteerStatus] = useState<{ ok: boolean; text: string } | null>(null);

  const effectiveIntentId =
    selectedIntentId || (selectableIntents.length > 0 ? String(selectableIntents[0].id) : "");

  const activePending = useMemo(
    () => pendingItems.filter((p) => p.status === "pending"),
    [pendingItems],
  );

  useEffect(() => {
    const el = chatScrollRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [chatTurns.length, liveTrace?.thinking?.length, liveTrace?.text?.length, liveTrace?.tools?.length, liveTrace?.busy]);

  const handleDecide = async (pendingId: number, action: "approve" | "deny") => {
    setDecidingId(pendingId);
    setInterceptErr(null);
    try {
      await onDecideIntercept(pendingId, action);
    } catch (err) {
      setInterceptErr(err instanceof Error ? err.message : `Failed to ${action} request`);
    } finally {
      setDecidingId(null);
    }
  };

  const submitChatMessage = async () => {
    const msg = chatInput.trim();
    if (!msg || chatSending) return;
    setChatSending(true);
    setChatErr(null);
    setChatInput("");
    try {
      await onSendChat(msg);
    } catch (err) {
      setChatErr(err instanceof Error ? err.message : "Failed to send message");
      setChatInput(msg);
    } finally {
      setChatSending(false);
    }
  };

  const handleChatSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    await submitChatMessage();
  };

  const handleSteerSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const idNum = Number.parseInt(effectiveIntentId, 10);
    const msg = steerMsg.trim();
    if (!idNum || Number.isNaN(idNum) || !msg || steerSending) {
      setSteerStatus({ ok: false, text: t("wb.right.steerInvalid") });
      return;
    }
    setSteerSending(true);
    setSteerStatus(null);
    try {
      await onSteerIntent(idNum, msg);
      setSteerMsg("");
      setSteerStatus({ ok: true, text: `${t("wb.right.steerSent")} #${idNum}` });
    } catch (err) {
      setSteerStatus({ ok: false, text: err instanceof Error ? err.message : "Steer failed" });
    } finally {
      setSteerSending(false);
    }
  };

  return (
    <div className="flex h-full min-w-0 flex-col overflow-hidden bg-background">
      {/* Top Half: Intercept Gate Queue & Audit */}
      <section className="flex min-w-0 flex-col border-b border-border max-h-[46%] min-h-[200px]">
        <div className="flex shrink-0 items-center justify-between gap-2 border-b border-border bg-muted/40 px-3 py-2">
          <div className="flex items-center gap-2 min-w-0">
            {activePending.length > 0 ? (
              <ShieldAlert className="h-4 w-4 text-amber-500 animate-pulse shrink-0" />
            ) : (
              <ShieldCheck className="h-4 w-4 text-emerald-500 shrink-0" />
            )}
            <span className="font-mono text-xs font-semibold uppercase tracking-wider truncate">
              {t("wb.right.interceptGate")}
            </span>
            {activePending.length > 0 && (
              <span className="rounded-full bg-amber-500/20 border border-amber-500/40 px-1.5 py-0.5 font-mono text-[10px] font-bold text-amber-700 dark:text-amber-300 shrink-0">
                {activePending.length} {t("wb.right.pendingCount")}
              </span>
            )}
          </div>

          <div className="flex items-center gap-1 font-mono text-[11px] shrink-0">
            <button
              type="button"
              onClick={() => setInterceptTab("pending")}
              className={`rounded px-2 py-0.5 cursor-pointer transition-colors ${
                interceptTab === "pending"
                  ? "bg-primary text-primary-foreground font-semibold"
                  : "text-muted-foreground hover:text-foreground"
              }`}
            >
              {t("wb.right.tabPending")} ({activePending.length})
            </button>
            <button
              type="button"
              onClick={() => setInterceptTab("audit")}
              className={`inline-flex items-center gap-1 rounded px-2 py-0.5 cursor-pointer transition-colors ${
                interceptTab === "audit"
                  ? "bg-primary text-primary-foreground font-semibold"
                  : "text-muted-foreground hover:text-foreground"
              }`}
            >
              <History className="h-3 w-3" />
              {t("wb.right.tabAudit")} ({auditItems.length})
            </button>
            {onToggleMaximize && (
              <button
                type="button"
                onClick={onToggleMaximize}
                title={isMaximized ? t("wb.focusRestore") : t("wb.focusMaximize")}
                className="ml-1 inline-flex h-6 w-6 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground transition-colors cursor-pointer"
              >
                {isMaximized ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
              </button>
            )}
          </div>
        </div>

        <div className="flex-1 overflow-y-auto p-3 space-y-2.5">
          {interceptErr && (
            <div className="rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1.5 font-mono text-xs text-rose-700 dark:text-rose-300">
              {interceptErr}
            </div>
          )}

          {interceptTab === "pending" ? (
            activePending.length === 0 ? (
              <div className="flex flex-col items-center justify-center py-8 text-center font-mono text-xs text-muted-foreground">
                <ShieldCheck className="mb-1.5 h-6 w-6 text-muted-foreground/50" />
                {t("wb.right.noPending")}
              </div>
            ) : (
              activePending.map((item) => {
                const busy = decidingId === item.id;
                return (
                  <div
                    key={item.id}
                    className="rounded-md border border-amber-500/40 bg-amber-500/10 p-3 space-y-2"
                  >
                    <div className="flex items-center justify-between gap-2 font-mono text-xs">
                      <div className="flex items-center gap-1.5 min-w-0">
                        <span className="font-semibold text-amber-800 dark:text-amber-300 truncate">
                          {item.rule_name || "ask_rule"}
                        </span>
                        {item.worker && (
                          <span className="rounded border border-border bg-background px-1.5 py-0.5 text-[10px] text-sky-700 dark:text-sky-300">
                            {item.worker}
                          </span>
                        )}
                      </div>
                      <span className="text-[10px] text-muted-foreground shrink-0">{formatTime(item.created_at)}</span>
                    </div>

                    <div className="font-mono text-xs text-foreground">
                      tool: <span className="text-sky-600 dark:text-sky-400 font-semibold">{item.tool_name}</span>
                      {item.intent_id ? <span className="ml-2 text-muted-foreground">intent#{item.intent_id}</span> : null}
                    </div>

                    {item.reason && <p className="text-xs text-foreground">{item.reason}</p>}

                    <pre className="max-h-28 overflow-auto rounded border border-border bg-background p-2 font-mono text-[11px] text-foreground whitespace-pre-wrap break-all">
                      {formatJson(item.tool_input)}
                    </pre>

                    <div className="flex items-center gap-2 pt-1">
                      <button
                        type="button"
                        disabled={busy}
                        onClick={() => void handleDecide(item.id, "approve")}
                        className="flex flex-1 items-center justify-center gap-1.5 rounded bg-emerald-600 px-2.5 py-1.5 font-mono text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50 cursor-pointer"
                      >
                        {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Check className="h-3.5 w-3.5" />}
                        {t("wb.right.approve")}
                      </button>
                      <button
                        type="button"
                        disabled={busy}
                        onClick={() => void handleDecide(item.id, "deny")}
                        className="flex flex-1 items-center justify-center gap-1.5 rounded border border-rose-500/50 bg-rose-500/15 px-2.5 py-1.5 font-mono text-xs font-semibold text-rose-700 dark:text-rose-300 hover:bg-rose-500/25 disabled:opacity-50 cursor-pointer"
                      >
                        {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <X className="h-3.5 w-3.5" />}
                        {t("wb.right.deny")}
                      </button>
                    </div>
                  </div>
                );
              })
            )
          ) : auditItems.length === 0 ? (
            <div className="py-8 text-center font-mono text-xs text-muted-foreground">{t("wb.right.noAudit")}</div>
          ) : (
            auditItems.map((aud) => (
              <div key={aud.id} className="rounded border border-border bg-card p-2 space-y-1 font-mono text-[11px]">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5">
                    <StatusBadge status={aud.action} />
                    <span className="text-foreground font-medium">{aud.tool_name}</span>
                  </div>
                  <span className="text-muted-foreground">{formatTime(aud.created_at)}</span>
                </div>
                {aud.rule_name && <div className="text-muted-foreground">rule: {aud.rule_name}</div>}
                {aud.reason && <div className="text-muted-foreground">{aud.reason}</div>}
                {aud.command && (
                  <div className="truncate rounded bg-muted px-1.5 py-1 text-foreground" title={aud.command}>
                    {aud.command}
                  </div>
                )}
              </div>
            ))
          )}
        </div>
      </section>

      {/* Bottom Half: Steer Intent + MainAgent Chat */}
      <section className="flex flex-1 flex-col overflow-hidden">
        {/* Steer Running Intent */}
        <div className="shrink-0 border-b border-border bg-muted/20 p-3 space-y-2">
          <div className="flex items-center gap-1.5 font-mono text-xs font-semibold uppercase tracking-wider text-muted-foreground">
            <Compass className="h-3.5 w-3.5 text-sky-500" />
            {t("wb.right.steerTitle")}
          </div>

          <form onSubmit={handleSteerSubmit} className="space-y-2">
            <div className="flex gap-2">
              {selectableIntents.length > 0 ? (
                <select
                  value={effectiveIntentId}
                  onChange={(e) => setSelectedIntentId(e.target.value)}
                  className="w-32 shrink-0 rounded border border-input bg-background px-2 py-1.5 font-mono text-xs text-foreground focus:border-ring focus:outline-none"
                >
                  {selectableIntents.map((intent) => {
                    const info = extractNodeText(intent.payload);
                    return (
                      <option key={intent.id} value={String(intent.id)}>
                        #{intent.id} ({intent.state}) {info.title.slice(0, 16)}
                      </option>
                    );
                  })}
                </select>
              ) : (
                <input
                  type="number"
                  min={1}
                  value={selectedIntentId}
                  onChange={(e) => setSelectedIntentId(e.target.value)}
                  placeholder="ID"
                  className="w-20 shrink-0 rounded border border-input bg-background px-2 py-1.5 font-mono text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
                />
              )}

              <input
                type="text"
                value={steerMsg}
                onChange={(e) => setSteerMsg(e.target.value)}
                placeholder={t("wb.right.steerPlaceholder")}
                className="min-w-0 flex-1 rounded border border-input bg-background px-2.5 py-1.5 text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
              />

              <button
                type="submit"
                disabled={steerSending}
                className="shrink-0 rounded border border-sky-500/40 bg-sky-500/15 px-2.5 py-1.5 font-mono text-xs text-sky-700 dark:text-sky-300 hover:bg-sky-500/25 disabled:opacity-50 cursor-pointer"
              >
                {steerSending ? "..." : t("wb.right.steerBtn")}
              </button>
            </div>
            {steerStatus && (
              <div
                className={`font-mono text-[11px] ${
                  steerStatus.ok ? "text-emerald-600 dark:text-emerald-400" : "text-rose-600 dark:text-rose-400"
                }`}
              >
                {steerStatus.text}
              </div>
            )}
          </form>
        </div>

        {/* Commander / MainAgent Chat */}
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border bg-muted/40 px-3 py-2">
          <div className="flex items-center gap-1.5 font-mono text-xs font-semibold uppercase tracking-wider min-w-0">
            {chatMode === "claudecode" ? (
              <Sparkles className="h-3.5 w-3.5 text-primary shrink-0" />
            ) : (
              <MessageSquare className="h-3.5 w-3.5 text-sky-500 shrink-0" />
            )}
            <span className="truncate">
              {chatMode === "claudecode" ? t("cc.modeClaude") : t("wb.right.chatTitle")}
            </span>
          </div>
          {onChangeChatMode ? (
            <div className="inline-flex rounded-md border border-border bg-background p-0.5 text-[10px] font-mono">
              <button
                type="button"
                onClick={() => onChangeChatMode("claudecode")}
                className={`rounded px-1.5 py-0.5 cursor-pointer transition-colors ${
                  chatMode === "claudecode"
                    ? "bg-primary text-primary-foreground font-semibold"
                    : "text-muted-foreground hover:text-foreground"
                }`}
              >
                Claude Code
              </button>
              <button
                type="button"
                onClick={() => onChangeChatMode("mainagent")}
                className={`rounded px-1.5 py-0.5 cursor-pointer transition-colors ${
                  chatMode === "mainagent"
                    ? "bg-primary text-primary-foreground font-semibold"
                    : "text-muted-foreground hover:text-foreground"
                }`}
              >
                MainAgent
              </button>
            </div>
          ) : (
            <span className="font-mono text-[10px] text-muted-foreground">POST /chat</span>
          )}
        </div>

        <div ref={chatScrollRef} className="flex-1 overflow-y-auto p-3 space-y-2.5">
          {chatTurns.length === 0 && !liveTrace?.busy ? (
            <div className="py-8 text-center font-mono text-xs text-muted-foreground">
              {chatMode === "claudecode" ? t("cc.placeholder") : t("wb.right.chatEmpty")}
            </div>
          ) : (
            <>
              {chatTurns.map((turn) => (
                <div
                  key={turn.id}
                  className={`rounded-md border p-2.5 text-xs leading-relaxed ${
                    turn.role === "user"
                      ? "ml-6 border-teal-500/35 bg-teal-50/70 text-foreground dark:bg-teal-500/15"
                      : "mr-4 border-border bg-card text-foreground"
                  }`}
                >
                  <div className="mb-1 flex items-center justify-between font-mono text-[10px] text-muted-foreground">
                    <span
                      className={
                        turn.role === "user"
                          ? "text-teal-700 dark:text-teal-400 font-semibold"
                          : "text-emerald-700 dark:text-emerald-400 font-semibold"
                      }
                    >
                      {turn.role === "user"
                        ? t("wb.right.operator")
                        : chatMode === "claudecode"
                          ? t("cc.agentTag")
                          : t("wb.right.mainagent")}
                    </span>
                    <span>{formatTime(turn.timestamp)}</span>
                  </div>
                  {turn.role === "assistant" && turn.trace && <CompletedTraceDisclosure trace={turn.trace} />}
                  {turn.role === "assistant" ? (
                    <Markdown text={turn.content} compact />
                  ) : (
                    <div className="whitespace-pre-wrap [overflow-wrap:anywhere]">{turn.content}</div>
                  )}
                </div>
              ))}
              {liveTrace?.busy && (
                <LiveAgentTraceCard
                  live={liveTrace}
                  onCancel={chatMode === "claudecode" && onCancelChat ? () => void onCancelChat() : undefined}
                  cancelling={chatCancelling}
                />
              )}
            </>
          )}
        </div>

        <form onSubmit={handleChatSubmit} className="shrink-0 border-t border-border bg-muted/30 p-3 space-y-2">
          {chatErr && (
            <div className="rounded border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 font-mono text-[11px] text-rose-700 dark:text-rose-300">
              {chatErr}
            </div>
          )}
          {(chatSending || (chatMode === "claudecode" && chatBusy)) && (
            <div className="flex items-center gap-1.5 font-mono text-[11px] text-teal-700 dark:text-teal-300">
              <Loader2 className="h-3 w-3 animate-spin" />
              <span>正在协同思考与调用工具，请稍候...</span>
            </div>
          )}
          <div className="flex gap-2 items-end">
            <textarea
              rows={2}
              value={chatInput}
              onChange={(e) => setChatInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
                  e.preventDefault();
                  void submitChatMessage();
                }
              }}
              placeholder={`${t("wb.right.chatPlaceholder")} (Shift+Enter 换行)`}
              className="min-w-0 flex-1 resize-y max-h-36 rounded-md border border-input bg-background px-3 py-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
            />
            {chatMode === "claudecode" && (chatBusy || liveTrace?.busy) && onCancelChat && (
              <button
                type="button"
                disabled={chatCancelling}
                onClick={() => void onCancelChat()}
                className="inline-flex shrink-0 items-center gap-1 rounded-md border border-rose-500/45 bg-rose-500/15 px-2.5 py-2 font-mono text-xs font-semibold text-rose-700 hover:bg-rose-500/25 dark:text-rose-300 disabled:opacity-50 cursor-pointer"
              >
                <Square className="h-3 w-3 fill-current" />
                {chatCancelling ? t("cc.stopping") : t("cc.stop")}
              </button>
            )}
            <button
              type="submit"
              disabled={chatSending || (chatMode === "claudecode" && chatBusy) || !chatInput.trim()}
              className="inline-flex shrink-0 items-center gap-1.5 rounded-md bg-primary px-3 py-2 font-mono text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {chatSending || (chatMode === "claudecode" && chatBusy) ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <Send className="h-3.5 w-3.5" />
              )}
              {t("wb.right.chatSend")}
            </button>
          </div>
        </form>
      </section>
    </div>
  );
}
