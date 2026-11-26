"use client";

import React, { Suspense } from "react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Loader2 } from "lucide-react";
import { TaskWorkbench } from "@/components/task-workbench";
import { useI18n } from "@/lib/i18n";

function TaskDetailContent() {
  const searchParams = useSearchParams();
  const { t } = useI18n();
  const taskId = searchParams.get("id")?.trim() ?? "";

  if (!taskId) {
    return (
      <div className="flex min-h-[calc(100vh-3rem)] flex-col items-center justify-center gap-3 bg-background px-4 text-center">
        <p className="font-mono text-sm text-muted-foreground">{t("wb.missingTaskId")}</p>
        <Link
          href="/"
          className="rounded-md border border-border bg-card px-3 py-1.5 font-mono text-xs text-foreground hover:bg-accent"
        >
          {t("wb.backHome")}
        </Link>
      </div>
    );
  }

  return <TaskWorkbench taskId={taskId} />;
}

export default function TaskDetailPage() {
  return (
    <Suspense
      fallback={
        <div className="flex min-h-[calc(100vh-3rem)] items-center justify-center bg-background font-mono text-xs text-muted-foreground">
          <Loader2 className="mr-2 h-4 w-4 animate-spin text-primary" />
          Loading...
        </div>
      }
    >
      <TaskDetailContent />
    </Suspense>
  );
}
