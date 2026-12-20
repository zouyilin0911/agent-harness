// 与 api/protocol.schema.json 对齐。改动请先改 schema 再同步这里。

export type ItemType =
  | 'user_message' | 'assistant_message' | 'reasoning' | 'tool_call' | 'tool_result'
  | 'file_change' | 'approval' | 'scope_grant' | 'sub_agent' | 'final';

export type ThreadState =
  | 'idle' | 'running' | 'waiting_approval' | 'completed' | 'failed' | 'cancelled';

export interface Workspace {
  id: string;
  path: string;
  label: string;
  primary: boolean;
  writable: boolean;
  sensitive?: boolean;
  pinned?: boolean;
}

export interface SkillInfo {
  name: string;
  version: number;
  status: string;
  description: string;
  source?: string;
}

export interface ContextBreakdown {
  system: number;
  tools: number;
  messages: number;
  mcp: number;
  skills: number;
}

export interface ExternalGrant {
  key: string;
  path: string;
  label?: string;
  writable: boolean;
  grant: 'once' | 'session' | 'always';
  ticket: string;
  decided_by: string;
  expires_at?: string;
}

export type ReasoningEffort = 'minimal' | 'low' | 'medium' | 'high';

export type PermissionMode = 'read-only' | 'default' | 'auto' | 'full';

export interface ModelProfile {
  id: string;
  label: string;
  provider?: string;
  base_url?: string;
  context_limit?: number;
  reasoning?: ReasoningEffort[];
  default_reasoning?: ReasoningEffort;
}

export interface Thread {
  id: string;
  title?: string;
  workspaces: Workspace[];
  workspace_id?: string;
  pinned?: boolean;
  model?: string;
  reasoning?: ReasoningEffort;
  permission?: PermissionMode;
  branch?: string;
  worktree?: string;
  context_used_tokens?: number;
  context_limit?: number;
  context_breakdown?: ContextBreakdown;
  policy_digest?: string;
  state: ThreadState;
  created_at?: string;
  updated_at?: string;
}

export interface Item {
  id: string;
  cursor: number;
  thread_id: string;
  turn_id?: string;
  run_id?: string;
  seq?: number;
  type: ItemType;
  status: 'in_progress' | 'completed' | 'failed';
  payload?: Record<string, unknown>;
}

export interface PolicyRequest {
  tool: string;
  category: string;
  level?: 'low' | 'medium' | 'high';
  scope?: string;
  targets?: string[];
  reversible?: boolean;
  summary: string;
  details?: string[];
  preview?: string;
}

export interface ApprovalRequest {
  ticket: string;
  thread_id: string;
  turn_id?: string;
  item_id?: string;
  kind: 'action' | 'scope';
  request?: PolicyRequest;
  path?: string;
  operation?: string;
  suggest?: 'file' | 'parent';
  sandbox_visible?: boolean;
  expires_at?: string;
}

export interface RpcError {
  code: number;
  message: string;
}

export type RpcFrame =
  | { jsonrpc: '2.0'; id: number | string; method: string; params?: Record<string, unknown> }
  | { jsonrpc: '2.0'; id: number | string; result: unknown }
  | { jsonrpc: '2.0'; id: number | string; error: RpcError }
  | { jsonrpc: '2.0'; method: string; params?: Record<string, unknown> };

export interface NotificationParams {
  [key: string]: unknown;
}

export interface PendingApproval {
  request: ApprovalRequest;
  resolved: boolean;
}

export interface FileEntry {
  name: string;
  path: string;
  kind: 'dir' | 'file';
  size?: number;
  mode?: string;
  workspace_id?: string;
  status?: 'modified' | 'added' | 'deleted' | 'untracked';
  additions?: number;
  deletions?: number;
}

export interface DiffHunk {
  header?: string;
  lines: string[];
}

export interface FileDiff {
  path: string;
  additions?: number;
  deletions?: number;
  hunks: DiffHunk[];
  truncated?: boolean;
}

export interface BackgroundTask {
  task_id: string;
  turn_id: string;
  title: string;
  state: 'running' | 'completed' | 'failed' | 'cancelled';
  progress?: number;
  started_at?: string;
  finished_at?: string;
}

export interface UsageSummary {
  range: '24h' | '7d' | 'all';
  total: { prompt_tokens: number; completion_tokens: number; total_tokens: number; cached_tokens: number };
  cache_hit_rate: number;
  by_model: { model: string; total_tokens: number; calls: number }[];
  trend: { bucket: string; total_tokens: number; cached_tokens: number }[];
}

export interface MonitorSnapshot {
  threads_active: number;
  background_running: number;
  tools: { name: string; calls: number; avg_ms: number; errors: number }[];
  system: Record<string, string | number>;
}

export interface AuditEntry {
  id: string;
  at: string;
  kind: 'approval.decision' | 'tool.call' | 'scope.grant' | 'run.error';
  tool?: string;
  category?: string;
  level?: 'low' | 'medium' | 'high';
  scope?: string;
  targets?: string[];
  allow?: boolean;
  decided_by?: string;
  grant?: string;
  reason?: string;
  run_id?: string;
  thread_id?: string;
  duration_ms?: number;
  is_error?: boolean;
}

export interface ConfigView {
  default_model: string;
  models: ModelProfile[];
  default_reasoning?: ReasoningEffort;
  permission_mode?: PermissionMode;
  temperature?: number;
  web_search?: 'deepseek' | 'off';
  max_steps?: number;
  context_limit?: number;
  compact_at_tokens?: number;
  tool_result_chars?: number;
  memory_budget_chars?: number;
  sandbox_backend?: string;
  sandbox_available?: string[];
  auto_approve?: boolean;
  data_dir?: string;
  credentials: { configured: boolean; key_source: string; masked_tail?: string };
}

export type ConfigPatch = Partial<Pick<ConfigView,
  'default_model' | 'models' | 'default_reasoning' | 'permission_mode' |
  'temperature' | 'web_search' | 'max_steps' | 'context_limit' |
  'compact_at_tokens' | 'tool_result_chars' | 'memory_budget_chars' |
  'auto_approve' | 'sandbox_backend'>>;

export type PageId = 'chat' | 'usage' | 'monitor' | 'audit' | 'settings';
