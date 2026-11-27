import type {
  Activity,
  AppSettings,
  BuildArtifact,
  ClaudeCodeStatus,
  CommanderMessage,
  CoverageStats,
  DepsReport,
  EnvInfo,
  GraphOverview,
  HealthResponse,
  InterceptAudit,
  InterceptPending,
  InterceptRule,
  LLMProfile,
  MCPServer,
  RepairDepResult,
  Sample,
  SymbolItem,
  Task,
  TestClaudeCodeResult,
  TestLLMProfileResult,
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

export async function getEnv(): Promise<EnvInfo> {
  return requestJson<EnvInfo>("/api/env");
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
}

export async function createTask(payload: CreateTaskPayload): Promise<{ task: Task; sample?: Sample }> {
  if (payload.sampleFile) {
    const form = new FormData();
    form.set("title", payload.title);
    form.set("goal", payload.goal);
    if (payload.constraints && payload.constraints.trim()) {
      form.set("constraints", payload.constraints.trim());
    }
    form.set("auto_start", payload.auto_start === false ? "false" : "true");
    form.set("sample", payload.sampleFile);

    return requestJson<{ task: Task; sample?: Sample }>("/api/tasks", {
      method: "POST",
      body: form,
    });
  }

  return requestJson<{ task: Task; sample?: Sample }>("/api/tasks", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      title: payload.title,
      goal: payload.goal,
      constraints: payload.constraints?.trim() || undefined,
      auto_start: payload.auto_start !== false,
    }),
  });
}

export async function getTask(taskId: number | string): Promise<Task> {
  const data = await requestJson<{ task: Task }>(`/api/tasks/${taskId}`);
  return data.task;
}

export async function deleteTask(taskId: number | string): Promise<{ ok: boolean; deleted_id: number }> {
  return requestJson<{ ok: boolean; deleted_id: number }>(`/api/tasks/${taskId}`, {
    method: "DELETE",
  });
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
  return requestJson<{ ok: boolean; status: string }>(`/api/tasks/${taskId}/control`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ action }),
  });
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
): Promise<{ items: Activity[]; cursor: number }> {
  const data = await requestJson<{ items: Activity[] | null; cursor: number }>(
    `/api/tasks/${taskId}/activity/history?limit=${limit}`,
  );
  return {
    items: data.items ?? [],
    cursor: data.cursor ?? 0,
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
  const data = await requestJson<{ items: InterceptPending[] | null }>(`/api/tasks/${taskId}/intercept/pending`);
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
  return requestJson<{ server: MCPServer; probe_error?: string }>("/api/mcp/servers", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
}

export async function deleteMCPServer(serverId: number): Promise<{ ok: boolean }> {
  return requestJson<{ ok: boolean }>(`/api/mcp/servers/${serverId}`, {
    method: "DELETE",
  });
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
  return data.profile;
}

export async function deleteLLMProfile(id: number): Promise<{ ok: boolean }> {
  return requestJson<{ ok: boolean }>(`/api/llm/profiles/${id}`, {
    method: "DELETE",
  });
}

export async function activateLLMProfile(id: number): Promise<LLMProfile> {
  const data = await requestJson<{ profile: LLMProfile }>(`/api/llm/profiles/${id}/activate`, {
    method: "POST",
  });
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
  return data.settings;
}

export async function getSystemDeps(): Promise<DepsReport> {
  return requestJson<DepsReport>("/api/system/deps");
}

export async function repairSystemDep(id: string): Promise<RepairDepResult> {
  return requestJson<RepairDepResult>("/api/system/deps/repair", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ id }),
  });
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
): Promise<{ messages: CommanderMessage[]; busy: boolean }> {
  const qs = taskId && Number(taskId) > 0 ? `?task_id=${Number(taskId)}` : "";
  const data = await requestJson<{ messages: CommanderMessage[] | null; busy?: boolean }>(
    `/api/claude-code/messages${qs}`,
  );
  return {
    messages: data.messages ?? [],
    busy: Boolean(data.busy),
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

export async function clearClaudeCodeMessages(taskId?: number | string): Promise<{ ok: boolean }> {
  const qs = taskId && Number(taskId) > 0 ? `?task_id=${Number(taskId)}` : "";
  return requestJson<{ ok: boolean }>(`/api/claude-code/messages${qs}`, {
    method: "DELETE",
  });
}
