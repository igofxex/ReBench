import type { CoverageStats, ToolStatusValue } from "./types";

export function formatBytes(bytes: number | undefined | null): string {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let val = bytes;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val >= 10 || idx === 0 ? Math.round(val) : val.toFixed(1)} ${units[idx]}`;
}

export function formatTime(iso: string | undefined | null): string {
  if (!iso) return "--:--:--";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString([], { hour12: false, hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

export function formatDateTime(iso: string | undefined | null): string {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${d.toLocaleDateString()} ${formatTime(iso)}`;
}

export function computeCoverage(cov: CoverageStats | null | undefined): {
  analyzed: number;
  total: number;
  percent: number;
} {
  if (!cov) return { analyzed: 0, total: 0, percent: 0 };
  const analyzed = cov.analyzed_functions ?? cov.analyzed_symbols ?? 0;
  const total = cov.total_functions ?? cov.total_symbols ?? 0;
  const rawPct = cov.percentage ?? cov.percent;
  const percent =
    typeof rawPct === "number" && !Number.isNaN(rawPct)
      ? Math.max(0, Math.min(100, Math.round(rawPct)))
      : total > 0
        ? Math.max(0, Math.min(100, Math.round((analyzed / total) * 100)))
        : 0;
  return { analyzed, total, percent };
}

export function parseToolStatus(val: ToolStatusValue | undefined): {
  available: boolean;
  label: string;
} {
  if (val === undefined || val === null) {
    return { available: false, label: "unavailable" };
  }
  if (typeof val === "boolean") {
    return { available: val, label: val ? "ready" : "missing" };
  }
  if (typeof val === "string") {
    const trimmed = val.trim();
    const lower = trimmed.toLowerCase();
    const missing = !trimmed || lower === "false" || lower === "missing" || lower === "unavailable" || lower === "not found";
    return { available: !missing, label: trimmed || "missing" };
  }
  const avail = val.available ?? val.installed ?? Boolean(val.version || val.path);
  const label = val.version || val.path || (avail ? "ready" : "missing");
  return { available: Boolean(avail), label };
}

export function extractNodeText(payload: Record<string, unknown> | undefined | null): {
  title: string;
  body: string;
  confidence?: string;
  evidence?: string;
} {
  if (!payload) return { title: "(empty)", body: "" };

  const str = (key: string): string => {
    const v = payload[key];
    return typeof v === "string" ? v.trim() : "";
  };

  const title =
    str("title") ||
    str("name") ||
    str("goal") ||
    str("intent") ||
    str("claim") ||
    str("statement") ||
    str("summary") ||
    str("text");

  const body =
    str("description") ||
    str("detail") ||
    str("body") ||
    str("rationale") ||
    (str("text") && str("text") !== title ? str("text") : "") ||
    (str("summary") && str("summary") !== title ? str("summary") : "");

  const rawConf = payload["confidence"];
  const confidence =
    typeof rawConf === "number"
      ? `${Math.round(rawConf <= 1 ? rawConf * 100 : rawConf)}%`
      : typeof rawConf === "string" && rawConf.trim()
        ? rawConf.trim()
        : undefined;

  const rawEvidence = payload["evidence"] ?? payload["source"] ?? payload["proof"];
  const evidence =
    typeof rawEvidence === "string"
      ? rawEvidence.trim()
      : Array.isArray(rawEvidence)
        ? rawEvidence.map((item) => (typeof item === "string" ? item : JSON.stringify(item))).join("; ")
        : rawEvidence
          ? JSON.stringify(rawEvidence)
          : undefined;

  if (!title && !body) {
    return { title: JSON.stringify(payload), body: "", confidence, evidence };
  }

  return { title: title || body, body: title ? body : "", confidence, evidence };
}

export function formatJson(val: unknown): string {
  if (typeof val === "string") {
    try {
      const parsed = JSON.parse(val);
      return JSON.stringify(parsed, null, 2);
    } catch {
      return val;
    }
  }
  try {
    return JSON.stringify(val ?? {}, null, 2);
  } catch {
    return String(val);
  }
}
