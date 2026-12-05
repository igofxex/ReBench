"use client";

import React, { useMemo, useState } from "react";
import Link from "next/link";
import { BarChart3, Coins, History, Sparkles } from "lucide-react";
import { formatDateTime } from "@/lib/format";
import { useI18n } from "@/lib/i18n";
import type { TokenUsageDay, TokenUsageStats } from "@/lib/types";

function formatCompactTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (n >= 10_000) return `${(n / 1_000).toFixed(1)}K`;
  return n.toLocaleString();
}

function formatExact(n: number): string {
  return (Number.isFinite(n) ? n : 0).toLocaleString();
}

function hitRatePct(hit: number, miss: number): string {
  const denom = hit + miss;
  if (denom <= 0) return "0.0%";
  return `${((hit * 100) / denom).toFixed(1)}%`;
}

export function TokenUsageCard({
  stats,
  days,
  onChangeDays,
}: {
  stats: TokenUsageStats | null;
  days: number;
  onChangeDays: (d: number) => void;
}) {
  const { t } = useI18n();
  const [tab, setTab] = useState<"chart" | "history">("chart");
  const [hoveredIdx, setHoveredIdx] = useState<number | null>(null);

  const total = stats?.total ?? {
    total_tokens: 0,
    cache_hit_tokens: 0,
    cache_miss_tokens: 0,
    output_tokens: 0,
    requests: 0,
  };
  const today = stats?.today ?? {
    total_tokens: 0,
    cache_hit_tokens: 0,
    cache_miss_tokens: 0,
    output_tokens: 0,
    requests: 0,
  };

  const daily: TokenUsageDay[] = useMemo(() => stats?.daily ?? [], [stats]);
  const history = useMemo(() => stats?.history ?? [], [stats]);

  const maxDayTotal = useMemo(() => {
    let m = 0;
    for (const d of daily) {
      const sum = Math.max(d.total_tokens, d.cache_hit_tokens + d.cache_miss_tokens + d.output_tokens);
      if (sum > m) m = sum;
    }
    return m;
  }, [daily]);

  const hoveredDay = hoveredIdx !== null && hoveredIdx >= 0 && hoveredIdx < daily.length ? daily[hoveredIdx] : null;

  return (
    <section className="rounded-xl border border-border bg-card shadow-xs">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-5 py-3.5">
        <div className="flex items-center gap-2.5">
          <div className="flex h-7 w-7 items-center justify-center rounded-lg border border-violet-500/30 bg-violet-500/10 text-violet-600 dark:text-violet-400">
            <Coins className="h-4 w-4" />
          </div>
          <div>
            <h2 className="text-sm font-semibold">{t("dash.tokens.title")}</h2>
            <p className="text-[11px] text-muted-foreground">{t("dash.tokens.desc")}</p>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {/* Day Range Selector */}
          <div className="inline-flex rounded-md border border-border bg-background p-0.5 font-mono text-[11px]">
            {[
              { d: 7, label: t("dash.tokens.days7") },
              { d: 14, label: t("dash.tokens.days14") },
              { d: 30, label: t("dash.tokens.days30") },
            ].map((opt) => (
              <button
                key={opt.d}
                type="button"
                onClick={() => onChangeDays(opt.d)}
                className={`rounded px-2 py-0.5 cursor-pointer transition-colors ${
                  days === opt.d
                    ? "bg-primary text-primary-foreground font-semibold"
                    : "text-muted-foreground hover:text-foreground"
                }`}
              >
                {opt.label}
              </button>
            ))}
          </div>

          {/* Chart / History Toggle */}
          <div className="inline-flex rounded-md border border-border bg-background p-0.5 text-[11px]">
            <button
              type="button"
              onClick={() => setTab("chart")}
              className={`inline-flex items-center gap-1 rounded px-2 py-0.5 cursor-pointer transition-colors ${
                tab === "chart"
                  ? "bg-violet-600 text-white font-semibold"
                  : "text-muted-foreground hover:text-foreground"
              }`}
            >
              <BarChart3 className="h-3 w-3" />
              {t("dash.tokens.chartTab")}
            </button>
            <button
              type="button"
              onClick={() => setTab("history")}
              className={`inline-flex items-center gap-1 rounded px-2 py-0.5 cursor-pointer transition-colors ${
                tab === "history"
                  ? "bg-violet-600 text-white font-semibold"
                  : "text-muted-foreground hover:text-foreground"
              }`}
            >
              <History className="h-3 w-3" />
              {t("dash.tokens.historyTab")} ({history.length})
            </button>
          </div>
        </div>
      </div>

      {/* Summary KPI Row */}
      <div className="grid grid-cols-1 gap-4 border-b border-border/70 bg-muted/20 p-4 md:grid-cols-2">
        {/* All-Time Total */}
        <div className="rounded-lg border border-border bg-card p-3.5 space-y-2">
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <span className="font-medium">{t("dash.tokens.total")}</span>
            <span className="font-mono text-[11px]">
              {formatExact(total.requests)} {t("dash.tokens.requests")} · {t("dash.tokens.hitRate")}{" "}
              <strong className="text-violet-700 dark:text-violet-300">
                {hitRatePct(total.cache_hit_tokens, total.cache_miss_tokens)}
              </strong>
            </span>
          </div>
          <div className="flex items-baseline gap-2">
            <span className="font-mono text-2xl font-bold tabular-nums">
              {formatCompactTokens(total.total_tokens)}
            </span>
            <span className="font-mono text-xs text-muted-foreground tabular-nums">
              ({formatExact(total.total_tokens)})
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-3 pt-1 font-mono text-[11px]">
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-xs bg-[#5b21b6]" />
              <span className="text-muted-foreground">{t("dash.tokens.cacheHit")}:</span>
              <span className="font-semibold text-foreground">{formatExact(total.cache_hit_tokens)}</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-xs bg-[#c4b5fd]" />
              <span className="text-muted-foreground">{t("dash.tokens.cacheMiss")}:</span>
              <span className="font-semibold text-foreground">{formatExact(total.cache_miss_tokens)}</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-xs bg-[#facc15]" />
              <span className="text-muted-foreground">{t("dash.tokens.output")}:</span>
              <span className="font-semibold text-foreground">{formatExact(total.output_tokens)}</span>
            </span>
          </div>
        </div>

        {/* Today's Total */}
        <div className="rounded-lg border border-border bg-card p-3.5 space-y-2">
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <span className="font-medium flex items-center gap-1.5">
              <Sparkles className="h-3.5 w-3.5 text-amber-500" />
              {t("dash.tokens.today")}
            </span>
            <span className="font-mono text-[11px]">
              {formatExact(today.requests)} {t("dash.tokens.requests")} · {t("dash.tokens.hitRate")}{" "}
              <strong className="text-violet-700 dark:text-violet-300">
                {hitRatePct(today.cache_hit_tokens, today.cache_miss_tokens)}
              </strong>
            </span>
          </div>
          <div className="flex items-baseline gap-2">
            <span className="font-mono text-2xl font-bold tabular-nums text-violet-700 dark:text-violet-300">
              {formatCompactTokens(today.total_tokens)}
            </span>
            <span className="font-mono text-xs text-muted-foreground tabular-nums">
              ({formatExact(today.total_tokens)})
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-3 pt-1 font-mono text-[11px]">
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-xs bg-[#5b21b6]" />
              <span className="text-muted-foreground">{t("dash.tokens.cacheHit")}:</span>
              <span className="font-semibold text-foreground">{formatExact(today.cache_hit_tokens)}</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-xs bg-[#c4b5fd]" />
              <span className="text-muted-foreground">{t("dash.tokens.cacheMiss")}:</span>
              <span className="font-semibold text-foreground">{formatExact(today.cache_miss_tokens)}</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-xs bg-[#facc15]" />
              <span className="text-muted-foreground">{t("dash.tokens.output")}:</span>
              <span className="font-semibold text-foreground">{formatExact(today.output_tokens)}</span>
            </span>
          </div>
        </div>
      </div>

      {/* Main Chart or History Body */}
      {tab === "chart" ? (
        <div className="p-5">
          {/* Legend */}
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2 text-xs">
            <div className="flex flex-wrap items-center gap-4 font-mono text-[11px]">
              <span className="inline-flex items-center gap-1.5">
                <span className="h-3 w-3 rounded-xs bg-[#5b21b6] border border-violet-900/20" />
                {t("dash.tokens.cacheHit")} (深紫)
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="h-3 w-3 rounded-xs bg-[#c4b5fd] border border-violet-400/30" />
                {t("dash.tokens.cacheMiss")} (浅紫)
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="h-3 w-3 rounded-xs bg-[#facc15] border border-amber-500/30" />
                {t("dash.tokens.output")} (黄色)
              </span>
            </div>
            <span className="font-mono text-[11px] text-muted-foreground">
              Max/day: {formatExact(maxDayTotal)}
            </span>
          </div>

          {daily.length === 0 || maxDayTotal === 0 ? (
            <div className="flex h-48 flex-col items-center justify-center rounded-lg border border-dashed border-border bg-muted/20 text-xs text-muted-foreground">
              <BarChart3 className="mb-2 h-6 w-6 opacity-50" />
              {t("dash.tokens.noData")}
            </div>
          ) : (
            <div className="relative">
              {/* Bar Chart Canvas */}
              <div className="relative flex h-56 items-end gap-1.5 sm:gap-2 rounded-lg border border-border/70 bg-muted/15 px-3 pt-8 pb-2">
                {/* Horizontal gridlines */}
                <div className="pointer-events-none absolute inset-x-3 top-8 bottom-2 flex flex-col justify-between">
                  <div className="border-t border-dashed border-border/60 w-full" />
                  <div className="border-t border-dashed border-border/50 w-full" />
                  <div className="border-t border-dashed border-border/50 w-full" />
                  <div className="border-t border-border/70 w-full" />
                </div>

                {daily.map((d, idx) => {
                  const segSum = d.cache_hit_tokens + d.cache_miss_tokens + d.output_tokens;
                  const barTotal = Math.max(d.total_tokens, segSum);
                  const heightPct = maxDayTotal > 0 ? (barTotal / maxDayTotal) * 100 : 0;
                  const denom = segSum > 0 ? segSum : 1;
                  const hitPct = (d.cache_hit_tokens / denom) * 100;
                  const missPct = (d.cache_miss_tokens / denom) * 100;
                  const outPct = (d.output_tokens / denom) * 100;
                  const isHovered = hoveredIdx === idx;

                  return (
                    <div
                      key={d.date}
                      onMouseEnter={() => setHoveredIdx(idx)}
                      onMouseLeave={() => setHoveredIdx(null)}
                      onFocus={() => setHoveredIdx(idx)}
                      onBlur={() => setHoveredIdx(null)}
                      tabIndex={0}
                      className={`group relative flex h-full flex-1 flex-col items-center justify-end cursor-pointer focus:outline-none ${
                        isHovered ? "z-30" : "z-10"
                      }`}
                    >
                      {/* Hover highlight backdrop */}
                      <div
                        className={`pointer-events-none absolute inset-0 rounded transition-colors ${
                          isHovered ? "bg-violet-500/10" : ""
                        }`}
                      />

                      {/* Stacked Bar Column (Bottom->Top: Dark Purple Hit, Light Purple Miss, Yellow Output) */}
                      <div
                        style={{ height: barTotal > 0 ? `${Math.max(4, heightPct)}%` : "2px" }}
                        className={`relative flex w-full max-w-[34px] flex-col-reverse overflow-hidden rounded-t-sm transition-all duration-200 ${
                          isHovered ? "ring-2 ring-violet-500/60 brightness-105" : ""
                        } ${barTotal === 0 ? "bg-border/50" : "shadow-2xs"}`}
                      >
                        {barTotal > 0 && (
                          <>
                            {d.cache_hit_tokens > 0 && (
                              <div
                                style={{ height: `${hitPct}%` }}
                                className="w-full bg-[#5b21b6] transition-all"
                              />
                            )}
                            {d.cache_miss_tokens > 0 && (
                              <div
                                style={{ height: `${missPct}%` }}
                                className="w-full bg-[#c4b5fd] transition-all"
                              />
                            )}
                            {d.output_tokens > 0 && (
                              <div
                                style={{ height: `${outPct}%` }}
                                className="w-full bg-[#facc15] transition-all"
                              />
                            )}
                          </>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>

              {/* Floating Tooltip rendered in top overlay layer above all bars */}
              {hoveredIdx !== null && hoveredDay && (() => {
                const segSum =
                  hoveredDay.cache_hit_tokens + hoveredDay.cache_miss_tokens + hoveredDay.output_tokens;
                const barTotal = Math.max(hoveredDay.total_tokens, segSum);
                const centerPct = ((hoveredIdx + 0.5) / daily.length) * 100;
                const alignClass =
                  hoveredIdx <= 1
                    ? "left-3"
                    : hoveredIdx >= daily.length - 2
                      ? "right-3"
                      : "-translate-x-1/2";
                const posStyle =
                  hoveredIdx <= 1 || hoveredIdx >= daily.length - 2
                    ? undefined
                    : { left: `${centerPct}%` };
                return (
                  <div
                    style={posStyle}
                    className={`pointer-events-none absolute -top-2 z-50 w-52 rounded-lg border border-border bg-popover p-2.5 text-popover-foreground shadow-xl font-mono text-[11px] space-y-1 ${alignClass}`}
                  >
                    <div className="flex items-center justify-between border-b border-border pb-1 font-semibold">
                      <span>{hoveredDay.date}</span>
                      <span className="text-muted-foreground">
                        {hoveredDay.requests} {t("dash.tokens.requests")}
                      </span>
                    </div>
                    <div className="flex items-center justify-between font-bold">
                      <span>Total</span>
                      <span>{formatExact(barTotal)}</span>
                    </div>
                    <div className="flex items-center justify-between">
                      <span className="inline-flex items-center gap-1.5">
                        <span className="h-2 w-2 rounded-xs bg-[#5b21b6]" />
                        {t("dash.tokens.cacheHit")}
                      </span>
                      <span>{formatExact(hoveredDay.cache_hit_tokens)}</span>
                    </div>
                    <div className="flex items-center justify-between">
                      <span className="inline-flex items-center gap-1.5">
                        <span className="h-2 w-2 rounded-xs bg-[#c4b5fd]" />
                        {t("dash.tokens.cacheMiss")}
                      </span>
                      <span>{formatExact(hoveredDay.cache_miss_tokens)}</span>
                    </div>
                    <div className="flex items-center justify-between">
                      <span className="inline-flex items-center gap-1.5">
                        <span className="h-2 w-2 rounded-xs bg-[#facc15]" />
                        {t("dash.tokens.output")}
                      </span>
                      <span>{formatExact(hoveredDay.output_tokens)}</span>
                    </div>
                  </div>
                );
              })()}

              {/* X-axis Date Labels */}
              <div className="mt-1.5 flex items-center gap-1.5 sm:gap-2 px-3 font-mono text-[10px] text-muted-foreground">
                {daily.map((d, idx) => {
                  const showLabel =
                    daily.length <= 14 || idx === 0 || idx === daily.length - 1 || idx % 3 === 0;
                  return (
                    <div key={d.date} className="flex-1 text-center truncate">
                      {showLabel ? d.date.slice(5) : ""}
                    </div>
                  );
                })}
              </div>
            </div>
          )}
        </div>
      ) : (
        /* History Table */
        <div className="max-h-72 overflow-y-auto">
          {history.length === 0 ? (
            <div className="py-10 text-center text-xs text-muted-foreground">{t("dash.tokens.noData")}</div>
          ) : (
            <table className="w-full text-left border-collapse text-xs">
              <thead className="sticky top-0 bg-muted/70 backdrop-blur-xs border-b border-border font-mono text-[10px] uppercase text-muted-foreground">
                <tr>
                  <th className="px-4 py-2">Time</th>
                  <th className="px-3 py-2">Task / Agent</th>
                  <th className="px-3 py-2">Model</th>
                  <th className="px-3 py-2 text-right text-violet-700 dark:text-violet-300">
                    {t("dash.tokens.cacheHit")}
                  </th>
                  <th className="px-3 py-2 text-right">{t("dash.tokens.cacheMiss")}</th>
                  <th className="px-3 py-2 text-right text-amber-600 dark:text-amber-400">
                    {t("dash.tokens.output")}
                  </th>
                  <th className="px-4 py-2 text-right">Total</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border font-mono text-[11px]">
                {history.map((rec) => (
                  <tr key={rec.id} className="hover:bg-muted/35">
                    <td className="px-4 py-2 text-muted-foreground whitespace-nowrap">
                      {formatDateTime(rec.created_at)}
                    </td>
                    <td className="px-3 py-2 whitespace-nowrap">
                      {rec.task_id ? (
                        <Link href={`/tasks/detail?id=${rec.task_id}`} className="text-primary hover:underline mr-1.5">
                          #{rec.task_id}
                        </Link>
                      ) : (
                        <span className="text-muted-foreground mr-1.5">global</span>
                      )}
                      <span className="rounded bg-muted px-1.5 py-0.5 text-[10px]">{rec.worker || "agent"}</span>
                    </td>
                    <td className="px-3 py-2 max-w-[160px] truncate text-muted-foreground" title={rec.model}>
                      {rec.model || "-"}
                    </td>
                    <td className="px-3 py-2 text-right tabular-nums text-violet-700 dark:text-violet-300">
                      {formatExact(rec.cache_hit_tokens)}
                    </td>
                    <td className="px-3 py-2 text-right tabular-nums text-muted-foreground">
                      {formatExact(rec.cache_miss_tokens)}
                    </td>
                    <td className="px-3 py-2 text-right tabular-nums text-amber-600 dark:text-amber-400">
                      {formatExact(rec.output_tokens)}
                    </td>
                    <td className="px-4 py-2 text-right font-semibold tabular-nums">
                      {formatExact(rec.total_tokens)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
    </section>
  );
}
