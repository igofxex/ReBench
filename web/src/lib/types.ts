export interface HealthResponse {
  ok: boolean;
  db: boolean;
  error?: string;
}

export type ToolStatusValue =
  | boolean
  | string
  | {
      available?: boolean;
      installed?: boolean;
      version?: string;
      path?: string;
    };

export interface EnvInfo {
  os: string;
  arch: string;
  docker_available: boolean;
  sandbox_mode: string;
  tools: Record<string, ToolStatusValue>;
}

export interface CoverageStats {
  analyzed_functions?: number;
  total_functions?: number;
  analyzed_symbols?: number;
  total_symbols?: number;
  percentage?: number;
  percent?: number;
}

export interface Sample {
  id: number;
  task_id: number;
  name: string;
  sha256: string;
  format: string;
  arch: string;
  bits: number;
  entry_va: string;
  stripped: boolean;
  size_bytes: number;
  file_path: string;
  metadata?: Record<string, unknown>;
  created_at: string;
}

export interface Task {
  id: number;
  title: string;
  goal: string;
  status: "queued" | "running" | "paused" | "done" | "failed" | "timeout" | string;
  work_dir: string;
  max_workers: number;
  max_turns: number;
  run_timeout_sec: number;
  created_at: string;
  updated_at: string;
  completed_at?: string | null;
  sample?: Sample | null;
  samples?: Sample[] | null;
  coverage?: CoverageStats | null;
}

export interface SymbolItem {
  id: number;
  sample_id: number;
  parent_id?: number | null;
  kind: string;
  name: string;
  va_start: string;
  va_end: string;
  size_bytes: number;
  size?: number;
  signature: string;
  dedup_key: string;
  analyzed: boolean;
  metadata?: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export interface BuildArtifact {
  id: number;
  task_id: number;
  intent_id?: number | null;
  lang: string;
  source_path: string;
  binary_path: string;
  compile_cmd: string;
  compile_ok: boolean;
  exit_code: number;
  stdout_preview: string;
  stderr_preview: string;
  match_passed: number;
  match_total: number;
  diff_summary: string;
  created_at: string;
}

export interface AnalysisNode {
  id: number;
  task_id: number;
  kind: "begin" | "goal" | "intent" | "fact" | "conclusion" | "hint" | string;
  payload: Record<string, unknown>;
  priority: number;
  state: string;
  owner: string;
  blocked_reason?: string;
  delete_reason?: string;
  created_at: string;
  updated_at: string;
  completed_at?: string | null;
}

export interface AnalysisEdge {
  task_id: number;
  src_id: number;
  dst_id: number;
  rel: "spawns" | "derived_from" | "yields" | "proves" | string;
  created_at?: string;
}

export interface AnalysisAnchor {
  node_id: number;
  symbol_id: number;
}

export interface TaskConstraint {
  id: number;
  task_id: number;
  kind: "allow" | "deny" | string;
  text: string;
  origin: string;
  created_at: string;
}

export interface GraphOverview {
  task: Task;
  goals: AnalysisNode[] | null;
  open_intents: AnalysisNode[] | null;
  running_intents: AnalysisNode[] | null;
  recent_done_intents: AnalysisNode[] | null;
  recent_facts: AnalysisNode[] | null;
  conclusions: AnalysisNode[] | null;
  hints: AnalysisNode[] | null;
  edges: AnalysisEdge[] | null;
  anchors: AnalysisAnchor[] | null;
  samples: Sample[] | null;
  coverage: CoverageStats | null;
  constraints: TaskConstraint[] | null;
}

export type ActivityKind =
  | "round"
  | "thinking"
  | "text"
  | "tool_use"
  | "tool_result"
  | "pty_chunk"
  | "compile_log"
  | "intercept_request"
  | "usage"
  | "result"
  | string;

export interface Activity {
  id: number;
  task_id: number;
  node_id?: number | null;
  worker: string;
  kind: ActivityKind;
  tool: string;
  tool_use_id: string;
  is_error: boolean;
  summary: string;
  detail: string;
  metadata?: Record<string, unknown>;
  input_tokens?: number | null;
  output_tokens?: number | null;
  created_at: string;
}

export interface InterceptPending {
  id: number;
  task_id: number;
  intent_id?: number | null;
  worker: string;
  tool_name: string;
  tool_input: Record<string, unknown> | string;
  rule_name: string;
  reason: string;
  status: "pending" | "approved" | "denied" | "timeout" | string;
  decided_by: string;
  created_at: string;
  decided_at?: string | null;
}

export interface InterceptAudit {
  id: number;
  task_id?: number | null;
  intent_id?: number | null;
  worker: string;
  tool_name: string;
  action: string;
  rule_name: string;
  reason: string;
  command: string;
  created_at: string;
}

export interface InterceptRule {
  id: number;
  name: string;
  tool_name: string;
  pattern: string;
  is_regex: boolean;
  action: "allow" | "deny" | "ask" | string;
  priority: number;
  enabled: boolean;
  builtin: boolean;
  description: string;
  created_at: string;
}

export interface UpsertInterceptRulePayload {
  id?: number;
  name: string;
  tool_name: string;
  pattern: string;
  is_regex: boolean;
  action: "allow" | "deny" | "ask";
  priority: number;
  enabled: boolean;
  description: string;
}

export interface LiveToolStep {
  tool_use_id: string;
  tool: string;
  summary: string;
  detail?: string;
  output?: string;
  status: "running" | "ok" | "error" | string;
  is_error?: boolean;
}

export interface LiveChatSnapshot {
  task_id: number;
  worker: string;
  busy: boolean;
  turn: number;
  phase: "thinking" | "tool" | "text" | "retrying" | "idle" | string;
  thinking?: string;
  text?: string;
  tools?: LiveToolStep[];
  status_message?: string;
  retrying?: boolean;
  retry_attempt?: number;
  started_at: number;
  updated_at: number;
}

export interface StreamProgress {
  task_id: number;
  worker: string;
  kind:
    | "turn_start"
    | "thinking_delta"
    | "text_delta"
    | "tool_use"
    | "tool_result"
    | "tool_progress"
    | "retry"
    | "status"
    | "cancelled"
    | "intercept_request"
    | "done"
    | "error"
    | string;
  turn?: number;
  text?: string;
  tool?: string;
  tool_use_id?: string;
  summary?: string;
  detail?: string;
  is_error?: boolean;
  status_message?: string;
  retry_attempt?: number;
  retry_max?: number;
}

export interface ChatTurnTrace {
  turns?: number;
  thinking?: string;
  tools?: LiveToolStep[];
  elapsed_ms?: number;
}

export interface ChatTurn {
  id: string;
  role: "user" | "assistant" | "system";
  content: string;
  timestamp: string;
  trace?: ChatTurnTrace;
}

export interface MCPToolSpec {
  name: string;
  description: string;
  input_schema?: Record<string, unknown>;
}

export interface MCPServer {
  id: number;
  name: string;
  transport: "stdio" | "http" | "sse" | string;
  command: string;
  args: string[];
  url: string;
  env: Record<string, string>;
  headers: Record<string, string>;
  enabled: boolean;
  builtin: boolean;
  status: string;
  last_error: string;
  tools_cache: MCPToolSpec[];
  updated_at: string;
  created_at: string;
}

export interface UpsertMCPServerPayload {
  name: string;
  transport: "stdio" | "http" | "sse";
  command: string;
  args: string[];
  url: string;
  env: Record<string, string>;
  headers: Record<string, string>;
  enabled: boolean;
}

export interface LLMProfile {
  id: number;
  name: string;
  provider: "openai" | "openai_responses" | "anthropic" | string;
  base_url: string;
  api_key_hint: string;
  model: string;
  max_tokens: number;
  is_active: boolean;
  created_at: string;
  updated_at: string;
}

export interface UpsertLLMProfilePayload {
  id?: number;
  name: string;
  provider: "openai" | "openai_responses" | "anthropic";
  base_url: string;
  api_key: string;
  model: string;
  max_tokens: number;
  is_active: boolean;
}

export interface TestLLMProfileResult {
  ok: boolean;
  latency_ms: number;
  reply?: string;
  error?: string;
}

export interface AppSettings {
  max_workers: number;
  max_turns: number;
  unlimited_turns?: boolean;
  run_timeout_sec: number;
  use_docker: boolean;
  language: "zh" | "en" | string;
  permission_mode: "full_auto" | "balanced" | "strict" | string;
  claude_code_base_url?: string;
  claude_code_model?: string;
}

export interface TokenUsageAggregate {
  total_tokens: number;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  output_tokens: number;
  requests: number;
}

export interface TokenUsageDay {
  date: string;
  total_tokens: number;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  output_tokens: number;
  requests: number;
}

export interface TokenUsageRecord {
  id: number;
  task_id?: number | null;
  worker: string;
  model: string;
  provider: string;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  output_tokens: number;
  total_tokens: number;
  created_at: string;
}

export interface TokenUsageStats {
  total: TokenUsageAggregate;
  today: TokenUsageAggregate;
  days: number;
  daily: TokenUsageDay[];
  history: TokenUsageRecord[];
}

export interface ClaudeCodeStatus {
  base_url: string;
  model: string;
  has_api_key: boolean;
  active_profile?: string;
  active_provider?: string;
  api_key_hint?: string;
}

export interface TestClaudeCodeResult {
  ok: boolean;
  base_url: string;
  model: string;
  latency_ms: number;
  reply?: string;
  error?: string;
}

export interface CommanderMessage {
  id: number;
  task_id?: number | null;
  role: "user" | "assistant" | string;
  agent_kind: string;
  content: string;
  metadata?: Record<string, unknown>;
  created_at: string;
}

export interface DeliverableFile {
  path: string;
  name: string;
  size: number;
  mod_time: string;
  previewable: boolean;
  is_dir?: boolean;
}

export interface TaskDeliverablesResponse {
  deliverables: DeliverableFile[];
  shared?: DeliverableFile[];
  unpacked?: DeliverableFile[];
  dir?: string;
}

export interface ReportArtifactItem extends BuildArtifact {
  source_code?: string;
}

export interface TaskReportResponse {
  task: Task;
  graph: GraphOverview;
  artifacts: ReportArtifactItem[];
  symbols: SymbolItem[];
  markdown: string;
  deliverables?: DeliverableFile[];
  ai_markdown?: string;
}

export interface DepCheckItem {
  id: string;
  name: string;
  category: "core" | "toolchain" | "sandbox" | "mcp" | "llm" | string;
  required: boolean;
  ok: boolean;
  detail: string;
  repairable: boolean;
  repair_hint?: string;
}

export interface DepsReport {
  ready: boolean;
  os: string;
  wsl_available: boolean;
  wsl_distro?: string;
  items: DepCheckItem[];
}

export interface RepairDepResult {
  ok: boolean;
  output: string;
  error?: string;
  reboot_required?: boolean;
}

export interface AutoCompleteStep {
  id: string;
  name: string;
  status: "ok" | "installed" | "skipped" | "failed" | "reboot_required" | string;
  detail: string;
  output?: string;
}

export interface AutoCompleteDepsReport {
  ok: boolean;
  ready: boolean;
  reboot_required?: boolean;
  steps: AutoCompleteStep[];
  output: string;
  error?: string;
  report: DepsReport;
}

export interface DBInspectReport {
  database_name: string;
  server_addr?: string;
  server_port?: number;
  version_hint: "legacy" | "current" | "empty" | string;
  tables: Record<string, number>;
  total_rows: number;
  has_legacy_rules: boolean;
  conflicts?: string[];
}

export interface DBMigrateReport {
  mode: "replace" | "merge" | string;
  dry_run: boolean;
  source: DBInspectReport;
  target_before: DBInspectReport;
  copied: Record<string, number>;
  skipped_conflicts?: Record<string, number>;
  backfilled_tokens: number;
  normalized_rules: number;
  duration_ms: number;
}
