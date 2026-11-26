"use client";

import React, { Suspense } from "react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { ReportWorkbench } from "@/components/report-workbench";
import { useI18n } from "@/lib/i18n";

function TaskReportContent() {
  const searchParams = useSearchParams();
  const id = searchParams.get("id")?.trim() || "";
  const { t } = useI18n();

  if (!id) {
    return (
      <div className="flex min-h-[calc(100vh-3rem)] flex-col items-center justify-center gap-4 bg-background px-4 text-center">
        <p className="font-mono text-sm text-muted-foreground">{t("wb.missingTaskId")}</p>
        <Link
          href="/tasks"
          className="rounded-md bg-primary px-4 py-2 font-mono text-xs font-semibold text-primary-foreground hover:opacity-90"
        >
          {t("nav.backToTasks")}
        </Link>
      </div>
    );
  }

  return <ReportWorkbench taskId={id} />;
}

export default function TaskReportPage() {
  return (
    <Suspense
      fallback={
        <div className="flex min-h-[calc(100vh-3rem)] items-center justify-center bg-background font-mono text-xs text-muted-foreground">
          Loading Report...
        </div>
      }
    >
      <TaskReportContent />
    </Suspense>
  );
}
