import { invalidateCache } from "./cache";
import type {
  Activity,
  AppSettings,
  AutoCompleteDepsReport,
  BuildArtifact,
  ClaudeCodeStatus,
  CommanderMessage,
  CoverageStats,
  DBInspectReport,
  DBMigrateReport,
  DeliverableFile,
  DepsReport,
  EnvInfo,
  GraphOverview,
  HealthResponse,
  InterceptAudit,
  InterceptPending,
  InterceptRule,
  LLMProfile,
  LiveChatSnapshot,
  MCPServer,
  RepairDepResult,
  Sample,
  SymbolItem,
  Task,
  TaskDeliverablesResponse,
  TestClaudeCodeResult,
  TestLLMProfileResult,
  TokenUsageStats,
  UpsertInterceptRulePayload,
  UpsertLLMProfilePayload,
  UpsertMCPServerPayload,
} from "./types";

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

async function requestJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    ...init,
    cache: "no-store",
  });
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = { error: text };
    }
  }
  if (!res.ok) {
    const errObj = data as { error?: string; message?: string } | null;
    const msg = errObj?.error || errObj?.message || `HTTP ${res.status} ${res.statusText}`;
    throw new ApiError(msg, res.status);
  }
  return data as T;
}

export async function getHealth(): Promise<HealthResponse> {
  return requestJson<HealthResponse>("/api/health");
}

export async function getEnv(refresh = false): Promise<EnvInfo> {
  return requestJson<EnvInfo>(refresh ? "/api/env?refresh=1" : "/api/env");
}

export async function getTokenUsageStats(days = 14): Promise<TokenUsageStats> {
  return requestJson<TokenUsageStats>(`/api/stats/tokens?days=${days}`);
}

export async function listTasks(): Promise<Task[]> {
  const data = await requestJson<{ tasks: Task[] | null }>("/api/tasks");
  return data.tasks ?? [];
}

export interface CreateTaskPayload {
  title: string;
  goal: string;
  constraints?: string;
  auto_start?: boolean;
  sampleFile?: File | null;
  sampleFiles?: File[];
}

export async function createTask(payload: CreateTaskPayload): Promise<{ task: Task; sample?: Sample; samples?: Sample[] }> {
  const files: File[] =
    payload.sampleFiles && payload.sampleFiles.length > 0
      ? payload.sampleFiles
      : payload.sampleFile
        ? [payload.sampleFile]
        : [];

  if (files.length > 0) {
    const form = new FormData();
    form.set("title", payload.title);
    form.set("goal", payload.goal);
    if (payload.constraints && payload.constraints.trim()) {
      form.set("constraints", payload.constraints.trim());
    }
    form.set("auto_start", payload.auto_start === false ? "false" : "true");
    for (const file of files) {
      form.append("samples", file);
    }

    const res = await requestJson<{ task: Task; sample?: Sample; samples?: Sample[] }>("/api/tasks", {
      method: "POST",
      body: form,
    });
    invalidateCache("dash_tasks");
    return res;
  }

  const res = await requestJson<{ task: Task; sample?: Sample; samples?: Sample[] }>("/api/tasks", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      title: payload.title,
      goal: payload.goal,
      constraints: payload.constraints?.trim() || undefined,
      auto_start: payload.auto_start !== false,
    }),
  });
  invalidateCache("dash_tasks");
  return res;
}

export async function uploadTaskSamples(
  taskId: number | string,
  files: File[],
): Promise<{ samples: Sample[]; count: number }> {
  const form = new FormData();
  for (const file of files) {
    form.append("samples", file);
  }
  const res = await requestJson<{ samples: Sample[] | null; count?: number }>(`/api/tasks/${taskId}/samples`, {
    method: "POST",
    body: form,
  });
  invalidateCache(`wb_${taskId}_graph`);
  invalidateCache(`wb_${taskId}_task`);
  const samples = res.samples ?? [];
  return { samples, count: res.count ?? samples.length };
}

export async function listTaskDeliverables(taskId: number | string): Promise<TaskDeliverablesResponse> {
  const data = await requestJson<{
    deliverables?: DeliverableFile[] | null;
    shared?: DeliverableFile[] | null;
    unpacked?: DeliverableFile[] | null;
    dir?: string;
  }>(`/api/tasks/${taskId}/deliverables`);
  return {
    deliverables: data.deliverables ?? [],
    shared: data.shared ?? [],
    unpacked: data.unpacked ?? [],
    dir: data.dir,
  };
}

export function getDeliverableFileUrl(
  taskId: number | string,
  path: string,
  scope: "deliverables" | "shared" | "unpacked" = "deliverables",
  download = false,
): string {
  const params = new URLSearchParams({
    path,
    scope,
    download: download ? "1" : "0",
  });
  return `/api/tasks/${taskId}/deliverables/file?${params.toString()}`;
}

export async function fetchDeliverableText(
  taskId: number | string,
  path: string,
  scope: "deliverables" | "shared" | "unpacked" = "deliverables",
): Promise<string> {
  const url = getDeliverableFileUrl(taskId, path, scope, false);
  const res = await fetch(url, { cache: "no-store" });
  const text = await res.text();
  if (!res.ok) {
    throw new ApiError(text || `HTTP ${res.status} ${res.statusText}`, res.status);
  }
  return text;
}

export function getDeliverablesZipUrl(taskId: number | string): string {
  return `/api/tasks/${taskId}/deliverables/zip`;
}

export async function getTask(taskId: number | string): Promise<Task> {
  const data = await requestJson<{ task: Task }>(`/api/tasks/${taskId}`);
  return data.task;
}

export async function deleteTask(taskId: number | string): Promise<{ ok: boolean; deleted_id: number }> {
  const res = await requestJson<{ ok: boolean; deleted_id: number }>(`/api/tasks/${taskId}`, {
    method: "DELETE",
  });
  invalidateCache("dash_tasks");
  invalidateCache(`wb_${taskId}`);
  return res;
}

export async function getTaskChatHistory(
  taskId: number | string,
): Promise<{ id: number; role: "user" | "assistant"; content: string; created_at: string }[]> {
  const data = await requestJson<{
    messages: { id: number; role: "user" | "assistant"; content: string; created_at: string }[] | null;
  }>(`/api/tasks/${taskId}/chat`);
  return data.messages ?? [];
}

export async function getTaskReport(taskId: number | string): Promise<import("./types").TaskReportResponse> {
  return requestJson<import("./types").TaskReportResponse>(`/api/tasks/${taskId}/report`);
}

export async function generateTaskReport(
  taskId: number | string,
  focus?: string,
): Promise<{ ok: boolean; markdown: string }> {
  return requestJson<{ ok: boolean; markdown: string }>(`/api/tasks/${taskId}/report/generate`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ focus: focus ?? "" }),
  });
}

export async function controlTask(
  taskId: number | string,
  action: "start" | "pause" | "resume",
): Promise<{ ok: boolean; status: string }> {
  const res = await requestJson<{ ok: boolean; status: string }>(`/api/tasks/${taskId}/control`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ action }),
  });
  invalidateCache("dash_tasks");
  invalidateCache(`wb_${taskId}`);
  return res;
}

export async function getTaskGraph(taskId: number | string): Promise<GraphOverview> {
  return requestJson<GraphOverview>(`/api/tasks/${taskId}/graph`);
}

export async function getTaskSymbols(
  taskId: number | string,
  opts?: { kind?: string; q?: string },
): Promise<{ symbols: SymbolItem[]; total: number; coverage: CoverageStats | null }> {
  const params = new URLSearchParams();
  if (opts?.kind) params.set("kind", opts.kind);
  if (opts?.q) params.set("q", opts.q);
  const qs = params.toString();
  const data = await requestJson<{
    symbols: SymbolItem[] | null;
    total: number;
    coverage: CoverageStats | null;
  }>(`/api/tasks/${taskId}/symbols${qs ? `?${qs}` : ""}`);
  return {
    symbols: data.symbols ?? [],
    total: data.total ?? 0,
    coverage: data.coverage ?? null,
  };
}

export async function getTaskArtifacts(taskId: number | string): Promise<BuildArtifact[]> {
  const data = await requestJson<{ artifacts: BuildArtifact[] | null }>(`/api/tasks/${taskId}/artifacts`);
  return data.artifacts ?? [];
}

export async function getActivityHistory(
  taskId: number | string,
  limit = 200,
  opts?: { tail?: boolean; before?: number },
): Promise<{ items: Activity[]; cursor: number; has_more?: boolean; oldest_id?: number }> {
  const params = new URLSearchParams({ limit: String(limit) });
  if (opts?.tail) params.set("tail", "1");
  if (opts?.before && opts.before > 0) params.set("before", String(opts.before));
  const data = await requestJson<{
    items: Activity[] | null;
    cursor: number;
    has_more?: boolean;
    oldest_id?: number;
  }>(`/api/tasks/${taskId}/activity/history?${params.toString()}`);
  return {
    items: data.items ?? [],
    cursor: data.cursor ?? 0,
    has_more: Boolean(data.has_more),
    oldest_id: data.oldest_id ?? 0,
  };
}

export async function sendTaskChat(taskId: number | string, message: string): Promise<{ reply: string }> {
  return requestJson<{ reply: string }>(`/api/tasks/${taskId}/chat`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ message }),
  });
}

export async function steerTaskIntent(
  taskId: number | string,
  intentId: number,
  message: string,
): Promise<{ ok: boolean }> {
  return requestJson<{ ok: boolean }>(`/api/tasks/${taskId}/steer`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ intent_id: intentId, message }),
  });
}

export async function listInterceptPending(taskId: number | string): Promise<InterceptPending[]> {
  const tid = Number(taskId);
  if (!tid || tid <= 0) {
    return listGlobalInterceptPending(0, "pending");
  }
  const data = await requestJson<{ items: InterceptPending[] | null }>(`/api/tasks/${taskId}/intercept/pending`);
  return data.items ?? [];
}

export async function listGlobalInterceptPending(
  taskId = -1,
  status = "pending",
): Promise<InterceptPending[]> {
  const params = new URLSearchParams();
  if (taskId >= 0) params.set("task_id", String(taskId));
  if (status) params.set("status", status);
  const qs = params.toString();
  const data = await requestJson<{ items: InterceptPending[] | null }>(
    `/api/intercept/pending${qs ? `?${qs}` : ""}`,
  );
  return data.items ?? [];
}

export async function decideInterceptPending(
  pendingId: number,
  action: "approve" | "deny",
  decidedBy = "operator",
): Promise<{ ok: boolean; item: InterceptPending }> {
  return requestJson<{ ok: boolean; item: InterceptPending }>(`/api/intercept/pending/${pendingId}/decide`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ action, decided_by: decidedBy }),
  });
}

export async function listInterceptAudit(taskId: number | string): Promise<InterceptAudit[]> {
  const data = await requestJson<{ items: InterceptAudit[] | null }>(`/api/tasks/${taskId}/intercept/audit`);
  return data.items ?? [];
}

export async function listInterceptRules(): Promise<InterceptRule[]> {
  const data = await requestJson<{ rules: InterceptRule[] | null }>("/api/intercept/rules");
  return data.rules ?? [];
}

export async function upsertInterceptRule(payload: UpsertInterceptRulePayload): Promise<InterceptRule> {
  const data = await requestJson<{ rule: InterceptRule }>("/api/intercept/rules", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  return data.rule;
}

export async function deleteInterceptRule(id: number): Promise<{ ok: boolean }> {
  return requestJson<{ ok: boolean }>(`/api/intercept/rules/${id}`, {
    method: "DELETE",
  });
}

export async function listMCPServers(): Promise<MCPServer[]> {
  const data = await requestJson<{ servers: MCPServer[] | null }>("/api/mcp/servers");
  return data.servers ?? [];
}

export async function upsertMCPServer(
  payload: UpsertMCPServerPayload,
): Promise<{ server: MCPServer; probe_error?: string }> {
  const res = await requestJson<{ server: MCPServer; probe_error?: string }>("/api/mcp/servers", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  invalidateCache("dash_mcp");
  return res;
}

export async function deleteMCPServer(serverId: number): Promise<{ ok: boolean }> {
  const res = await requestJson<{ ok: boolean }>(`/api/mcp/servers/${serverId}`, {
    method: "DELETE",
  });
  invalidateCache("dash_mcp");
  return res;
}

export async function probeMCPServer(serverId: number): Promise<{ ok: boolean; server: MCPServer; error?: string }> {
  return requestJson<{ ok: boolean; server: MCPServer; error?: string }>(`/api/mcp/servers/${serverId}/probe`, {
    method: "POST",
  });
}

export async function probeAllMCPServers(): Promise<MCPServer[]> {
  const data = await requestJson<{ servers: MCPServer[] | null }>("/api/mcp/servers/probe-all", {
    method: "POST",
  });
  return data.servers ?? [];
}

export async function listLLMProfiles(): Promise<{ profiles: LLMProfile[]; active_id: number }> {
  const data = await requestJson<{ profiles: LLMProfile[] | null; active_id: number }>("/api/llm/profiles");
  return {
    profiles: data.profiles ?? [],
    active_id: data.active_id ?? 0,
  };
}

export async function upsertLLMProfile(payload: UpsertLLMProfilePayload): Promise<LLMProfile> {
  const data = await requestJson<{ profile: LLMProfile }>("/api/llm/profiles", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  invalidateCache("shell_llm");
  return data.profile;
}

export async function deleteLLMProfile(id: number): Promise<{ ok: boolean }> {
  const res = await requestJson<{ ok: boolean }>(`/api/llm/profiles/${id}`, {
    method: "DELETE",
  });
  invalidateCache("shell_llm");
  return res;
}

export async function activateLLMProfile(id: number): Promise<LLMProfile> {
  const data = await requestJson<{ profile: LLMProfile }>(`/api/llm/profiles/${id}/activate`, {
    method: "POST",
  });
  invalidateCache("shell_llm");
  return data.profile;
}

export async function testLLMProfile(id: number): Promise<TestLLMProfileResult> {
  return requestJson<TestLLMProfileResult>(`/api/llm/profiles/${id}/test`, {
    method: "POST",
  });
}

export async function getSettings(): Promise<AppSettings> {
  const data = await requestJson<{ settings: AppSettings }>("/api/settings");
  return data.settings;
}

export async function updateSettings(settings: AppSettings): Promise<AppSettings> {
  const data = await requestJson<{ settings: AppSettings }>("/api/settings", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  });
  invalidateCache("settings");
  return data.settings;
}

export async function getSystemDeps(): Promise<DepsReport> {
  return requestJson<DepsReport>("/api/system/deps");
}

export async function repairSystemDep(id: string): Promise<RepairDepResult> {
  const res = await requestJson<RepairDepResult>("/api/system/deps/repair", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ id }),
  });
  invalidateCache("env");
  invalidateCache("deps");
  invalidateCache("shell_deps");
  return res;
}

export async function repairAllSystemDeps(includeDockerImage = true): Promise<AutoCompleteDepsReport> {
  const res = await requestJson<AutoCompleteDepsReport>("/api/system/deps/repair-all", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ include_docker_image: includeDockerImage }),
  });
  invalidateCache("env");
  invalidateCache("deps");
  invalidateCache("shell_deps");
  return res;
}

export async function getClaudeCodeStatus(): Promise<ClaudeCodeStatus> {
  return requestJson<ClaudeCodeStatus>("/api/claude-code/status");
}

export async function testClaudeCodeConnection(): Promise<TestClaudeCodeResult> {
  return requestJson<TestClaudeCodeResult>("/api/claude-code/test", {
    method: "POST",
  });
}

export async function getClaudeCodeThread(
  taskId?: number | string,
): Promise<{ messages: CommanderMessage[]; busy: boolean; live?: LiveChatSnapshot | null }> {
  const qs = taskId && Number(taskId) > 0 ? `?task_id=${Number(taskId)}` : "";
  const data = await requestJson<{
    messages: CommanderMessage[] | null;
    busy?: boolean;
    live?: LiveChatSnapshot | null;
  }>(`/api/claude-code/messages${qs}`);
  return {
    messages: data.messages ?? [],
    busy: Boolean(data.busy),
    live: data.live ?? null,
  };
}

export async function getClaudeCodeMessages(taskId?: number | string): Promise<CommanderMessage[]> {
  const res = await getClaudeCodeThread(taskId);
  return res.messages;
}

export async function sendClaudeCodeChat(
  message: string,
  taskId?: number | string,
): Promise<{ reply: string; messages?: CommanderMessage[] }> {
  return requestJson<{ reply: string; messages?: CommanderMessage[] }>("/api/claude-code/chat", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      task_id: taskId ? Number(taskId) : 0,
      message,
    }),
  });
}

export async function sendClaudeCodeChatAsync(
  message: string,
  taskId?: number | string,
): Promise<{ accepted?: boolean; busy?: boolean; messages?: CommanderMessage[]; reply?: string }> {
  return requestJson<{ accepted?: boolean; busy?: boolean; messages?: CommanderMessage[]; reply?: string }>(
    "/api/claude-code/chat",
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        task_id: taskId ? Number(taskId) : 0,
        message,
        async: true,
      }),
    },
  );
}

export async function cancelClaudeCodeChat(
  taskId?: number | string,
): Promise<{ ok: boolean; cancelled: boolean }> {
  return requestJson<{ ok: boolean; cancelled: boolean }>("/api/claude-code/cancel", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      task_id: taskId ? Number(taskId) : 0,
    }),
  });
}

export async function clearClaudeCodeMessages(taskId?: number | string): Promise<{ ok: boolean }> {
  const qs = taskId && Number(taskId) > 0 ? `?task_id=${Number(taskId)}` : "";
  return requestJson<{ ok: boolean }>(`/api/claude-code/messages${qs}`, {
    method: "DELETE",
  });
}

export async function getSystemDBStatus(): Promise<DBInspectReport> {
  return requestJson<DBInspectReport>("/api/system/db/status");
}

export async function inspectLegacyDB(sourceDSN: string): Promise<DBInspectReport> {
  return requestJson<DBInspectReport>("/api/system/db/inspect", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ source_dsn: sourceDSN }),
  });
}

export async function migrateLegacyDB(
  sourceDSN: string,
  mode: "replace" | "merge" = "replace",
  dryRun = false,
): Promise<DBMigrateReport> {
  const res = await requestJson<DBMigrateReport>("/api/system/db/migrate", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ source_dsn: sourceDSN, mode, dry_run: dryRun }),
  });
  if (!dryRun) {
    invalidateCache("dash_tasks");
    invalidateCache("dash_mcp");
    invalidateCache("shell_llm");
    invalidateCache("settings");
  }
  return res;
}
