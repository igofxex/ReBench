"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import Link from "next/link";
import {
  Activity,
  Binary,
  Check,
  CheckCircle2,
  Copy,
  Download,
  FileCode2,
  FileText,
  Hammer,
  Loader2,
  Maximize2,
  MessageSquare,
  Minimize2,
  RefreshCw,
  Send,
  Sparkles,
} from "lucide-react";
import {
  generateTaskReport,
  getClaudeCodeMessages,
  getTaskChatHistory,
  getTaskReport,
  sendClaudeCodeChat,
  sendTaskChat,
} from "@/lib/api";
import { computeCoverage, extractNodeText, formatBytes, formatTime } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type { ChatTurn, TaskReportResponse } from "@/lib/types";
import { Markdown } from "./markdown";
import { StatusBadge } from "./status-badge";

export function ReportWorkbench({ taskId }: { taskId: string }) {
  const { t } = useI18n();

  const [report, setReport] = useState<TaskReportResponse | null>(null);
  const [markdown, setMarkdown] = useState<string>("");
  const [activeTab, setActiveTab] = useState<"structured" | "markdown">("structured");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [generatingAi, setGeneratingAi] = useState(false);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  // Persistent Interactive Deep-Dive Chat (Claude Code Super-Agent or MainAgent)
  const [chatAgentMode, setChatAgentMode] = useState<"claudecode" | "mainagent">("claudecode");
  const [claudeTurns, setClaudeTurns] = useState<ChatTurn[]>([]);
  const [mainTurns, setMainTurns] = useState<ChatTurn[]>([]);
  const [chatInput, setChatInput] = useState("");
  const [chatSending, setChatSending] = useState(false);
  const [chatErr, setChatErr] = useState<string | null>(null);
  const chatScrollRef = useRef<HTMLDivElement | null>(null);

  const chatTurns = chatAgentMode === "claudecode" ? claudeTurns : mainTurns;

  // Resizable 2-Pane Split
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [leftPct, setLeftPct] = useState<number>(62);
  const [focusedPane, setFocusedPane] = useState<"report" | "chat" | null>(null);

  const loadData = useCallback(async () => {
    setLoading(true);
    try {
      const [rep, hist, ccHist] = await Promise.all([
        getTaskReport(taskId),
        getTaskChatHistory(taskId).catch(() => []),
        getClaudeCodeMessages(taskId).catch(() => []),
      ]);
      setReport(rep);
      setMarkdown(rep.markdown || "");
      setMainTurns(
        hist.map((m) => ({
          id: `db-${m.id}`,
          role: m.role,
          content: m.content,
          timestamp: m.created_at,
        })),
      );
      setClaudeTurns(
        ccHist.map((m) => ({
          id: `cc-${m.id}`,
          role: m.role === "assistant" ? "assistant" : "user",
          content: m.content,
          timestamp: m.created_at,
        })),
      );
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load task report");
    } finally {
      setLoading(false);
    }
  }, [taskId]);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  useEffect(() => {
    const el = chatScrollRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [chatTurns.length]);

  const startResize = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      e.preventDefault();
      const box = containerRef.current;
      if (!box) return;
      const totalWidth = box.getBoundingClientRect().width;
      if (totalWidth <= 0) return;

      const startX = e.clientX;
      const startLeft = leftPct;

      const onMove = (ev: PointerEvent) => {
        const deltaPct = ((ev.clientX - startX) / totalWidth) * 100;
        const next = Math.min(82, Math.max(25, startLeft + deltaPct));
        setLeftPct(Number(next.toFixed(2)));
      };

      const onUp = () => {
        window.removeEventListener("pointermove", onMove);
        window.removeEventListener("pointerup", onUp);
      };

      window.addEventListener("pointermove", onMove);
      window.addEventListener("pointerup", onUp);
    },
    [leftPct],
  );

  const handleCopy = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((cur) => (cur === key ? null : cur)), 1600);
    } catch {
      // ignore clipboard restrictions
    }
  };

  const handleDownloadMd = () => {
    if (!markdown) return;
    const blob = new Blob([markdown], { type: "text/markdown;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `rebench-task-${taskId}-report.md`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  };

  const handleGenerateAiReport = async () => {
    if (generatingAi) return;
    setGeneratingAi(true);
    setChatErr(null);
    try {
      const res = await generateTaskReport(taskId);
      if (res.markdown) {
        setMarkdown(res.markdown);
        setActiveTab("markdown");
      }
      await loadData();
    } catch (err) {
      setChatErr(err instanceof Error ? err.message : "Failed to synthesize report");
    } finally {
      setGeneratingAi(false);
    }
  };

  const sendMessage = async (msgText: string) => {
    const trimmed = msgText.trim();
    if (!trimmed || chatSending) return;
    setChatSending(true);
    setChatErr(null);
    const modeAtSend = chatAgentMode;
    const setter = modeAtSend === "claudecode" ? setClaudeTurns : setMainTurns;
    const userTurn: ChatTurn = {
      id: `u-${Date.now()}`,
      role: "user",
      content: trimmed,
      timestamp: new Date().toISOString(),
    };
    setter((prev) => [...prev, userTurn]);
    setChatInput("");
    try {
      if (modeAtSend === "claudecode") {
        const res = await sendClaudeCodeChat(trimmed, Number(taskId));
        if (res.messages && res.messages.length > 0) {
          setClaudeTurns(
            res.messages.map((m) => ({
              id: `cc-${m.id}`,
              role: m.role === "assistant" ? "assistant" : "user",
              content: m.content,
              timestamp: m.created_at,
            })),
          );
        } else {
          setClaudeTurns((prev) => [
            ...prev,
            { id: `cc-a-${Date.now()}`, role: "assistant", content: res.reply, timestamp: new Date().toISOString() },
          ]);
        }
      } else {
        const res = await sendTaskChat(taskId, trimmed);
        setMainTurns((prev) => [
          ...prev,
          {
            id: `a-${Date.now()}`,
            role: "assistant",
            content: res.reply,
            timestamp: new Date().toISOString(),
          },
        ]);
      }
      const freshReport = await getTaskReport(taskId);
      setReport(freshReport);
    } catch (err) {
      setChatErr(err instanceof Error ? err.message : "Chat failed");
      setChatInput(trimmed);
    } finally {
      setChatSending(false);
    }
  };

  if (loading && !report) {
    return (
      <div className="flex min-h-[calc(100vh-3rem)] items-center justify-center bg-background font-mono text-xs text-muted-foreground">
        <Loader2 className="mr-2 h-4 w-4 animate-spin text-primary" />
        {t("common.loading")}
      </div>
    );
  }

  if (error && !report) {
    return (
      <div className="flex min-h-[calc(100vh-3rem)] flex-col items-center justify-center gap-3 p-6">
        <div className="rounded-md border border-rose-500/40 bg-rose-50 px-4 py-3 font-mono text-xs text-rose-700 dark:bg-rose-500/15 dark:text-rose-300">
          {error}
        </div>
        <button
          type="button"
          onClick={() => void loadData()}
          className="rounded-md border border-border bg-card px-3 py-1.5 text-xs hover:bg-accent cursor-pointer"
        >
          {t("common.retry")}
        </button>
      </div>
    );
  }

  const task = report?.task;
  const graph = report?.graph;
  const cov = computeCoverage(graph?.coverage ?? task?.coverage);
  const conclusions = graph?.conclusions ?? [];
  const facts = (graph?.recent_facts ?? []).filter((f) => f.state !== "origin");
  const artifacts = report?.artifacts ?? [];
  const symbols = report?.symbols ?? [];
  const samples = graph?.samples ?? [];

  const showReport = focusedPane === null || focusedPane === "report";
  const showChat = focusedPane === null || focusedPane === "chat";

  return (
    <div className="flex min-h-[calc(100vh-3rem)] lg:h-[calc(100vh-3rem)] flex-col bg-background text-foreground overflow-x-hidden lg:overflow-hidden">
      {/* Top Bar */}
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-b border-border bg-card/85 px-4 py-2.5">
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2">
            <FileText className="h-4 w-4 text-primary shrink-0" />
            <span className="font-mono text-xs text-muted-foreground">#{task?.id ?? taskId}</span>
            <h1 className="truncate text-sm font-semibold">{task?.title || t("report.title")}</h1>
            {task?.status && <StatusBadge status={task.status} />}
          </div>
          <p className="truncate text-xs text-muted-foreground">{t("report.subtitle")}</p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            disabled={generatingAi}
            onClick={() => void handleGenerateAiReport()}
            className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer transition-opacity"
          >
            {generatingAi ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Sparkles className="h-3.5 w-3.5" />}
            {generatingAi ? t("report.generating") : t("report.generateAi")}
          </button>

          <button
            type="button"
            onClick={() => void handleCopy("md", markdown)}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-background px-2.5 py-1.5 text-xs font-medium hover:bg-accent transition-colors cursor-pointer"
          >
            {copiedKey === "md" ? <Check className="h-3.5 w-3.5 text-emerald-600" /> : <Copy className="h-3.5 w-3.5" />}
            {copiedKey === "md" ? t("report.copied") : t("report.copyMd")}
          </button>

          <button
            type="button"
            onClick={handleDownloadMd}
            className="inline-flex items-center gap-1.5 rounded-md border border-border bg-background px-2.5 py-1.5 text-xs font-medium hover:bg-accent transition-colors cursor-pointer"
          >
            <Download className="h-3.5 w-3.5" />
            {t("report.downloadMd")}
          </button>

          <Link
            href={`/tasks/detail?id=${taskId}`}
            className="inline-flex items-center gap-1.5 rounded-md border border-teal-500/40 bg-teal-50 px-2.5 py-1.5 text-xs font-medium text-teal-700 dark:bg-teal-500/15 dark:text-teal-300 hover:opacity-90"
          >
            <Activity className="h-3.5 w-3.5" />
            {t("report.backDetail")}
          </Link>

          <button
            type="button"
            onClick={() => void loadData()}
            className="inline-flex items-center justify-center rounded-md border border-border bg-background p-1.5 text-muted-foreground hover:bg-accent hover:text-foreground cursor-pointer"
          >
            <RefreshCw className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {/* Resizable 2-Pane Body */}
      <div
        ref={containerRef}
        className="flex flex-1 flex-col lg:flex-row min-h-0 overflow-x-hidden lg:overflow-hidden"
      >
        {showReport && (
          <section
            style={
              focusedPane === "report"
                ? { flexBasis: "100%" }
                : ({ "--rb-rep-w": `${leftPct}%` } as React.CSSProperties)
            }
            className={`flex min-w-0 flex-col bg-background lg:h-full lg:overflow-hidden ${
              focusedPane === "report" ? "w-full flex-1" : "lg:w-[var(--rb-rep-w)] shrink-0"
            }`}
          >
            <div className="flex shrink-0 items-center justify-between border-b border-border bg-muted/40 px-3 pt-2">
              <div className="flex items-center gap-1">
                <button
                  type="button"
                  onClick={() => setActiveTab("structured")}
                  className={`rounded-t-md border-b-2 px-3 py-2 font-mono text-xs transition-colors cursor-pointer ${
                    activeTab === "structured"
                      ? "border-primary bg-background text-foreground font-semibold"
                      : "border-transparent text-muted-foreground hover:text-foreground"
                  }`}
                >
                  {t("report.tabStructured")}
                </button>
                <button
                  type="button"
                  onClick={() => setActiveTab("markdown")}
                  className={`rounded-t-md border-b-2 px-3 py-2 font-mono text-xs transition-colors cursor-pointer ${
                    activeTab === "markdown"
                      ? "border-primary bg-background text-foreground font-semibold"
                      : "border-transparent text-muted-foreground hover:text-foreground"
                  }`}
                >
                  {t("report.tabMarkdown")}
                </button>
              </div>
              <button
                type="button"
                onClick={() => setFocusedPane((c) => (c === "report" ? null : "report"))}
                title={focusedPane === "report" ? t("wb.focusRestore") : t("wb.focusMaximize")}
                className="mb-1 inline-flex h-6 w-6 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent cursor-pointer"
              >
                {focusedPane === "report" ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
              </button>
            </div>

            <div className="flex-1 overflow-y-auto p-4 space-y-5">
              {activeTab === "markdown" ? (
                <div className="rounded-xl border border-border bg-card p-6 shadow-xs">
                  <Markdown text={markdown} />
                </div>
              ) : (
                <>
                  {/* Samples & Coverage */}
                  <div className="rounded-xl border border-border bg-card p-4 shadow-xs space-y-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                        <Binary className="h-4 w-4 text-primary" />
                        {t("report.samples")}
                      </span>
                      <span className="rounded-full border border-teal-500/35 bg-teal-50 px-2.5 py-0.5 font-mono text-xs font-semibold text-teal-700 dark:bg-teal-500/15 dark:text-teal-300">
                        {cov.analyzed} / {cov.total} ({cov.percent}%)
                      </span>
                    </div>
                    <p className="text-xs text-foreground leading-relaxed [overflow-wrap:anywhere]">{task?.goal}</p>
                    {samples.length > 0 && (
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                        {samples.map((smp) => (
                          <div key={smp.id} className="rounded-lg border border-border bg-muted/30 p-2.5 font-mono text-xs space-y-1">
                            <div className="flex items-center justify-between gap-2">
                              <span className="font-semibold text-foreground truncate">{smp.name}</span>
                              <span className="text-[11px] text-muted-foreground">{formatBytes(smp.size_bytes)}</span>
                            </div>
                            <div className="text-[11px] text-muted-foreground">
                              {smp.format} · {smp.arch}/{smp.bits}bit · entry {smp.entry_va}
                            </div>
                            <div className="truncate text-[10px] text-muted-foreground/80">sha256: {smp.sha256}</div>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>

                  {/* Conclusions */}
                  <div className="space-y-2.5">
                    <h2 className="flex items-center gap-2 text-sm font-semibold">
                      <FileCode2 className="h-4 w-4 text-emerald-600" />
                      {t("report.conclusions")} ({conclusions.length})
                    </h2>
                    {conclusions.length === 0 ? (
                      <div className="rounded-xl border border-dashed border-border bg-card/60 p-4 text-xs text-muted-foreground">
                        {t("report.noConclusions")}
                      </div>
                    ) : (
                      conclusions.map((c) => {
                        const info = extractNodeText(c.payload);
                        return (
                          <div key={c.id} className="rb-enter rounded-xl border border-emerald-500/35 bg-emerald-50/70 dark:bg-emerald-500/10 p-4 space-y-2 shadow-xs">
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex items-center gap-2 min-w-0">
                                <span className="font-mono text-xs font-semibold text-emerald-800 dark:text-emerald-300">#{c.id}</span>
                                <span className="text-sm font-semibold text-foreground [overflow-wrap:anywhere]">{info.title}</span>
                              </div>
                              <StatusBadge status={c.state} />
                            </div>
                            {info.body && (
                              <div className="leading-relaxed">
                                <Markdown text={info.body} compact />
                              </div>
                            )}
                            {info.evidence && (
                              <div className="rounded-md border border-emerald-500/25 bg-card/90 p-2 font-mono text-[11px] text-muted-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">
                                {info.evidence}
                              </div>
                            )}
                          </div>
                        );
                      })
                    )}
                  </div>

                  {/* Build Artifacts & Reconstructed Source Code */}
                  {artifacts.length > 0 && (
                    <div className="space-y-2.5">
                      <h2 className="flex items-center gap-2 text-sm font-semibold">
                        <Hammer className="h-4 w-4 text-teal-600" />
                        {t("report.artifacts")} ({artifacts.length})
                      </h2>
                      {artifacts.map((art) => (
                        <div key={art.id} className="rounded-xl border border-border bg-card p-4 shadow-xs space-y-2.5">
                          <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-xs">
                            <div className="flex flex-wrap items-center gap-2">
                              <span className="font-semibold">#{art.id} ({art.lang})</span>
                              <span
                                className={`rounded-full border px-2 py-0.5 text-[11px] ${
                                  art.compile_ok
                                    ? "border-emerald-500/40 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300"
                                    : "border-rose-500/40 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300"
                                }`}
                              >
                                {art.compile_ok ? "COMPILED" : "BUILD FAIL"}
                              </span>
                              {art.match_total > 0 && (
                                <span className="rounded-full border border-teal-500/40 bg-teal-50 px-2 py-0.5 text-[11px] text-teal-700 dark:bg-teal-500/15 dark:text-teal-300">
                                  match {art.match_passed}/{art.match_total}
                                </span>
                              )}
                            </div>
                            {art.source_code && (
                              <button
                                type="button"
                                onClick={() => void handleCopy(`art-${art.id}`, art.source_code || "")}
                                className="inline-flex items-center gap-1 rounded border border-border bg-background px-2 py-0.5 text-[11px] hover:bg-accent cursor-pointer"
                              >
                                {copiedKey === `art-${art.id}` ? <Check className="h-3 w-3 text-emerald-600" /> : <Copy className="h-3 w-3" />}
                                {copiedKey === `art-${art.id}` ? t("report.copied") : t("common.open")}
                              </button>
                            )}
                          </div>
                          {art.diff_summary && (
                            <div className="font-mono text-xs text-muted-foreground [overflow-wrap:anywhere]">{art.diff_summary}</div>
                          )}
                          {art.source_code && (
                            <pre className="max-h-72 overflow-auto rounded-lg border border-border bg-slate-900 p-3 font-mono text-[11px] leading-relaxed text-teal-100 whitespace-pre-wrap [overflow-wrap:anywhere]">
                              {art.source_code}
                            </pre>
                          )}
                        </div>
                      ))}
                    </div>
                  )}

                  {/* Facts */}
                  {facts.length > 0 && (
                    <div className="space-y-2">
                      <h2 className="flex items-center gap-2 text-sm font-semibold">
                        <CheckCircle2 className="h-4 w-4 text-cyan-600" />
                        {t("report.facts")} ({facts.length})
                      </h2>
                      <div className="space-y-2">
                        {facts.map((f) => {
                          const info = extractNodeText(f.payload);
                          return (
                            <div key={f.id} className="rounded-lg border border-border bg-card p-3 space-y-1 text-xs">
                              <div className="flex items-center justify-between gap-2 font-mono">
                                <span className="font-semibold text-foreground [overflow-wrap:anywhere]">#{f.id} {info.title}</span>
                                <StatusBadge status={f.state} />
                              </div>
                              {info.body && (
                                <div className="text-muted-foreground whitespace-pre-wrap [overflow-wrap:anywhere] leading-relaxed">
                                  {info.body}
                                </div>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    </div>
                  )}

                  {/* Notable Symbols */}
                  {symbols.length > 0 && (
                    <div className="space-y-2">
                      <h2 className="text-sm font-semibold">
                        {t("report.symbols")} ({symbols.length})
                      </h2>
                      <div className="overflow-x-auto rounded-xl border border-border bg-card">
                        <table className="w-full text-left border-collapse font-mono text-xs">
                          <thead>
                            <tr className="border-b border-border bg-muted/40 text-[11px] text-muted-foreground">
                              <th className="px-3 py-2">{t("wb.left.symName")}</th>
                              <th className="px-3 py-2">{t("wb.left.symKind")}</th>
                              <th className="px-3 py-2">{t("wb.left.symVa")}</th>
                              <th className="px-3 py-2">{t("wb.left.symState")}</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-border">
                            {symbols.slice(0, 40).map((s) => (
                              <tr key={s.id} className="hover:bg-muted/25">
                                <td className="px-3 py-1.5 font-medium text-foreground">{s.name}</td>
                                <td className="px-3 py-1.5 text-muted-foreground">{s.kind}</td>
                                <td className="px-3 py-1.5 text-muted-foreground">{s.va_start}</td>
                                <td className="px-3 py-1.5">
                                  <span
                                    className={`rounded-full px-2 py-0.5 text-[10px] ${
                                      s.analyzed
                                        ? "bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300"
                                        : "bg-muted text-muted-foreground"
                                    }`}
                                  >
                                    {s.analyzed ? t("wb.left.symAnalyzed") : t("wb.left.symRaw")}
                                  </span>
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>
                  )}
                </>
              )}
            </div>
          </section>
        )}

        {focusedPane === null && (
          <div
            onPointerDown={startResize}
            title={t("wb.resizeHint")}
            className="hidden lg:flex w-1.5 shrink-0 cursor-col-resize items-center justify-center border-x border-border/60 bg-muted/50 hover:bg-teal-500/25 active:bg-teal-500/40 transition-colors"
          >
            <div className="h-10 w-0.5 rounded-full bg-teal-600/40" />
          </div>
        )}

        {showChat && (
          <section className="flex min-w-0 flex-1 flex-col bg-background lg:h-full lg:overflow-hidden min-h-[420px]">
            <div className="flex shrink-0 items-center justify-between gap-2 border-b border-border bg-muted/40 px-3.5 py-2.5">
              <div className="min-w-0">
                <div className="flex items-center gap-2 font-mono text-xs font-semibold">
                  {chatAgentMode === "claudecode" ? (
                    <Sparkles className="h-4 w-4 text-primary shrink-0" />
                  ) : (
                    <MessageSquare className="h-4 w-4 text-primary shrink-0" />
                  )}
                  <span className="truncate">
                    {chatAgentMode === "claudecode" ? t("cc.modeClaude") : t("report.chatTitle")}
                  </span>
                </div>
                <p className="mt-0.5 truncate text-[11px] text-muted-foreground">{t("report.chatDesc")}</p>
              </div>
              <div className="flex items-center gap-1.5 shrink-0">
                <div className="inline-flex rounded-md border border-border bg-background p-0.5 text-[10px] font-mono">
                  <button
                    type="button"
                    onClick={() => setChatAgentMode("claudecode")}
                    className={`rounded px-1.5 py-0.5 cursor-pointer transition-colors ${
                      chatAgentMode === "claudecode"
                        ? "bg-primary text-primary-foreground font-semibold"
                        : "text-muted-foreground hover:text-foreground"
                    }`}
                  >
                    Claude Code
                  </button>
                  <button
                    type="button"
                    onClick={() => setChatAgentMode("mainagent")}
                    className={`rounded px-1.5 py-0.5 cursor-pointer transition-colors ${
                      chatAgentMode === "mainagent"
                        ? "bg-primary text-primary-foreground font-semibold"
                        : "text-muted-foreground hover:text-foreground"
                    }`}
                  >
                    MainAgent
                  </button>
                </div>
                <button
                  type="button"
                  onClick={() => setFocusedPane((c) => (c === "chat" ? null : "chat"))}
                  title={focusedPane === "chat" ? t("wb.focusRestore") : t("wb.focusMaximize")}
                  className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded border border-border bg-background text-muted-foreground hover:bg-accent cursor-pointer"
                >
                  {focusedPane === "chat" ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
                </button>
              </div>
            </div>

            {/* Quick Deep-Dive Chips */}
            <div className="flex shrink-0 flex-wrap gap-1.5 border-b border-border bg-secondary/35 px-3.5 py-2">
              {[
                t("report.quickReport"),
                t("report.quickDecrypt"),
                t("report.quickAsm"),
                t("report.quickNext"),
              ].map((q) => (
                <button
                  key={q}
                  type="button"
                  disabled={chatSending}
                  onClick={() => void sendMessage(q)}
                  className="rounded-full border border-teal-500/35 bg-card px-2.5 py-1 text-[11px] font-medium text-teal-800 dark:text-teal-300 hover:bg-accent transition-colors disabled:opacity-50 cursor-pointer"
                >
                  {q}
                </button>
              ))}
            </div>

            <div ref={chatScrollRef} className="flex-1 overflow-y-auto p-3.5 space-y-3">
              {chatTurns.length === 0 ? (
                <div className="py-12 text-center font-mono text-xs text-muted-foreground">
                  {t("wb.right.chatEmpty")}
                </div>
              ) : (
                chatTurns.map((turn) => (
                  <div
                    key={turn.id}
                    className={`rb-enter rounded-xl border p-3 text-xs leading-relaxed ${
                      turn.role === "user"
                        ? "ml-6 border-teal-500/35 bg-teal-50 text-foreground dark:bg-teal-500/15"
                        : "mr-4 border-border bg-card text-foreground shadow-2xs"
                    }`}
                  >
                    <div className="mb-1 flex items-center justify-between font-mono text-[10px] text-muted-foreground">
                      <span className={turn.role === "user" ? "font-semibold text-teal-700 dark:text-teal-300" : "font-semibold text-emerald-700 dark:text-emerald-300"}>
                        {turn.role === "user"
                          ? t("wb.right.operator")
                          : chatAgentMode === "claudecode"
                            ? t("cc.agentTag")
                            : t("wb.right.mainagent")}
                      </span>
                      <span>{formatTime(turn.timestamp)}</span>
                    </div>
                    {turn.role === "assistant" ? (
                      <Markdown text={turn.content} compact />
                    ) : (
                      <div className="whitespace-pre-wrap [overflow-wrap:anywhere]">{turn.content}</div>
                    )}
                  </div>
                ))
              )}
            </div>

            <form
              onSubmit={(e) => {
                e.preventDefault();
                void sendMessage(chatInput);
              }}
              className="shrink-0 border-t border-border bg-muted/30 p-3 space-y-2"
            >
              {chatErr && (
                <div className="rounded border border-rose-500/40 bg-rose-50 px-2.5 py-1 font-mono text-[11px] text-rose-700 dark:bg-rose-500/15 dark:text-rose-300">
                  {chatErr}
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
                      void sendMessage(chatInput);
                    }
                  }}
                  placeholder={`${t("wb.right.chatPlaceholder")} (Shift+Enter 换行)`}
                  className="min-w-0 flex-1 resize-y max-h-36 rounded-md border border-input bg-background px-3 py-2 text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
                />
                <button
                  type="submit"
                  disabled={chatSending || !chatInput.trim()}
                  className="inline-flex shrink-0 items-center gap-1.5 rounded-md bg-primary px-3.5 py-2 font-mono text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 cursor-pointer"
                >
                  {chatSending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Send className="h-3.5 w-3.5" />}
                  {t("wb.right.chatSend")}
                </button>
              </div>
            </form>
          </section>
        )}
      </div>
    </div>
  );
}
