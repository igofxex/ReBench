"use client";

import React from "react";
import { useI18n, type TranslationKey } from "@/lib/i18n";

const STATUS_STYLES: Record<string, string> = {
  running: "border-teal-500/35 bg-teal-50 text-teal-700 dark:bg-teal-500/15 dark:text-teal-300",
  open: "border-cyan-500/35 bg-cyan-50 text-cyan-700 dark:bg-cyan-500/15 dark:text-cyan-300",
  queued: "border-slate-300 bg-slate-50 text-slate-600 dark:border-slate-500/40 dark:bg-slate-500/10 dark:text-slate-300",
  paused: "border-amber-500/35 bg-amber-50 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300",
  pending: "border-amber-500/35 bg-amber-50 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300",
  done: "border-emerald-500/35 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300",
  met: "border-emerald-500/35 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300",
  confirmed: "border-emerald-500/35 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300",
  approved: "border-emerald-500/35 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300",
  allow: "border-emerald-500/35 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300",
  active: "border-teal-500/35 bg-teal-50 text-teal-700 dark:bg-teal-500/15 dark:text-teal-300",
  consumed: "border-border bg-muted text-muted-foreground",
  origin: "border-cyan-500/35 bg-cyan-50 text-cyan-700 dark:bg-cyan-500/15 dark:text-cyan-300",
  failed: "border-rose-500/35 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300",
  denied: "border-rose-500/35 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300",
  deny: "border-rose-500/35 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300",
  abandoned: "border-rose-500/35 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300",
  dismissed: "border-border bg-muted text-muted-foreground",
  blocked: "border-orange-500/35 bg-orange-50 text-orange-700 dark:bg-orange-500/15 dark:text-orange-300",
  exhausted: "border-violet-500/35 bg-violet-50 text-violet-700 dark:bg-violet-500/15 dark:text-violet-300",
  stopped: "border-border bg-muted text-muted-foreground",
  deleted: "border-border bg-muted/60 text-muted-foreground",
  timeout: "border-orange-500/35 bg-orange-50 text-orange-700 dark:bg-orange-500/15 dark:text-orange-300",
  ask: "border-amber-500/35 bg-amber-50 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300",
};

const STATUS_KEYS: Record<string, TranslationKey> = {
  queued: "status.queued",
  running: "status.running",
  paused: "status.paused",
  done: "status.done",
  failed: "status.failed",
  timeout: "status.timeout",
  open: "status.open",
  pending: "status.pending",
  approved: "status.approved",
  denied: "status.denied",
  allow: "status.allow",
  deny: "status.deny",
  ask: "status.ask",
  met: "status.met",
  confirmed: "status.confirmed",
  active: "status.active",
  consumed: "status.consumed",
  origin: "status.origin",
  abandoned: "status.abandoned",
  dismissed: "status.dismissed",
  blocked: "status.blocked",
  exhausted: "status.exhausted",
  stopped: "status.stopped",
  deleted: "status.deleted",
};

export function StatusBadge({
  status,
  pulse = false,
  className = "",
}: {
  status: string;
  pulse?: boolean;
  className?: string;
}) {
  const { t } = useI18n();
  const key = status.toLowerCase();
  const style = STATUS_STYLES[key] ?? "border-border bg-muted text-muted-foreground";
  const label = STATUS_KEYS[key] ? t(STATUS_KEYS[key]) : status;

  return (
    <span
      className={`inline-flex items-center gap-1.5 rounded border px-2 py-0.5 font-mono text-[11px] font-medium uppercase tracking-wider ${style} ${className}`}
    >
      {(pulse || key === "running" || key === "pending") && (
        <span
          className={`h-1.5 w-1.5 rounded-full ${
            key === "pending" ? "bg-amber-500 animate-pulse" : "bg-sky-500 animate-pulse"
          }`}
        />
      )}
      {label}
    </span>
  );
}
