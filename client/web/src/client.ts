import type { ApprovalRequest, AuditEntry, BackgroundTask, ConfigPatch, ConfigView, ContextBreakdown, ExternalGrant, FileEntry, FileDiff, Item, ModelProfile, MonitorSnapshot, PermissionMode, ReasoningEffort, RpcFrame, SkillInfo, Thread, ThreadState, UsageSummary, Workspace } from './types';
import type { Transport, TransportState } from './transport';

interface Pending {
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

export interface UiState {
  connected: TransportState;
  threads: Thread[];
  activeThreadId: string | null;
  activeThread: Thread | null;
  items: Item[];
  workspaces: Workspace[];
  activeWorkspaceId: string;
  skills: SkillInfo[];
  grants: ExternalGrant[];
  fileTree: FileEntry[];
  approvals: ApprovalRequest[];
  pendingTickets: string[];
  backgroundTasks: BackgroundTask[];
  activeTurnId: string | null;
  threadState: string;
  // 会话级设置（发送时随 turn.start 传给 daemon）
  models: ModelProfile[];
  modelId: string;
  reasoning: ReasoningEffort;
  permission: PermissionMode;
  contextUsed: number;
  contextLimit: number;
  contextBreakdown: ContextBreakdown;
  lastCursor: number;
  heartbeatAt: number;
  log: string[];
}

type Listener = (s: UiState) => void;

export class HarnessClient {
  private seq = 0;
  private pending = new Map<number | string, Pending>();
  private unsubMsg: () => void;
  private unsubState: () => void;
  private listeners = new Set<Listener>();
  private booted = false;
  private connectFailed = false;
  private needResync = false;
  private resyncing = false;
  private selectSeq = 0;

  state: UiState = {
    connected: 'disconnected',
    threads: [], activeThreadId: null, activeThread: null, items: [], workspaces: [], activeWorkspaceId: 'ws_main',
    skills: [], grants: [], fileTree: [], approvals: [], pendingTickets: [], backgroundTasks: [], activeTurnId: null,
    threadState: 'idle',
    models: [], modelId: '', reasoning: 'medium', permission: 'default',
    contextUsed: 0, contextLimit: 120000,
    contextBreakdown: { system: 0, tools: 0, messages: 0, mcp: 0, skills: 0 },
    lastCursor: 0, heartbeatAt: Date.now(), log: [],
  };

  constructor(private transport: Transport) {
    this.unsubMsg = transport.onMessage(f => this.onFrame(f));
    this.unsubState = transport.onState(s => {
      const prev = this.state.connected;
      this.patch({ connected: s });
      if (s === 'disconnected' || s === 'error') {
        this.rejectPending(new Error('连接已断开'));
        if (this.booted) this.needResync = true;
      }
      if (s === 'connected' && prev !== 'connected') {
        if (this.booted) {
          if (this.needResync) { this.needResync = false; void this.resync(); }
        } else if (this.connectFailed) {
          // 首次连接失败后传输层自动重连成功：补做初始化
          this.connectFailed = false;
          void this.initSession().then(() => { this.booted = true; })
            .catch(e => this.note('初始化失败：' + String(e)));
        }
      }
    });
  }

  private rejectPending(err: Error) {
    const all = [...this.pending.values()];
    this.pending.clear();
    all.forEach(p => p.reject(err));
  }

  private isOtherThread(params: Record<string, unknown>): boolean {
    const tid = String(params.thread_id ?? '');
    return !!tid && !!this.state.activeThreadId && tid !== this.state.activeThreadId;
  }

  subscribe(cb: Listener) { this.listeners.add(cb); cb(this.state); return () => this.listeners.delete(cb); }

  private patch(p: Partial<UiState>) {
    this.state = { ...this.state, ...p };
    this.listeners.forEach(cb => cb(this.state));
  }
  private note(line: string) {
    this.patch({ log: [line, ...this.state.log].slice(0, 80) });
  }

  async connect() {
    try {
      await this.transport.connect();
      await this.initSession();
      this.booted = true;
    } catch (e) {
      this.connectFailed = true;
      throw e;
    }
  }

  private async initSession() {
    const info = await this.call('initialize', {
      protocol_version: 1,
      client: { name: 'harness-web', version: '0.1.0', os: 'browser' },
      capabilities: ['diff_view', 'file_tree'],
    }) as { protocol_version?: number };
    if (info.protocol_version !== 1) throw new Error('protocol_version mismatch');
    // 多模型配置：老 daemon 没有该字段时降级，不阻塞建连
    try {
      const cfg = await this.configGet();
      this.applyConfig(cfg, false);
    } catch { /* daemon 尚未实现 config.get */ }
    // 技能索引：老 daemon 没有 skill.list 时降级为空列表，输入框 / 菜单不显示
    try {
      this.patch({ skills: await this.skillList() });
    } catch { /* daemon 尚未实现 skill.list */ }
    const threads = await this.call('thread.list', {}) as Thread[];
    this.patch({ threads, activeThreadId: threads[0]?.id ?? null });
    if (threads[0]) await this.selectThread(threads[0].id);
  }

  // 断线重连后补齐状态：重新握手 + 从 lastCursor 续订阅，不丢已有时间线
  private async resync() {
    if (this.resyncing) return;
    this.resyncing = true;
    try {
      const info = await this.call('initialize', {
        protocol_version: 1,
        client: { name: 'harness-web', version: '0.1.0', os: 'browser' },
        capabilities: ['diff_view', 'file_tree'],
      }) as { protocol_version?: number };
      if (info.protocol_version !== 1) throw new Error('protocol_version mismatch');
      const threads = await this.call('thread.list', {}) as Thread[];
      const tid = this.state.activeThreadId ?? threads[0]?.id ?? null;
      this.patch({ threads, activeThreadId: tid });
      if (tid) {
        const [workspaces, grants, backgroundTasks] = await Promise.all([
          this.call('workspace.list', { thread_id: tid }) as Promise<Workspace[]>,
          this.call('scope/grant.list', { thread_id: tid }) as Promise<ExternalGrant[]>,
          this.call('background.list', { thread_id: tid }) as Promise<BackgroundTask[]>,
        ]);
        const wsId = this.state.activeWorkspaceId || workspaces.find(w => w.primary)?.id || 'ws_main';
        const fileTree = await this.call('file.tree', { thread_id: tid, workspace_id: wsId }) as FileEntry[];
        this.patch({ workspaces, grants, fileTree, backgroundTasks });
        await this.call('event.subscribe', { thread_id: tid, after_cursor: this.state.lastCursor });
        this.note(`已重连，从 cursor ${this.state.lastCursor} 续传`);
      }
    } catch (e) {
      this.note('重连同步失败：' + String(e));
    } finally {
      this.resyncing = false;
    }
  }

  // 把 ConfigView 里的模型列表/默认项合并进 UI 状态；keepSelection=true 时保留当前会话已选模型与权限
  private applyConfig(c: ConfigView, keepSelection: boolean) {
    const models = c.models ?? [];
    const currentValid = keepSelection && models.some(m => m.id === this.state.modelId);
    const modelId = currentValid ? this.state.modelId : (c.default_model ?? models[0]?.id ?? '');
    const profile = models.find(m => m.id === modelId);
    const reasoning = currentValid && this.state.reasoning
      ? this.state.reasoning
      : (c.default_reasoning ?? profile?.default_reasoning ?? 'medium');
    this.patch({
      models, modelId, reasoning,
      permission: keepSelection ? this.state.permission : (c.permission_mode ?? this.state.permission),
      contextLimit: profile?.context_limit ?? c.context_limit ?? this.state.contextLimit,
    });
  }

  setModel(id: string) {
    const m = this.state.models.find(x => x.id === id);
    const allowed = m?.reasoning ?? ['minimal', 'low', 'medium', 'high'];
    const reasoning = allowed.includes(this.state.reasoning)
      ? this.state.reasoning
      : (m?.default_reasoning ?? allowed[Math.min(allowed.length - 1, 1)] ?? 'medium');
    this.patch({ modelId: id, reasoning, contextLimit: m?.context_limit ?? this.state.contextLimit });
  }

  setReasoning(r: ReasoningEffort) { this.patch({ reasoning: r }); }

  setPermission(p: PermissionMode) { this.patch({ permission: p }); }

  call(method: string, params?: Record<string, unknown>): Promise<unknown> {
    const id = ++this.seq;
    return new Promise((resolve, reject) => {
      const timer = window.setTimeout(() => {
        if (this.pending.delete(id)) reject(new Error('request timeout: ' + method));
      }, 30_000);
      this.pending.set(id, {
        resolve: v => { window.clearTimeout(timer); resolve(v); },
        reject: e => { window.clearTimeout(timer); reject(e); },
      });
      this.transport.send({ jsonrpc: '2.0', id, method, params });
    });
  }

  private onFrame(frame: RpcFrame) {
    const f = frame as RpcFrame & { id?: number | string; method?: string };
    if (f.id !== undefined && ('result' in f || 'error' in f)) {
      const p = this.pending.get(f.id);
      if (p) {
        this.pending.delete(f.id);
        if ('error' in f && f.error) p.reject(new Error(f.error.message));
        else p.resolve((f as { result: unknown }).result);
        return;
      }
      // 反向请求（审批）的回执：id 即 ticket
      if (typeof f.id === 'string' && this.state.pendingTickets.includes(f.id)) {
        if ('error' in f && f.error) this.note(`审批回执失败：${f.error.message}`);
        this.patch({ pendingTickets: this.state.pendingTickets.filter(t => t !== f.id) });
      }
      return;
    }
    if (!f.method) return;
    const params = ('params' in f ? f.params ?? {} : {}) as Record<string, unknown>;
    switch (f.method) {
      case 'log':
        this.note(String(params.line ?? ''));
        break;
      case 'item/started':
        // 不在这里插入空 item：流式开始时先建空框再填字，视觉上很奇怪。
        // 等第一个 item/delta（或 item/completed）到达时再创建，文本直接原样出现。
        break;
      case 'item/delta': {
        if (this.isOtherThread(params)) break;
        const itemId = String(params.item_id ?? '');
        const item = this.state.items.find(i => i.id === itemId);
        const delta = String(params.delta ?? '');
        if (item) {
          const text = String((item.payload?.text as string) ?? '') + delta;
          this.upsertItem({ ...item, payload: { ...item.payload, text } });
        } else {
          // 首个 delta 直接建 item，payload 就带文本，不出现空框。
          this.upsertItem({ id: itemId, cursor: this.state.lastCursor + 1,
            thread_id: String(params.thread_id ?? ''), type: 'assistant_message',
            status: 'in_progress', payload: { text: delta } });
        }
        break;
      }
      case 'item/completed': {
        if (this.isOtherThread(params)) break;
        const incoming = params.item as Item | undefined;
        if (incoming) this.upsertItem(incoming);
        break;
      }
      case 'thread.state': {
        const next = String(params.state ?? '') as ThreadState;
        const tid = String(params.thread_id ?? '') || this.state.activeThreadId || '';
        const threads = this.state.threads.map(t => (t.id === tid && t.state !== next ? { ...t, state: next } : t));
        const patch: Partial<UiState> = {};
        if (threads.some((t, i) => t !== this.state.threads[i])) patch.threads = threads;
        if (!tid || tid === this.state.activeThreadId) {
          patch.threadState = next;
          if (this.state.activeThread && this.state.activeThread.id === tid) {
            patch.activeThread = { ...this.state.activeThread, state: next };
          }
          this.note(`thread.state → ${next}`);
        }
        this.patch(patch);
        break;
      }
      case 'turn.started': {
        if (this.isOtherThread(params)) break;
        const patch: Partial<UiState> = { activeTurnId: String(params.turn_id ?? '') };
        if (params.context_used_tokens !== undefined) patch.contextUsed = Number(params.context_used_tokens);
        if (params.context_limit !== undefined) patch.contextLimit = Number(params.context_limit);
        if (params.model) patch.modelId = String(params.model);
        if (params.reasoning) patch.reasoning = String(params.reasoning) as ReasoningEffort;
        if (params.context_breakdown) patch.contextBreakdown = params.context_breakdown as ContextBreakdown;
        this.patch(patch);
        break;
      }
      case 'turn.completed':
        if (this.isOtherThread(params)) break;
        if (String(params.turn_id ?? '') === this.state.activeTurnId) this.patch({ activeTurnId: null });
        break;
      case 'background.task': {
        if (this.isOtherThread(params)) break;
        const t = params as unknown as BackgroundTask;
        const tasks = [...this.state.backgroundTasks.filter(x => x.task_id !== t.task_id), t];
        tasks.sort((a, b) => (a.started_at ?? '').localeCompare(b.started_at ?? ''));
        this.patch({ backgroundTasks: tasks });
        this.note(`后台任务 ${t.title} → ${t.state}`);
        break;
      }
      case 'approval.decision': {
        if (this.isOtherThread(params)) break;
        const ticket = String(params.ticket ?? '');
        this.patch({
          approvals: this.state.approvals.filter(a => a.ticket !== ticket),
          pendingTickets: this.state.pendingTickets.filter(t => t !== ticket),
        });
        this.note(`approval ${ticket.slice(0, 18)} → ${params.allow ? 'allow' : 'deny'} by ${String(params.decided_by)}`);
        break;
      }
      case 'server.request/approval':
      case 'server.request/scope': {
        if (this.isOtherThread(params)) break;
        const req = params as unknown as ApprovalRequest;
        this.patch({ approvals: [...this.state.approvals.filter(a => a.ticket !== req.ticket), req],
          threadState: 'waiting_approval' });
        this.note(`反向请求 ${f.method}: ${req.kind === 'scope' ? req.path : req.request?.summary}`);
        break;
      }
      case 'scope.granted':
      case 'scope.revoked': {
        if (this.isOtherThread(params)) break;
        const grants = [...this.state.grants];
        const idx = grants.findIndex(g => g.path === String(params.path));
        if (f.method === 'scope.granted' && idx < 0) {
          grants.push({ key: String(params.path), path: String(params.path), writable: false,
            grant: (params.grant as ExternalGrant['grant']) ?? 'once', ticket: String(params.ticket ?? ''),
            decided_by: 'human(remote)', expires_at: params.expires_at as string });
        } else if (f.method === 'scope.revoked' && idx >= 0) grants.splice(idx, 1);
        this.patch({ grants });
        break;
      }
      case 'file.tree.changed':
        if (this.isOtherThread(params)) break;
        void this.refreshFileTree();
        this.note('file.tree.changed → 重拉目录');
        break;
      case 'heartbeat':
        this.patch({ heartbeatAt: Date.now() });
        break;
      default:
        this.note(`通知 ${f.method}`);
    }
  }

  private upsertItem(item: Item) {
    const items = [...this.state.items];
    const idx = items.findIndex(i => i.id === item.id);
    if (idx >= 0) items[idx] = item; else items.push(item);
    items.sort((a, b) => a.cursor - b.cursor);
    this.patch({ items, lastCursor: Math.max(this.state.lastCursor, item.cursor ?? 0) });
  }

  async selectThread(id: string) {
    const seq = ++this.selectSeq;
    const [workspaces, grants, backgroundTasks] = await Promise.all([
      this.call('workspace.list', { thread_id: id }) as Promise<Workspace[]>,
      this.call('scope/grant.list', { thread_id: id }) as Promise<ExternalGrant[]>,
      this.call('background.list', { thread_id: id }) as Promise<BackgroundTask[]>,
    ]);
    const thread = this.state.threads.find(t => t.id === id) ?? null;
    const activeWorkspaceId = thread?.workspace_id
      ?? (workspaces.find(w => w.primary) ?? workspaces[0])?.id ?? 'ws_main';
    const fileTree = await this.call('file.tree', { thread_id: id, workspace_id: activeWorkspaceId }) as FileEntry[];
    if (seq !== this.selectSeq) return;   // 快速连点：丢弃过期响应
    const modelId = thread?.model || this.state.modelId || this.state.models[0]?.id || '';
    const profile = this.state.models.find(m => m.id === modelId);
    const allowed = profile?.reasoning ?? ['minimal', 'low', 'medium', 'high'];
    const reasoning = thread?.reasoning && allowed.includes(thread.reasoning)
      ? thread.reasoning
      : (profile?.default_reasoning ?? this.state.reasoning);
    this.patch({
      activeThreadId: id, activeThread: thread, workspaces, activeWorkspaceId, grants, fileTree, backgroundTasks,
      items: [], approvals: [], pendingTickets: [], activeTurnId: null, lastCursor: 0,
      modelId, reasoning,
      permission: thread?.permission ?? this.state.permission,
      contextUsed: thread?.context_used_tokens ?? 0,
      contextLimit: thread?.context_limit ?? profile?.context_limit ?? this.state.contextLimit,
      contextBreakdown: thread?.context_breakdown ?? { system: 0, tools: 0, messages: 0, mcp: 0, skills: 0 },
    });
    await this.call('event.subscribe', { thread_id: id, after_cursor: 0 });
  }

  // 新建会话（可指定工作区）并自动切换过去
  async createThread(workspaceId?: string) {
    const wsId = workspaceId || this.state.activeWorkspaceId || 'ws_main';
    const ws = this.state.workspaces.find(w => w.id === wsId);
    await this.call('thread.create', {
      workspaces: ws ? [ws] : [],
      workspace_id: wsId,
      model: this.state.modelId || undefined,
      reasoning: this.state.reasoning,
      permission: this.state.permission,
    });
    const threads = await this.call('thread.list', {}) as Thread[];
    this.patch({ threads });
    const created = [...threads].reverse().find(t => t.workspace_id === wsId) ?? threads[threads.length - 1];
    if (created) await this.selectThread(created.id);
    return created;
  }

  async refreshThreads() {
    const threads = await this.call('thread.list', {}) as Thread[];
    const active = threads.find(t => t.id === this.state.activeThreadId) ?? this.state.activeThread;
    this.patch({ threads, activeThread: active && active.id === this.state.activeThreadId ? active : this.state.activeThread });
  }

  async toggleThreadPin(threadId: string) {
    const t = this.state.threads.find(x => x.id === threadId);
    await this.call('thread.pin', { thread_id: threadId, pinned: !t?.pinned });
    await this.refreshThreads();
  }

  async addWorkspace(path: string, label?: string) {
    const ws = await this.call('workspace.add', { path, label, writable: true }) as Workspace;
    const workspaces = await this.call('workspace.list', {}) as Workspace[];
    this.patch({ workspaces });
    return ws;
  }

  async refreshWorkspaces() {
    const workspaces = await this.call('workspace.list', {}) as Workspace[];
    this.patch({ workspaces });
  }

  async toggleWorkspacePin(id: string) {
    const w = this.state.workspaces.find(x => x.id === id);
    await this.call('workspace.pin', { id, pinned: !w?.pinned });
    await this.refreshWorkspaces();
  }

  setContextLimit(limit: number) {
    this.patch({ contextLimit: limit });
  }

  sendTurn(input: string, cwdWorkspaceId?: string, background = false) {
    return this.call('turn.start', {
      thread_id: this.state.activeThreadId, input, cwd_workspace_id: cwdWorkspaceId,
      background,
      model: this.state.modelId, reasoning: this.state.reasoning, permission: this.state.permission,
      context_limit: this.state.contextLimit,
      client_message_id: `cm_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`,
    });
  }

  steerTurn(turnId: string, instruction: string) {
    return this.call('turn.steer', { thread_id: this.state.activeThreadId, turn_id: turnId, instruction });
  }

  editTurn(turnId: string, input: string) {
    return this.call('turn.edit', { thread_id: this.state.activeThreadId, turn_id: turnId, input });
  }

  cancelTurn(turnId: string) {
    return this.call('turn.cancel', { thread_id: this.state.activeThreadId, turn_id: turnId });
  }

  async refreshBackgroundTasks() {
    const tasks = await this.call('background.list', { thread_id: this.state.activeThreadId }) as BackgroundTask[];
    this.patch({ backgroundTasks: tasks });
  }

  resolveApproval(ticket: string, decision: 'allow' | 'deny', grant: string, writable: boolean) {
    if (this.state.pendingTickets.includes(ticket)) return;   // 防重复提交
    this.patch({ pendingTickets: [...this.state.pendingTickets, ticket] });
    // 反向请求约定：用同一个 id 回 method=approval.resolve。
    this.transport.send({ jsonrpc: '2.0', id: ticket, method: 'approval.resolve',
      params: { ticket, decision, grant, writable } });
    // 兜底：15s 内没收到回执/决策通知就解除 pending，避免卡片永久锁死
    window.setTimeout(() => {
      if (this.state.pendingTickets.includes(ticket)) {
        this.patch({ pendingTickets: this.state.pendingTickets.filter(t => t !== ticket) });
        this.note(`审批 ${ticket.slice(0, 18)} 超时未响应`);
      }
    }, 15_000);
  }

  revokeScope(key: string) {
    return this.call('scope/grant.revoke', { thread_id: this.state.activeThreadId, key });
  }

  async setWorkspace(id: string) {
    this.patch({ activeWorkspaceId: id });
    await this.refreshFileTree();
  }

  async refreshFileTree() {
    const fileTree = await this.call('file.tree', {
      thread_id: this.state.activeThreadId,
      workspace_id: this.state.activeWorkspaceId || 'ws_main',
    }) as FileEntry[];
    this.patch({ fileTree });
  }

  async fileDiff(path: string): Promise<FileDiff> {
    return await this.call('file.diff', { thread_id: this.state.activeThreadId, path }) as FileDiff;
  }

  fileAction(path: string, action: 'revert' | 'delete') {
    return this.call('file.action', { thread_id: this.state.activeThreadId, path, action });
  }

  usageSummary(range: '24h' | '7d' | 'all') {
    return this.call('usage.summary', { range }) as Promise<UsageSummary>;
  }
  monitorSnapshot() {
    return this.call('monitor.snapshot', {}) as Promise<MonitorSnapshot>;
  }
  auditList() {
    return this.call('audit.list', { limit: 100 }) as Promise<AuditEntry[]>;
  }
  skillList() {
    return this.call('skill.list', {}) as Promise<SkillInfo[]>;
  }
  configGet() {
    return this.call('config.get', {}) as Promise<ConfigView>;
  }
  async configSet(patch: ConfigPatch) {
    const cfg = await this.call('config.set', patch as unknown as Record<string, unknown>) as ConfigView;
    this.applyConfig(cfg, true);
    return cfg;
  }

  // 用户手动刷新配置（设置页保存后由调用方触发）
  async reloadConfig() {
    const cfg = await this.configGet();
    this.applyConfig(cfg, true);
    return cfg;
  }

  dispose() { this.unsubMsg(); this.unsubState(); this.listeners.clear(); }
}
