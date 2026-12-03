"use client";

import React, { useEffect, useState } from "react";
import {
  Brain,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  Loader2,
  Wrench,
  XCircle,
} from "lucide-react";
import { formatJson } from "@/lib/format";
import type { ChatTurnTrace, LiveChatSnapshot, LiveToolStep, StreamProgress } from "@/lib/types";
import { Markdown } from "./markdown";

export function applyStreamProgress(
  prev: LiveChatSnapshot | null,
  ev: StreamProgress,
): LiveChatSnapshot | null {
  const now = Date.now();
  if (ev.kind === "done" || ev.kind === "error") {
    return null;
  }
  const base: LiveChatSnapshot = prev ?? {
    task_id: ev.task_id,
    worker: ev.worker,
    busy: true,
    turn: ev.turn || 1,
    phase: "thinking",
    thinking: "",
    text: "",
    tools: [],
    started_at: now,
    updated_at: now,
  };
  const tools = [...(base.tools ?? [])];

  switch (ev.kind) {
    case "turn_start":
      return {
        ...base,
        busy: true,
        turn: ev.turn || base.turn + 1,
        phase: "thinking",
        text: "",
        thinking: ev.turn && ev.turn > 1 && base.thinking ? `${base.thinking}\n` : base.thinking,
        updated_at: now,
      };
    case "thinking_delta":
      return {
        ...base,
        busy: true,
        phase: "thinking",
        thinking: ((base.thinking ?? "") + (ev.text ?? "")).slice(-32768),
        updated_at: now,
      };
    case "text_delta":
      return {
        ...base,
        busy: true,
        phase: "text",
        text: ((base.text ?? "") + (ev.text ?? "")).slice(-32768),
        updated_at: now,
      };
    case "tool_use":
      tools.push({
        tool_use_id: ev.tool_use_id || `t-${now}-${tools.length}`,
        tool: ev.tool || "tool",
        summary: ev.summary || "",
        detail: ev.detail,
        status: "running",
      });
      return {
        ...base,
        busy: true,
        phase: "tool",
        tools,
        updated_at: now,
      };
    case "tool_result": {
      const status = ev.is_error ? "error" : "ok";
      let matched = false;
      for (let i = tools.length - 1; i >= 0; i--) {
        if (
          (ev.tool_use_id && tools[i].tool_use_id === ev.tool_use_id) ||
          (!ev.tool_use_id && tools[i].tool === ev.tool && tools[i].status === "running")
        ) {
          tools[i] = {
            ...tools[i],
            status,
            is_error: ev.is_error,
            output: ev.detail || ev.summary || "",
          };
          matched = true;
          break;
        }
      }
      if (!matched) {
        tools.push({
          tool_use_id: ev.tool_use_id || `tr-${now}-${tools.length}`,
          tool: ev.tool || "tool",
          summary: ev.summary || "",
          output: ev.detail || ev.summary || "",
          status,
          is_error: ev.is_error,
        });
      }
      return {
        ...base,
        busy: true,
        phase: "thinking",
        tools,
        updated_at: now,
      };
    }
    default:
      return base;
  }
}

function ToolStepItem({ step }: { step: LiveToolStep }) {
  const [open, setOpen] = useState(false);
  const running = step.status === "running";
  const isErr = step.status === "error" || step.is_error;

  return (
    <div
      className={`rounded border text-[11px] font-mono overflow-hidden ${
        running
          ? "border-teal-500/50 bg-teal-500/10"
          : isErr
            ? "border-rose-500/40 bg-rose-500/10"
            : "border-border bg-background/80"
      }`}
    >
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        className="flex w-full items-center justify-between gap-2 px-2 py-1 text-left hover:bg-accent/40 cursor-pointer"
      >
        <div className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
          {open ? (
            <ChevronDown className="h-3 w-3 shrink-0 text-muted-foreground" />
          ) : (
            <ChevronRight className="h-3 w-3 shrink-0 text-muted-foreground" />
          )}
          {running ? (
            <Loader2 className="h-3 w-3 shrink-0 animate-spin text-teal-600 dark:text-teal-400" />
          ) : isErr ? (
            <XCircle className="h-3 w-3 shrink-0 text-rose-500" />
          ) : (
            <CheckCircle2 className="h-3 w-3 shrink-0 text-emerald-600 dark:text-emerald-400" />
          )}
          <span className="font-semibold text-foreground shrink-0">{step.tool}</span>
          <span className="truncate text-muted-foreground">{step.summary}</span>
        </div>
        <span
          className={`shrink-0 text-[10px] ${
            running
              ? "text-teal-700 dark:text-teal-300"
              : isErr
                ? "text-rose-600 dark:text-rose-300"
                : "text-emerald-600 dark:text-emerald-400"
          }`}
        >
          {running ? "执行中" : isErr ? "失败" : "完成"}
        </span>
      </button>
      {open && (
        <div className="border-t border-border/70 bg-muted/30 p-2 space-y-1.5">
          {step.detail && (
            <div>
              <div className="text-[10px] text-muted-foreground mb-0.5">输入参数</div>
              <pre className="max-h-32 overflow-auto rounded border border-border bg-background p-1.5 text-[10px] whitespace-pre-wrap break-all">
                {formatJson(step.detail)}
              </pre>
            </div>
          )}
          {step.output && (
            <div>
              <div className="text-[10px] text-muted-foreground mb-0.5">返回结果</div>
              <pre className="max-h-40 overflow-auto rounded border border-border bg-background p-1.5 text-[10px] whitespace-pre-wrap break-all">
                {step.output}
              </pre>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

export function LiveAgentTraceCard({ live }: { live: LiveChatSnapshot }) {
  const [elapsedSec, setElapsedSec] = useState<number>(() =>
    Math.max(0, (Date.now() - (live.started_at || Date.now())) / 1000),
  );
  const [thinkingOpen, setThinkingOpen] = useState(true);

  useEffect(() => {
    if (!live.busy) return;
    const base = live.started_at || Date.now();
    const timer = window.setInterval(() => {
      setElapsedSec(Math.max(0, (Date.now() - base) / 1000));
    }, 250);
    return () => window.clearInterval(timer);
  }, [live.busy, live.started_at]);

  const tools = live.tools ?? [];
  const runningTool = [...tools].reverse().find((t) => t.status === "running");

  const phaseLabel =
    live.phase === "tool" && runningTool
      ? `正在调用工具: ${runningTool.tool}`
      : live.phase === "text"
        ? "正在生成回复..."
        : "正在深度思考与规划...";

  return (
    <div className="rounded-xl border border-teal-500/45 bg-teal-50/40 dark:bg-teal-500/10 p-3 space-y-2.5 shadow-2xs">
      {/* Live Header */}
      <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[11px]">
        <div className="flex items-center gap-2 min-w-0">
          <Loader2 className="h-3.5 w-3.5 animate-spin text-teal-600 dark:text-teal-400 shrink-0" />
          <span className="font-semibold text-teal-800 dark:text-teal-200 truncate">{phaseLabel}</span>
          <span className="rounded border border-teal-500/30 bg-background/80 px-1.5 py-0.2 text-[10px] text-muted-foreground shrink-0">
            Turn #{live.turn || 1}
          </span>
        </div>
        <span className="text-[10px] text-muted-foreground tabular-nums shrink-0">
          {elapsedSec.toFixed(1)}s
        </span>
      </div>

      {/* Streaming Thinking */}
      {live.thinking && (
        <div className="rounded-md border border-cyan-500/30 bg-background/80 overflow-hidden">
          <button
            type="button"
            onClick={() => setThinkingOpen((v) => !v)}
            className="flex w-full items-center justify-between gap-2 px-2.5 py-1 text-left font-mono text-[11px] text-cyan-700 dark:text-cyan-300 hover:bg-accent/30 cursor-pointer"
          >
            <span className="flex items-center gap-1.5">
              <Brain className="h-3 w-3 shrink-0" />
              思考过程 ({live.thinking.length} chars)
            </span>
            {thinkingOpen ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
          </button>
          {thinkingOpen && (
            <pre className="max-h-36 overflow-y-auto border-t border-border/60 px-2.5 py-2 font-mono text-[11px] text-muted-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">
              {live.thinking}
            </pre>
          )}
        </div>
      )}

      {/* Tool Calls Timeline */}
      {tools.length > 0 && (
        <div className="space-y-1">
          <div className="flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            <Wrench className="h-3 w-3" />
            工具调用流程 ({tools.length})
          </div>
          <div className="space-y-1 max-h-52 overflow-y-auto pr-0.5">
            {tools.map((step, i) => (
              <ToolStepItem key={step.tool_use_id || `${step.tool}-${i}`} step={step} />
            ))}
          </div>
        </div>
      )}

      {/* Streaming Partial Answer */}
      {live.text && (
        <div className="rounded-md border border-border bg-card p-2.5 text-xs">
          <div className="mb-1 flex items-center gap-1 font-mono text-[10px] text-emerald-700 dark:text-emerald-400">
            <Cpu className="h-3 w-3" />
            实时输出
          </div>
          <Markdown text={live.text} compact />
        </div>
      )}
    </div>
  );
}

export function CompletedTraceDisclosure({ trace }: { trace: ChatTurnTrace }) {
  const [open, setOpen] = useState(false);
  const tools = trace.tools ?? [];
  const hasThinking = Boolean(trace.thinking && trace.thinking.trim());
  if (!hasThinking && tools.length === 0) return null;

  return (
    <div className="mb-2 rounded-md border border-border/80 bg-muted/30 overflow-hidden">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        className="flex w-full items-center justify-between gap-2 px-2.5 py-1 text-left font-mono text-[10px] text-muted-foreground hover:bg-accent/40 cursor-pointer"
      >
        <span className="flex items-center gap-1.5">
          {open ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
          <Brain className="h-3 w-3 text-cyan-600 dark:text-cyan-400" />
          <span>
            推理轨迹{trace.turns ? ` · ${trace.turns} 轮` : ""}
            {tools.length > 0 ? ` · 调用 ${tools.length} 个工具` : ""}
          </span>
        </span>
        {trace.elapsed_ms ? <span>{(trace.elapsed_ms / 1000).toFixed(1)}s</span> : null}
      </button>
      {open && (
        <div className="border-t border-border/70 p-2 space-y-2">
          {hasThinking && (
            <pre className="max-h-40 overflow-y-auto rounded border border-border bg-background p-2 font-mono text-[10px] text-muted-foreground whitespace-pre-wrap [overflow-wrap:anywhere]">
              {trace.thinking}
            </pre>
          )}
          {tools.length > 0 && (
            <div className="space-y-1">
              {tools.map((s, idx) => (
                <ToolStepItem key={s.tool_use_id || `${s.tool}-${idx}`} step={s} />
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
