"use client";

import React, { useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { Activity, FileUp, Loader2, Plus, Upload } from "lucide-react";
import { createTask } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import { useI18n } from "@/lib/i18n";

export function CreateTaskCard({
  onCreated,
  compact = false,
}: {
  onCreated?: () => void | Promise<void>;
  compact?: boolean;
}) {
  const router = useRouter();
  const { t } = useI18n();
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const [title, setTitle] = useState("");
  const [goal, setGoal] = useState("");
  const [constraints, setConstraints] = useState("");
  const [autoStart, setAutoStart] = useState(true);
  const [sampleFile, setSampleFile] = useState<File | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!title.trim() || !goal.trim()) {
      setSubmitError(t("tasks.form.requiredErr"));
      return;
    }
    setSubmitting(true);
    setSubmitError(null);
    try {
      const res = await createTask({
        title: title.trim(),
        goal: goal.trim(),
        constraints: constraints.trim() || undefined,
        auto_start: autoStart,
        sampleFile,
      });
      setTitle("");
      setGoal("");
      setConstraints("");
      setSampleFile(null);
      if (fileInputRef.current) {
        fileInputRef.current.value = "";
      }
      if (onCreated) {
        await onCreated();
      }
      if (res.task?.id) {
        router.push(`/tasks/detail?id=${res.task.id}`);
      }
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : "Failed to create task");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <section className="rounded-xl border border-border bg-card text-card-foreground p-5 shadow-xs">
      <div className="mb-4 flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <div className="flex h-7 w-7 items-center justify-center rounded-md border border-border bg-primary/10 text-primary">
            <Plus className="h-4 w-4" />
          </div>
          <div>
            <h2 className="text-sm font-semibold">{compact ? t("dash.quickCreate.title") : t("tasks.newTask")}</h2>
            {compact && <p className="text-xs text-muted-foreground">{t("dash.quickCreate.subtitle")}</p>}
          </div>
        </div>
        <span className="font-mono text-[11px] text-muted-foreground">POST /api/tasks</span>
      </div>

      <form onSubmit={handleSubmit} className="space-y-3.5">
        <div>
          <label htmlFor="task-title" className="mb-1.5 block text-xs font-medium text-foreground">
            {t("tasks.form.title")} <span className="text-rose-500">*</span>
          </label>
          <input
            id="task-title"
            type="text"
            required
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            placeholder={t("tasks.form.titlePlaceholder")}
            className="w-full rounded-md border border-input bg-background px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
          />
        </div>

        <div>
          <label htmlFor="task-goal" className="mb-1.5 block text-xs font-medium text-foreground">
            {t("tasks.form.goal")} <span className="text-rose-500">*</span>
          </label>
          <textarea
            id="task-goal"
            required
            rows={compact ? 2 : 3}
            value={goal}
            onChange={(e) => setGoal(e.target.value)}
            placeholder={t("tasks.form.goalPlaceholder")}
            className="w-full rounded-md border border-input bg-background px-3 py-2 text-sm text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
          />
        </div>

        {!compact && (
          <div>
            <label htmlFor="task-constraints" className="mb-1.5 block text-xs font-medium text-foreground">
              {t("tasks.form.constraints")} <span className="text-muted-foreground">({t("common.optional")})</span>
            </label>
            <textarea
              id="task-constraints"
              rows={2}
              value={constraints}
              onChange={(e) => setConstraints(e.target.value)}
              placeholder={t("tasks.form.constraintsPlaceholder")}
              className="w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs text-foreground placeholder:text-muted-foreground focus:border-ring focus:outline-none"
            />
          </div>
        )}

        <div>
          <label htmlFor="task-sample" className="mb-1.5 block text-xs font-medium text-foreground">
            {t("tasks.form.sample")}
          </label>
          <div className="flex items-center gap-3 rounded-md border border-dashed border-border bg-muted/30 p-2.5">
            <input
              ref={fileInputRef}
              id="task-sample"
              type="file"
              onChange={(e) => setSampleFile(e.target.files?.[0] ?? null)}
              className="hidden"
            />
            <button
              type="button"
              onClick={() => fileInputRef.current?.click()}
              className="inline-flex items-center gap-1.5 rounded-md border border-border bg-background px-3 py-1.5 text-xs font-medium text-foreground hover:bg-accent transition-colors cursor-pointer shrink-0"
            >
              <Upload className="h-3.5 w-3.5" />
              {t("tasks.form.chooseFile")}
            </button>
            <div className="min-w-0 flex-1 font-mono text-xs">
              {sampleFile ? (
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate text-sky-600 dark:text-sky-400 flex items-center gap-1.5">
                    <FileUp className="h-3.5 w-3.5 shrink-0" />
                    {sampleFile.name}
                  </span>
                  <span className="text-muted-foreground shrink-0">{formatBytes(sampleFile.size)}</span>
                </div>
              ) : (
                <span className="text-muted-foreground">{t("tasks.form.noFile")}</span>
              )}
            </div>
          </div>
        </div>

        <label className="flex items-center gap-2 text-xs text-muted-foreground select-none cursor-pointer">
          <input
            type="checkbox"
            checked={autoStart}
            onChange={(e) => setAutoStart(e.target.checked)}
            className="h-4 w-4 rounded border-input accent-primary"
          />
          <span>{t("tasks.form.autoStart")}</span>
        </label>

        {submitError && (
          <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-3 py-2 font-mono text-xs text-rose-700 dark:text-rose-300">
            {submitError}
          </div>
        )}

        <button
          type="submit"
          disabled={submitting}
          className="flex w-full items-center justify-center gap-2 rounded-md bg-primary px-4 py-2 text-xs font-semibold text-primary-foreground hover:opacity-90 disabled:opacity-50 disabled:cursor-not-allowed transition-opacity cursor-pointer"
        >
          {submitting ? (
            <>
              <Loader2 className="h-4 w-4 animate-spin" />
              {t("tasks.form.submitting")}
            </>
          ) : (
            <>
              <Activity className="h-4 w-4" />
              {t("tasks.form.submit")}
            </>
          )}
        </button>
      </form>
    </section>
  );
}
