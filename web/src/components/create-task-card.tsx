"use client";

import React, { useRef, useState } from "react";
import { useRouter } from "next/navigation";
import { Activity, FileUp, Loader2, Plus, Upload, X } from "lucide-react";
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
  const [sampleFiles, setSampleFiles] = useState<File[]>([]);
  const [dragOver, setDragOver] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  const appendFiles = (incoming: FileList | File[] | null) => {
    if (!incoming || incoming.length === 0) return;
    const arr = Array.from(incoming);
    setSampleFiles((prev) => {
      const seen = new Set(prev.map((f) => `${f.name}:${f.size}:${f.lastModified}`));
      const next = [...prev];
      for (const f of arr) {
        const key = `${f.name}:${f.size}:${f.lastModified}`;
        if (!seen.has(key)) {
          seen.add(key);
          next.push(f);
        }
      }
      return next;
    });
  };

  const removeFileAt = (idx: number) => {
    setSampleFiles((prev) => prev.filter((_, i) => i !== idx));
  };

  const clearFiles = () => {
    setSampleFiles([]);
    if (fileInputRef.current) {
      fileInputRef.current.value = "";
    }
  };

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
        sampleFiles,
      });
      setTitle("");
      setGoal("");
      setConstraints("");
      setSampleFiles([]);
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
          <div className="mb-1.5 flex items-center justify-between gap-2">
            <label htmlFor="task-sample" className="block text-xs font-medium text-foreground">
              {t("tasks.form.sample")}
            </label>
            {sampleFiles.length > 0 && (
              <button
                type="button"
                onClick={clearFiles}
                className="font-mono text-[11px] text-muted-foreground hover:text-rose-600 dark:hover:text-rose-400 cursor-pointer"
              >
                {t("tasks.form.clearFiles")} ({sampleFiles.length})
              </button>
            )}
          </div>
          <div
            onDragOver={(e) => {
              e.preventDefault();
              setDragOver(true);
            }}
            onDragLeave={(e) => {
              e.preventDefault();
              setDragOver(false);
            }}
            onDrop={(e) => {
              e.preventDefault();
              setDragOver(false);
              appendFiles(e.dataTransfer.files);
            }}
            className={`rounded-lg border-2 border-dashed p-3 transition-colors space-y-2.5 ${
              dragOver
                ? "border-primary bg-primary/10"
                : "border-border bg-muted/25 hover:border-ring/60"
            }`}
          >
            <input
              ref={fileInputRef}
              id="task-sample"
              type="file"
              multiple
              onChange={(e) => {
                appendFiles(e.target.files);
                e.target.value = "";
              }}
              className="hidden"
            />
            <div className="flex flex-wrap items-center gap-3">
              <button
                type="button"
                onClick={() => fileInputRef.current?.click()}
                className="inline-flex items-center gap-1.5 rounded-md border border-border bg-background px-3 py-1.5 text-xs font-medium text-foreground hover:bg-accent transition-colors cursor-pointer shrink-0"
              >
                <Upload className="h-3.5 w-3.5" />
                {t("tasks.form.chooseFile")}
              </button>
              <span className="min-w-0 flex-1 text-[11px] leading-relaxed text-muted-foreground">
                {t("tasks.form.dropHint")}
              </span>
            </div>

            {sampleFiles.length > 0 && (
              <div className="flex flex-wrap gap-1.5 pt-1 border-t border-border/60">
                {sampleFiles.map((file, idx) => (
                  <span
                    key={`${file.name}-${file.size}-${file.lastModified}`}
                    className="inline-flex max-w-full items-center gap-1.5 rounded-md border border-teal-500/35 bg-background px-2 py-1 font-mono text-[11px] text-foreground"
                  >
                    <FileUp className="h-3 w-3 shrink-0 text-teal-600 dark:text-teal-400" />
                    <span className="max-w-[180px] truncate" title={file.name}>
                      {file.name}
                    </span>
                    <span className="shrink-0 text-[10px] text-muted-foreground">{formatBytes(file.size)}</span>
                    <button
                      type="button"
                      onClick={() => removeFileAt(idx)}
                      title="移除文件"
                      className="ml-0.5 inline-flex h-4 w-4 shrink-0 items-center justify-center rounded text-muted-foreground hover:bg-rose-500/15 hover:text-rose-600 dark:hover:text-rose-400 cursor-pointer"
                    >
                      <X className="h-3 w-3" />
                    </button>
                  </span>
                ))}
              </div>
            )}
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
