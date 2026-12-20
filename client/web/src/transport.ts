import type { BackgroundTask, ConfigView, ContextBreakdown, ModelProfile, RpcFrame, ThreadState, Workspace } from './types';

export type TransportState = 'disconnected' | 'connecting' | 'connected' | 'error';

export interface Transport {
  readonly state: TransportState;
  connect(): Promise<void>;
  send(frame: RpcFrame): void;
  onMessage(cb: (frame: RpcFrame) => void): () => void;
  onState(cb: (state: TransportState) => void): () => void;
  close(): void;
}

abstract class BaseTransport implements Transport {
  protected _state: TransportState = 'disconnected';
  private msgCbs = new Set<(f: RpcFrame) => void>();
  private stateCbs = new Set<(s: TransportState) => void>();

  get state() { return this._state; }

  protected setState(s: TransportState) {
    this._state = s;
    this.stateCbs.forEach(cb => cb(s));
  }
  protected emit(frame: RpcFrame) {
    this.msgCbs.forEach(cb => cb(frame));
  }
  onMessage(cb: (frame: RpcFrame) => void) {
    this.msgCbs.add(cb);
    return () => this.msgCbs.delete(cb);
  }
  onState(cb: (state: TransportState) => void) {
    this.stateCbs.add(cb);
    return () => this.stateCbs.delete(cb);
  }
  abstract connect(): Promise<void>;
  abstract send(frame: RpcFrame): void;
  abstract close(): void;
}

// ---------------------------------------------------------------------------
// 真实传输：连 daemon 内嵌 Gateway 的 WebSocket，帧是一行 JSON（JSONL over WS）。
// ---------------------------------------------------------------------------
export class WsTransport extends BaseTransport {
  private ws?: WebSocket;
  private url: string;
  private queue: RpcFrame[] = [];
  private buf = '';                 // JSONL 半行缓冲：一条 JSON 可能跨多个 WS 帧
  private closedByUser = false;
  private retry = 0;
  private retryTimer = 0;

  constructor(url = 'ws://127.0.0.1:19380/ws') {
    super();
    this.url = url;
  }

  connect(): Promise<void> {
    this.closedByUser = false;
    return this.open();
  }

  private open(): Promise<void> {
    return new Promise((resolve, reject) => {
      this.setState('connecting');
      let settled = false;
      const ws = new WebSocket(this.url);
      this.ws = ws;
      ws.onopen = () => {
        this.retry = 0;
        this.buf = '';
        this.setState('connected');
        this.queue.splice(0).forEach(f => this.send(f));
        if (!settled) { settled = true; resolve(); }
      };
      ws.onmessage = ev => {
        const text = typeof ev.data === 'string' ? ev.data : '';
        this.buf += text;
        const lines = this.buf.split('\n');
        this.buf = lines.pop() ?? '';
        for (const line of lines) {
          if (!line.trim()) continue;
          try { this.emit(JSON.parse(line) as RpcFrame); }
          catch { /* 忽略坏帧，后续靠 cursor 补 */ }
        }
      };
      ws.onerror = () => {
        this.setState('error');
        if (!settled) { settled = true; reject(new Error('websocket error')); }
      };
      ws.onclose = () => {
        this.setState('disconnected');
        if (!this.closedByUser) this.scheduleReconnect();
      };
    });
  }

  private scheduleReconnect() {
    if (this.retryTimer) return;
    const delay = Math.min(30_000, 1000 * Math.pow(2, this.retry++));
    this.retryTimer = window.setTimeout(() => {
      this.retryTimer = 0;
      if (this.closedByUser) return;
      this.open().catch(() => { /* onclose/onerror 会继续排重连 */ });
    }, delay);
  }

  send(frame: RpcFrame) {
    if (this.ws?.readyState === WebSocket.OPEN) {
      this.ws.send(JSON.stringify(frame) + '\n');
    } else {
      this.queue.push(frame);
    }
  }

  close() {
    this.closedByUser = true;
    if (this.retryTimer) { window.clearTimeout(this.retryTimer); this.retryTimer = 0; }
    this.ws?.close();
    this.setState('disconnected');
  }
}

// ---------------------------------------------------------------------------
// Mock 项目目录树（Codex 风格：变更条目带 +N−N 标记）
// ---------------------------------------------------------------------------
export function mockFileTree() {
  return [
    { path: 'cmd', name: 'cmd', kind: 'dir' },
    { path: 'cmd/harness', name: 'harness', kind: 'dir' },
    { path: 'cmd/harness/main.go', name: 'main.go', kind: 'file', size: 8214, status: 'modified', additions: 12, deletions: 3 },
    { path: 'cmd/harness/retry.go', name: 'retry.go', kind: 'file', size: 2103, status: 'modified', additions: 28, deletions: 2 },
    { path: 'docs', name: 'docs', kind: 'dir' },
    { path: 'docs/protocol-v1.md', name: 'protocol-v1.md', kind: 'file', size: 15220, status: 'added', additions: 236, deletions: 0 },
    { path: 'internal', name: 'internal', kind: 'dir' },
    { path: 'internal/llm', name: 'llm', kind: 'dir' },
    { path: 'internal/llm/openai.go', name: 'openai.go', kind: 'file', size: 11340, status: 'modified', additions: 7, deletions: 9 },
    { path: 'internal/loop', name: 'loop', kind: 'dir' },
    { path: 'internal/loop/engine.go', name: 'engine.go', kind: 'file', size: 9671 },
    { path: 'internal/policy', name: 'policy', kind: 'dir' },
    { path: 'internal/policy/auth.go', name: 'auth.go', kind: 'file', size: 6488, status: 'modified', additions: 15, deletions: 1 },
    { path: 'internal/policy/grants.go', name: 'grants.go', kind: 'file', size: 7310 },
    { path: 'README.md', name: 'README.md', kind: 'file', size: 36650 },
    { path: 'go.mod', name: 'go.mod', kind: 'file', size: 412 },
    { path: 'tmp/scratch.go', name: 'scratch.go', kind: 'file', size: 190, status: 'untracked' },
  ];
}

export function mockFileDiff(path: string) {
  const known: Record<string, { a: number; d: number; lines: string[] }> = {
    'cmd/harness/retry.go': {
      a: 28, d: 2,
      lines: [
        '@@ -14,9 +14,14 @@ func nextDelay(base time.Duration, attempt int) time.Duration {',
        '     if attempt >= maxAttempts {',
        '-        return base * time.Second * 8',
        '-    }',
        '-    return base * time.Second * time.Duration(attempt)',
        '+        // stop immediately once the retry budget is exhausted',
        '+        return 0',
        '+    }',
        '+    jitter := 0.9 + rand.Float64()*0.2',
        '+    delay := float64(base) * math.Pow(2, float64(attempt)) * jitter',
        '+    return time.Duration(delay)',
        ' }',
      ],
    },
    'cmd/harness/main.go': {
      a: 12, d: 3,
      lines: [
        '@@ -38,6 +38,9 @@ func main() {',
        '     flag.Parse()',
        '+    if *task == "" {',
        '+        log.Fatal("missing -task")',
        '+    }',
        '     runTask(*task)',
        ' }',
      ],
    },
  };
  const hit = known[path];
  if (!hit) return { path, additions: 0, deletions: 0, hunks: [], truncated: false };
  return { path, additions: hit.a, deletions: hit.d, hunks: [{ header: `--- a/${path}\n+++ b/${path}`, lines: hit.lines }], truncated: false };
}

// ---------------------------------------------------------------------------
// Mock：用量 / 监控 / 审计
// ---------------------------------------------------------------------------
export function mockUsage(range: string) {
  const scale = range === 'all' ? 6 : range === '7d' ? 2.4 : 1;
  const prompt = Math.round(830945 * scale);
  const cached = Math.round(prompt * 0.72);
  const completion = Math.round(44574 * scale);
  const hours = range === '24h' ? 12 : range === '7d' ? 7 : 10;
  return {
    range,
    total: { prompt_tokens: prompt, completion_tokens: completion,
      total_tokens: prompt + completion, cached_tokens: cached },
    cache_hit_rate: cached / prompt,
    by_model: [
      { model: 'deepseek-v4.1-flash', total_tokens: Math.round((prompt + completion) * 0.82), calls: 148 },
      { model: 'deepseek-v4.1-pro', total_tokens: Math.round((prompt + completion) * 0.18), calls: 21 },
    ],
    trend: Array.from({ length: hours }, (_, i) => ({
      bucket: `${String(9 + i).padStart(2, '0')}:00`,
      total_tokens: Math.round((prompt + completion) / hours * (0.6 + ((i * 7) % 10) / 12)),
      cached_tokens: Math.round(cached / hours * (0.6 + ((i * 5) % 10) / 12)),
    })),
  };
}

export function mockMonitor(tasks: import('./types').BackgroundTask[]) {
  return {
    threads_active: 3,
    background_running: tasks.filter(t => t.state === 'running').length,
    tools: [
      { name: 'read', calls: 142, avg_ms: 4, errors: 0 },
      { name: 'exec', calls: 38, avg_ms: 1240, errors: 2 },
      { name: 'search', calls: 61, avg_ms: 86, errors: 0 },
      { name: 'edit', calls: 27, avg_ms: 9, errors: 1 },
      { name: 'mcp_fs_list', calls: 12, avg_ms: 210, errors: 0 },
    ],
    system: { backend: 'local', data_dir: 'runlog/ai-agent/var', uptime_s: 3842, version: '0.1.0-mock' },
  };
}

export function mockAudit() {
  const now = Date.now();
  const at = (min: number) => new Date(now - min * 60_000).toISOString();
  return [
    { id: 'a1', at: at(2), kind: 'approval.decision', tool: 'delete', category: 'delete', level: 'medium',
      scope: 'workspace', targets: ['cmd/harness/retry.go'], allow: true, decided_by: 'human(remote)', grant: 'once' },
    { id: 'a2', at: at(6), kind: 'scope.grant', tool: 'read', category: 'external-scope', level: 'high',
      scope: 'external', targets: ['/etc/hosts'], allow: true, decided_by: 'human(remote)', grant: 'session' },
    { id: 'a3', at: at(11), kind: 'tool.call', tool: 'exec', category: 'exec', scope: 'workspace',
      targets: ['go test ./internal/loop'], duration_ms: 4120, is_error: false },
    { id: 'a4', at: at(18), kind: 'approval.decision', tool: 'write', category: 'write-software', level: 'high',
      scope: 'skills', targets: ['~/.ai_agent/skills/pdf/SKILL.md'], allow: false, decided_by: 'human(remote)', reason: 'user denied' },
    { id: 'a5', at: at(25), kind: 'tool.call', tool: 'read', scope: 'workspace',
      targets: ['internal/policy/auth.go'], duration_ms: 3, is_error: false },
    { id: 'a6', at: at(33), kind: 'run.error', tool: 'loop', scope: 'workspace',
      reason: 'max steps exceeded', is_error: true },
    { id: 'a7', at: at(48), kind: 'approval.decision', tool: 'exec', category: 'network', level: 'high',
      scope: 'workspace', targets: ['go get github.com/x/y'], allow: true, decided_by: 'policy', grant: 'always' },
  ];
}

// ---------------------------------------------------------------------------
// Mock 传输：daemon 尚未就绪时驱动 UI。行为对齐 protocol-v1.md 的帧顺序。
// 支持多工作区（每个工作区多个会话）、置顶、会话级上下文拆分。
// ---------------------------------------------------------------------------
type MockThread = {
  id: string; title: string; workspaceId: string; model: string; reasoning: string;
  state: ThreadState; pinned: boolean; contextUsed: number; branch: string; worktree: string;
  contextLimit?: number;
};
type MockTask = BackgroundTask & { _threadId: string };

function breakdownFor(used: number): ContextBreakdown {
  const w = (f: number) => Math.round(used * f);
  return { system: w(0.05), tools: w(0.14), messages: w(0.68), mcp: w(0.10), skills: w(0.03) };
}

export class MockTransport extends BaseTransport {
  private timers: number[] = [];
  private cursor = 0;
  private activeThreadId = 'th_demo_1';
  private workspaces: Workspace[] = [
    { id: 'ws_main', path: '/home/me/repo', label: 'repo', primary: true, writable: true, pinned: false },
    { id: 'ws_docs', path: '/home/me/docs', label: 'docs', primary: false, writable: false, pinned: false },
  ];
  private threads: MockThread[] = [
    { id: 'th_demo_1', title: '审查 retry 逻辑', workspaceId: 'ws_main', model: 'deepseek-v4.1-flash', reasoning: 'medium',
      state: 'idle', pinned: false, contextUsed: 18400, branch: 'feat_zyl_agent', worktree: 'worktrees/feat_zyl_agent' },
    { id: 'th_demo_2', title: '补全协议文档', workspaceId: 'ws_main', model: 'deepseek-v4.1-pro', reasoning: 'high',
      state: 'idle', pinned: false, contextUsed: 6200, branch: 'docs_protocol', worktree: 'worktrees/docs_protocol' },
    { id: 'th_docs_1', title: '整理架构说明', workspaceId: 'ws_docs', model: 'deepseek-v4.1-flash', reasoning: 'medium',
      state: 'idle', pinned: false, contextUsed: 3100, branch: 'main', worktree: 'docs' },
  ];
  private bgTasks = new Map<string, MockTask>();
  private cancelled = new Set<string>();
  private config: ConfigView = {
    default_model: 'deepseek-v4.1-flash',
    default_reasoning: 'medium',
    permission_mode: 'default',
    models: [
      { id: 'deepseek-v4.1-flash', label: 'DeepSeek V4.1 Flash', provider: 'deepseek', base_url: 'https://api.deepseek.com/v1', context_limit: 120000, reasoning: ['low', 'medium', 'high'], default_reasoning: 'medium' },
      { id: 'deepseek-v4.1-pro', label: 'DeepSeek V4.1 Pro', provider: 'deepseek', base_url: 'https://api.deepseek.com/v1', context_limit: 200000, reasoning: ['low', 'medium', 'high'], default_reasoning: 'high' },
      { id: 'claude-sonnet-4-6', label: 'Claude Sonnet 4.6', provider: 'anthropic', base_url: 'https://api.anthropic.com/v1', context_limit: 200000, reasoning: ['minimal', 'low', 'medium', 'high'], default_reasoning: 'medium' },
    ],
    temperature: 0.2,
    web_search: 'deepseek', max_steps: 16, context_limit: 120000, compact_at_tokens: 96000,
    tool_result_chars: 6000, memory_budget_chars: 6000,
    sandbox_backend: 'local', sandbox_available: ['local', 'namespaces', 'microvm'],
    auto_approve: false, data_dir: 'runlog/ai-agent/var',
    credentials: { configured: true, key_source: 'env', masked_tail: '…4f2a' },
  };

  private noteMock(line: string) {
    this.emit({ jsonrpc: '2.0', method: 'log', params: { line } });
  }
  private thread(id: string): MockThread {
    return this.threads.find(t => t.id === id) ?? this.threads[0];
  }
  private workspace(id: string): Workspace {
    return this.workspaces.find(w => w.id === id) ?? this.workspaces[0];
  }
  private limitFor(modelId: string, override?: number): number {
    if (override && override > 0) return override;
    return this.config.models.find(m => m.id === modelId)?.context_limit ?? this.config.context_limit ?? 120000;
  }
  private wireThread(t: MockThread, contextLimit = t.contextLimit ?? this.limitFor(t.model)) {
    const ws = this.workspace(t.workspaceId);
    return {
      id: t.id, title: t.title, pinned: t.pinned, workspace_id: t.workspaceId,
      workspaces: [{ ...ws }],
      model: t.model, reasoning: t.reasoning, permission: this.config.permission_mode ?? 'default',
      branch: t.branch, worktree: t.worktree,
      context_used_tokens: t.contextUsed, context_limit: contextLimit,
      context_breakdown: breakdownFor(t.contextUsed), state: t.state,
    };
  }
  private wireTask(t: MockTask) {
    const { _threadId, ...rest } = t;
    return { thread_id: _threadId, ...rest };
  }
  private setThreadState(id: string, state: ThreadState, reason: string) {
    const th = this.thread(id);
    th.state = state;
    this.notify('thread.state', { thread_id: id, state, reason });
  }

  async connect() {
    this.setState('connecting');
    this.later(() => this.setState('connected'), 120);
  }

  send(frame: RpcFrame) {
    const f = frame as { id?: number | string; method: string; params?: Record<string, unknown> };
    const p = f.params ?? {};
    switch (f.method) {
      case 'initialize':
        this.reply(f.id, {
          protocol_version: 1,
          server: { version: '0.1.0-mock', commit: 'mock', capabilities: ['mcp', 'skills'], reconnect_supported: true },
        });
        break;
      case 'thread.list':
        this.reply(f.id, this.threads.map(t => this.wireThread(t)));
        break;
      case 'thread.create': {
        const id = 'th_' + Math.random().toString(36).slice(2, 8);
        const wsId = String(p.workspace_id || this.thread(this.activeThreadId).workspaceId || this.workspaces[0].id);
        const ws = this.workspace(wsId);
        const modelId = String(p.model || this.config.default_model);
        const profile = this.config.models.find(m => m.id === modelId);
        const t: MockThread = {
          id, title: `新会话 ${this.threads.length + 1}`, workspaceId: ws.id, model: modelId,
          reasoning: String(p.reasoning || profile?.default_reasoning || 'medium'),
          state: 'idle', pinned: false, contextUsed: 0, branch: 'main', worktree: ws.label,
        };
        this.threads.push(t);
        this.reply(f.id, this.wireThread(t));
        break;
      }
      case 'thread.pin': {
        const th = this.thread(String(p.thread_id ?? ''));
        th.pinned = p.pinned === undefined ? !th.pinned : !!p.pinned;
        this.reply(f.id, this.wireThread(th));
        break;
      }
      case 'event.subscribe':
        if (p.thread_id) this.activeThreadId = String(p.thread_id);
        this.reply(f.id, { subscribed: true, cursor: this.cursor });
        break;
      case 'workspace.list':
        this.reply(f.id, this.workspaces.map(w => ({ ...w })));
        break;
      case 'workspace.add': {
        const path = String(p.path ?? '').trim();
        const label = String(p.label ?? '').trim() || path.split(/[\\/]/).filter(Boolean).pop() || 'workspace';
        const id = 'ws_' + Math.random().toString(36).slice(2, 7);
        const ws: Workspace = { id, path, label, primary: false, writable: p.writable !== false, pinned: false };
        this.workspaces.push(ws);
        this.reply(f.id, { ...ws });
        break;
      }
      case 'workspace.pin': {
        const ws = this.workspace(String(p.id ?? ''));
        ws.pinned = p.pinned === undefined ? !ws.pinned : !!p.pinned;
        this.reply(f.id, { ...ws });
        break;
      }
      case 'skill.list':
        this.reply(f.id, [
          { name: 'word_count', version: 1, status: 'trusted', description: 'count words, lines and bytes of a UTF-8 text file', source: 'workspace' },
          { name: 'pdf', version: 1, status: 'validated', description: 'extract text and tables from PDF files', source: 'user' },
          { name: 'code_review', version: 2, status: 'trusted', description: 'review code changes for correctness and security', source: 'user' },
          { name: 'web_search', version: 1, status: 'validated', description: 'search the web and summarize sources', source: 'global' },
        ]);
        break;
      case 'scope/grant.list':
        this.reply(f.id, []);
        break;
      case 'background.list': {
        const all = [...this.bgTasks.values()].filter(t => !p.thread_id || t._threadId === String(p.thread_id));
        this.reply(f.id, all.map(t => { const { _threadId, ...rest } = t; return rest; }));
        break;
      }
      case 'file.tree': {
        const wsId = String(p.workspace_id ?? '');
        if (wsId === 'ws_docs') {
          this.reply(f.id, [
            { path: 'docs', name: 'docs', kind: 'dir' },
            { path: 'docs/protocol-v1.md', name: 'protocol-v1.md', kind: 'file', size: 15220, status: 'modified', additions: 8, deletions: 2 },
            { path: 'docs/architecture.md', name: 'architecture.md', kind: 'file', size: 9800 },
          ]);
        } else if (wsId === 'ws_main' || !wsId) {
          this.reply(f.id, mockFileTree());
        } else {
          this.reply(f.id, []);
        }
        break;
      }
      case 'file.diff':
        this.reply(f.id, mockFileDiff(String(p.path ?? '')));
        break;
      case 'file.action': {
        const path = String(p.path ?? '');
        const action = String(p.action ?? 'revert');
        const ticket = 'sig.file.' + Math.random().toString(36).slice(2, 7);
        this.notify('server.request/approval', {
          ticket, thread_id: this.activeThreadId, kind: 'action',
          request: {
            tool: action === 'delete' ? 'delete' : 'write',
            category: action === 'delete' ? 'delete' : 'overwrite',
            level: 'medium', scope: 'workspace', targets: [path],
            reversible: action === 'revert',
            summary: `${action === 'delete' ? '删除' : '撤销改动'} ${path}?`,
            details: [action === 'delete' ? 'agent 将删除该文件' : 'agent 将把该文件恢复到上次提交'],
            preview: action === 'revert' ? '- 本轮引入的改动\n+ 恢复为 HEAD 版本' : undefined,
          },
          expires_at: new Date(Date.now() + 600_000).toISOString(),
        });
        this.reply(f.id, {});
        break;
      }
      case 'event.history':
        this.reply(f.id, []);
        break;
      case 'usage.summary':
        this.reply(f.id, mockUsage(String(p.range ?? '24h')));
        break;
      case 'monitor.snapshot':
        this.reply(f.id, mockMonitor([...this.bgTasks.values()]));
        break;
      case 'audit.list':
        this.reply(f.id, mockAudit());
        break;
      case 'config.get':
        this.reply(f.id, { ...this.config, models: this.config.models.map(m => ({ ...m })) });
        break;
      case 'config.set': {
        const allowed = ['default_model','models','default_reasoning','permission_mode',
          'temperature','web_search','max_steps','context_limit',
          'compact_at_tokens','tool_result_chars','memory_budget_chars','auto_approve','sandbox_backend'];
        const patch: Record<string, unknown> = {};
        for (const k of allowed) if (k in p) patch[k] = p[k];
        if (Array.isArray(patch.models)) {
          patch.models = (patch.models as ModelProfile[]).map(m => ({ ...m }));
        }
        Object.assign(this.config, patch);
        this.reply(f.id, { ...this.config, models: this.config.models.map(m => ({ ...m })) });
        break;
      }
      case 'turn.start': {
        const tid = String(p.thread_id || this.activeThreadId);
        this.activeThreadId = tid;
        const th = this.thread(tid);
        const turnId = 'tu_' + Math.random().toString(36).slice(2, 6);
        const background = p.background === true;
        const modelId = String(p.model || th.model || this.config.default_model);
        const profile = this.config.models.find(m => m.id === modelId);
        const reasoning = String(p.reasoning || th.reasoning || profile?.default_reasoning || 'medium');
        const model: ModelProfile = profile ?? { id: modelId, label: modelId, context_limit: this.config.context_limit, reasoning: ['low', 'medium', 'high'], default_reasoning: 'medium' };
        const limit = this.limitFor(modelId, Number(p.context_limit) || model.context_limit);
        th.model = modelId;
        th.reasoning = reasoning;
        th.contextLimit = limit;
        th.contextUsed = Math.min(limit, th.contextUsed + 900 + String(p.input ?? '').length * 3);
        this.reply(f.id, { turn_id: turnId });
        if (background) this.simulateBackground(turnId, String(p.input ?? ''), tid, model, limit);
        else this.simulateTurn(String(p.input ?? ''), turnId, model, reasoning, tid, th.contextUsed, limit);
        break;
      }
      case 'turn.steer':
        this.noteMock(`steer → ${String(p.instruction ?? '')}`);
        this.reply(f.id, {});
        break;
      case 'turn.edit':
        this.noteMock(`edit → ${String(p.input ?? '')}`);
        this.reply(f.id, {});
        break;
      case 'turn.cancel': {
        const turnId = String(p.turn_id ?? '');
        const task = [...this.bgTasks.values()].find(t => t.turn_id === turnId);
        if (task) {
          task.state = 'cancelled';
          task.finished_at = new Date().toISOString();
          this.notify('background.task', this.wireTask(task));
        }
        this.cancelled.add(turnId);
        const tid = task?._threadId ?? this.activeThreadId;
        this.setThreadState(tid, 'idle', 'cancelled');
        this.noteMock(`cancel ${turnId}`);
        this.reply(f.id, {});
        break;
      }
      case 'approval.resolve': {
        const allow = (p.decision ?? 'deny') === 'allow';
        const ticket = String(p.ticket ?? '');
        this.reply(f.id, { ok: true });
        this.notify('approval.decision', { ticket, allow, decided_by: 'human(remote)' });
        this.pushItem('approval', { ticket, allow, grant: p.grant ?? 'once' });
        if (ticket.startsWith('sig.file') && allow) {
          this.later(() => this.notify('file.tree.changed', { thread_id: this.activeThreadId }), 120);
        }
        if (ticket.startsWith('sig.scope')) {
          this.notify(allow ? 'scope.granted' : 'scope.denied', {
            ticket, path: '/etc/hosts', grant: p.grant ?? 'once',
            sandbox_visible: false, decided_by: 'human(remote)',
          });
          if (allow) this.pushItem('scope_grant', { path: '/etc/hosts', writable: p.writable ?? false });
        }
        break;
      }
      default:
        this.reply(f.id, {});
    }
  }

  private simulateBackground(turnId: string, input: string, tid: string, model: ModelProfile, limit: number) {
    const taskId = 'bg_' + Math.random().toString(36).slice(2, 7);
    const task: MockTask = {
      task_id: taskId, turn_id: turnId,
      title: input.slice(0, 24) + (input.length > 24 ? '…' : ''),
      state: 'running', progress: 0, started_at: new Date().toISOString(),
      _threadId: tid,
    };
    this.bgTasks.set(taskId, task);
    this.notify('background.task', this.wireTask(task));
    let step = 0;
    const tick = () => {
      if (this.cancelled.has(turnId)) return;   // 停止：不再推进
      step += 1;
      task.progress = Math.min(1, step / 8);
      this.notify('background.task', this.wireTask(task));
      if (step < 8) this.later(tick, 450);
      else {
        task.state = 'completed';
        task.finished_at = new Date().toISOString();
        this.notify('background.task', this.wireTask(task));
        this.pushItem('final', { summary: `后台任务完成：${task.title}`, task_id: taskId }, turnId, tid);
      }
    };
    this.later(tick, 400);
    void model; void limit;
  }

  private simulateTurn(input: string, turnId: string, model: ModelProfile, reasoning: string, tid: string, contextUsed: number, limit: number) {
    this.notify('turn.started', {
      thread_id: tid, turn_id: turnId,
      model: model.id, reasoning,
      context_used_tokens: contextUsed, context_limit: limit,
      context_breakdown: breakdownFor(contextUsed),
      policy_digest: 'sha256:mock',
    });
    this.setThreadState(tid, 'running', 'turn started');

    const assistantCursor = ++this.cursor;
    const assistantId = 'item_' + assistantCursor;
    this.notify('item/started', { thread_id: tid, turn_id: turnId, item_id: assistantId, item_type: 'assistant_message' });
    const text = `收到任务：${input}\n\n我先看一下工作区结构，然后处理。`;
    let i = 0;
    const tick = () => {
      if (i < text.length) {
        const step = Math.min(4, text.length - i);
        this.notify('item/delta', { item_id: assistantId, delta: text.slice(i, i + step) });
        i += step;
        this.later(tick, 16);
      } else {
        this.emit({
          jsonrpc: '2.0', method: 'item/completed',
          params: { item: {
            id: assistantId, cursor: assistantCursor,
            thread_id: tid, turn_id: turnId,
            type: 'assistant_message', status: 'completed', payload: { text },
          } },
        });
        this.askApproval(turnId, tid);
        // 对话过程中派生一个后台任务：胶囊显示在输入框上方，不依赖手动「后台」按钮
        this.later(() => {
          if (this.cancelled.has(turnId)) return;
          const bgTurn = 'tu_bg_' + Math.random().toString(36).slice(2, 6);
          this.simulateBackground(bgTurn, `整理 ${input.slice(0, 12) || '本轮'} 的改动`, tid, model, limit);
        }, 1400);
      }
    };
    this.later(tick, 200);
  }

  private askApproval(turnId: string, tid: string) {
    this.pushItem('tool_call', { tool: 'delete', arguments: { path: 'cmd/harness/retry.go' } }, turnId, tid);
    this.pushItem('file_change', { path: 'cmd/harness/retry.go', additions: 28, deletions: 2 }, turnId, tid);
    const ticket = 'sig.act.' + Math.random().toString(36).slice(2, 7);
    this.setThreadState(tid, 'waiting_approval', 'needs confirmation');
    this.notify('server.request/approval', {
      ticket,
      thread_id: tid,
      turn_id: turnId,
      kind: 'action',
      request: {
        tool: 'delete', category: 'delete', level: 'medium', scope: 'workspace',
        targets: ['src/legacy_handler.go'], reversible: false,
        summary: 'delete src/legacy_handler.go?',
        details: ['file is tracked in git but the deletion itself cannot be undone by the agent'],
        preview: '- func legacyHandler(w http.ResponseWriter, r *http.Request) {\n-     ...\n- }',
      },
      expires_at: new Date(Date.now() + 600_000).toISOString(),
    });
    this.later(() => {
      const scopeTicket = 'sig.scope.' + Math.random().toString(36).slice(2, 7);
      this.notify('server.request/scope', {
        ticket: scopeTicket, thread_id: tid, turn_id: turnId,
        kind: 'scope', path: '/etc/hosts', operation: 'read', suggest: 'file',
        sandbox_visible: false, expires_at: new Date(Date.now() + 600_000).toISOString(),
      });
    }, 900);
  }

  private pushItem(type: string, payload: Record<string, unknown>, turnId = 'tu_demo', threadId = this.activeThreadId) {
    this.emit({
      jsonrpc: '2.0', method: 'item/completed',
      params: {
        item: {
          id: 'item_' + (++this.cursor), cursor: this.cursor,
          thread_id: threadId, turn_id: turnId,
          type, status: 'completed', payload,
        },
      },
    });
  }

  private reply(id: number | string | undefined, result: unknown) {
    if (id === undefined) return;
    this.emit({ jsonrpc: '2.0', id, result });
  }
  private notify(method: string, params: object) {
    this.emit({ jsonrpc: '2.0', method, params: params as Record<string, unknown> });
  }
  private later(fn: () => void, ms: number) {
    const t = window.setTimeout(fn, ms);
    this.timers.push(t);
  }

  close() { this.timers.forEach(clearTimeout); this.timers = []; this.setState('disconnected'); }
}
