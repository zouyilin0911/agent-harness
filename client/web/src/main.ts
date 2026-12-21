import './style.css';
import { HarnessClient, type UiState } from './client';
import { MockTransport, WsTransport, type Transport } from './transport';
import type { ApprovalRequest, FileEntry, FileDiff, Item, ModelProfile, ReasoningEffort } from './types';

// ?transport=ws&url=ws://127.0.0.1:19380/ws 切换真实 daemon；默认 mock。
const params = new URLSearchParams(location.search);
const transport: Transport = params.get('transport') === 'ws'
  ? new WsTransport(params.get('url') ?? 'ws://127.0.0.1:19380/ws')
  : new MockTransport();

const app = document.querySelector<HTMLDivElement>('#app')!;
app.innerHTML = `
  <header class="topbar">
    <div class="brand-left">
      <button class="tbtn side-btn" id="btn-side" title="会话列表" aria-label="展开或收起会话列表">☰</button>
      <button class="term-btn" id="btn-terminal" title="打开终端">⌘ <span>终端</span></button>
      <div class="brand"><span class="dot"></span> harness <span class="mode">${transport instanceof MockTransport ? 'MOCK' : 'LIVE'}</span></div>
      <nav class="pages" id="pages" role="tablist" aria-label="页面">
        <button class="page active" role="tab" aria-selected="true" data-page="chat">对话</button>
        <button class="page" role="tab" aria-selected="false" data-page="usage">用量</button>
        <button class="page" role="tab" aria-selected="false" data-page="monitor">监控</button>
        <button class="page" role="tab" aria-selected="false" data-page="audit">审计</button>
        <button class="page" role="tab" aria-selected="false" data-page="settings">设置</button>
      </nav>
    </div>
    <div class="topbar-right">
      <div class="status"><span id="conn-dot" class="conn-dot"></span><span id="conn-text">connecting…</span></div>
      <div class="actions">
        <button class="tbtn" id="btn-open" title="打开（会话操作）">⊞</button>
        <button class="tbtn" id="btn-search" title="查找">⌕</button>
        <button class="tbtn" id="btn-share" title="分享">↗</button>
        <button class="tbtn" id="btn-toggle" title="展开/收起项目文件">▥</button>
      </div>
      <div id="menu" class="menu hidden">
        <button data-act="browser"><span>🌐</span>打开浏览器</button>
        <button data-act="changes"><span>±</span>查看变更</button>
        <div class="menu-sep"></div>
        <div class="menu-label">产物 <span>3</span> ▾</div>
        <button class="artifact" data-act="artifact"><span>📄</span>README.md</button>
        <button class="artifact" data-act="artifact"><span>📄</span>protocol-v1.md</button>
        <button class="artifact" data-act="artifact"><span>📄</span>retry.go</button>
      </div>
    </div>
  </header>
  <main class="layout">
    <aside class="sidebar">
      <div class="side-new">
        <button class="new-chat-btn" id="new-chat" title="新建对话（选择工作区）" aria-label="新建对话" aria-haspopup="menu" aria-expanded="false">
          <span class="new-chat-ico">＋</span><span class="new-chat-text">新建对话</span>
          <span class="new-chat-caret">▾</span>
        </button>
        <div id="newchat-pop" class="newchat-pop hidden" role="menu" aria-label="选择工作区"></div>
      </div>
      <section>
        <div class="sec-title">工作区 <span class="hint">workspace</span>
          <button class="mini-btn" id="ws-add-btn" title="添加工作区" aria-label="添加工作区">＋</button></div>
        <div id="workspaces" class="workspaces"></div>
        <form id="ws-add-form" class="ws-add hidden">
          <input id="ws-add-path" placeholder="/home/me/new-project" aria-label="工作区路径" autocomplete="off" />
          <input id="ws-add-label" placeholder="显示名（可选）" aria-label="工作区显示名" autocomplete="off" />
          <div class="ws-add-actions">
            <button type="submit" class="ws-add-ok">添加</button>
            <button type="button" id="ws-add-cancel">取消</button>
          </div>
        </form>
      </section>
      <section>
        <div class="sec-title">目录外授权 <span class="hint">external scope</span></div>
        <div id="grants" class="grants"></div>
      </section>
      <section class="log-sec">
        <div class="sec-title">事件日志</div>
        <div id="log" class="log"></div>
      </section>
    </aside>
    <section class="center">
      <div id="timeline" class="timeline" role="log" aria-live="polite" aria-label="会话时间线"></div>
      <div id="fileview" class="fileview hidden"></div>
      <div id="terminal" class="terminal hidden">
        <div class="term-head"><span>⌘ 终端 <em id="term-ws">repo</em></span><button id="term-close" title="关闭终端">✕</button></div>
        <div class="term-body" id="term-body"><div class="term-line"><span class="prompt">$</span> <span id="term-cwd">/home/me/repo</span></div>
<div class="term-line dim"># mock 终端：接入 daemon 后由 terminal.exec 提供真实会话</div></div>
        <form id="term-form" class="term-form"><span class="prompt">$</span><input id="term-input" placeholder="输入命令…" autocomplete="off" /></form>
      </div>
      <div id="bgbar" class="bgbar hidden">
        <button id="bgbar-toggle" class="bg-pill" title="展开后台任务">
          <span class="bg-pill-icon">◷</span>
          <span id="bg-pill-text">0 个后台任务运行中</span>
          <span id="bgbar-arrow" class="bgbar-arrow">▴</span>
        </button>
        <div id="bgbar-list" class="bg-list hidden"></div>
      </div>
      <form id="composer" class="composer">
        <div id="skill-menu" class="skill-menu hidden" role="listbox" aria-label="技能列表"></div>
        <textarea id="input" rows="2" aria-label="给 agent 的任务指令" placeholder="给 agent 一个任务…（输入 / 唤起技能，Enter 发送，Shift+Enter 换行）"></textarea>
        <div class="composer-bar">
          <div class="bar-left">
            <button type="button" class="chip" id="chip-branch" title="当前 worktree 分支">
              <span class="chip-ico">⎇</span><span id="chip-branch-text">—</span>
            </button>
            <div class="chip-sel" id="dd-permission"></div>
          </div>
          <div class="bar-right">
            <button type="button" class="ctx-meter" id="ctx-meter" aria-haspopup="dialog" aria-expanded="false" title="查看上下文用量">
              <i class="ctx-ring" id="ctx-ring"></i>
              <span id="ctx-text">0 / 0</span>
            </button>
            <div class="chip-sel" id="dd-reasoning"></div>
            <div class="chip-sel model" id="dd-model"></div>
            <button type="submit" id="send" class="send-main">发送</button>
          </div>
        </div>
        <div id="submit-choice" class="submit-choice hidden" role="menu" aria-label="提交方式">
          <button type="button" id="choice-interrupt" role="menuitem"><b>中断</b><span>中断当前轮，把这条作为新一轮发送</span></button>
          <button type="button" id="choice-steer" role="menuitem"><b>追加</b><span>追加到当前轮，不中断</span></button>
        </div>
      </form>
      <div id="ctx-pop" class="ctx-pop hidden" role="dialog" aria-label="上下文用量"></div>
    </section>
    <aside class="rightbar">
      <div class="file-head">
        <div class="file-head-row">
          <div class="sec-title">项目文件 <span class="hint" id="change-count"></span></div>
          <button class="tbtn" id="btn-folder" title="打开文件夹">▣</button>
        </div>
        <div class="workspace-switch" id="ws-switch"></div>
      </div>
      <div id="filetree" class="filetree" role="tree" aria-label="项目文件"></div>
      <div class="file-legend">
        <span><i class="mark modified"></i>已修改</span>
        <span><i class="mark added"></i>新增</span>
        <span><i class="mark untracked"></i>未跟踪</span>
      </div>
    </aside>
    <section id="pageview" class="pageview hidden">
      <div id="usage-page" class="dpage hidden"></div>
      <div id="monitor-page" class="dpage hidden"></div>
      <div id="audit-page" class="dpage hidden"></div>
      <div id="settings-page" class="dpage hidden"></div>
    </section>
  </main>
`;

const $ = (id: string) => document.getElementById(id)!;
const client = new HarnessClient(transport);

function esc(s: unknown) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]!));
}

// ---------------------------------------------------------------------------
// 左栏
// ---------------------------------------------------------------------------
const wsCollapsed = new Set<string>();

function renderSidebar(s: UiState) {
  // 置顶优先，其余保持原顺序（稳定排序）
  const wsSorted = s.workspaces
    .map((w, i) => ({ w, i }))
    .sort((a, b) => Number(!!b.w.pinned) - Number(!!a.w.pinned) || a.i - b.i)
    .map(x => x.w);
  const box = $('workspaces');
  if (!wsSorted.length) {
    box.innerHTML = '<div class="empty">暂无工作区，点右上角 ＋ 添加</div>';
    return;
  }
  box.innerHTML = wsSorted.map(w => {
    const collapsed = wsCollapsed.has(w.id);
    const threads = s.threads
      .map((t, i) => ({ t, i }))
      .filter(x => (x.t.workspace_id ?? x.t.workspaces?.[0]?.id ?? 'ws_main') === w.id)
      .sort((a, b) => Number(!!b.t.pinned) - Number(!!a.t.pinned) || a.i - b.i)
      .map(x => x.t);
    const threadHtml = threads.length
      ? threads.map(t => `
        <div class="thread ${t.id === s.activeThreadId ? 'active' : ''}" data-id="${esc(t.id)}" role="button" tabindex="0" title="${esc(t.title || t.id)}">
          <span class="thread-state state-${esc(t.state)}"></span>
          <span class="thread-name">${esc(t.title || t.id)}</span>
          <button class="thread-pin ${t.pinned ? 'on' : ''}" data-id="${esc(t.id)}"
            title="${t.pinned ? '取消置顶会话' : '置顶会话'}" aria-label="${t.pinned ? '取消置顶会话' : '置顶会话'}">${t.pinned ? '★' : '☆'}</button>
        </div>`).join('')
      : '<div class="empty ws-empty">暂无会话，点工作区上的 ＋ 新建</div>';
    return `<div class="ws-group ${w.pinned ? 'pinned' : ''}" data-ws="${esc(w.id)}">
      <div class="ws-head">
        <button class="ws-toggle twisty-btn" data-ws="${esc(w.id)}" title="${collapsed ? '展开' : '收起'}" aria-expanded="${!collapsed}">${collapsed ? '▸' : '▾'}</button>
        <span class="ws-label">${esc(w.label)}</span>
        ${w.primary ? '<span class="tag primary">primary</span>' : ''}
        ${!w.writable ? '<span class="tag ro">read-only</span>' : ''}
        ${w.sensitive ? '<span class="tag sens">sensitive</span>' : ''}
        <span class="ws-ops">
          <button class="ws-op ws-pin ${w.pinned ? 'on' : ''}" data-ws="${esc(w.id)}"
            title="${w.pinned ? '取消置顶工作区' : '置顶工作区'}" aria-label="${w.pinned ? '取消置顶工作区' : '置顶工作区'}">${w.pinned ? '★' : '☆'}</button>
          <button class="ws-op ws-new" data-ws="${esc(w.id)}" title="在此工作区新建会话" aria-label="在此工作区新建会话">＋</button>
        </span>
      </div>
      <div class="ws-path" title="${esc(w.path)}">${esc(w.path)}</div>
      ${collapsed ? '' : `<div class="ws-threads">${threadHtml}</div>`}
    </div>`;
  }).join('');

  box.querySelectorAll<HTMLButtonElement>('.ws-toggle').forEach(b => {
    b.onclick = () => {
      const id = b.dataset.ws!;
      if (wsCollapsed.has(id)) wsCollapsed.delete(id); else wsCollapsed.add(id);
      renderSidebar(client.state);
    };
  });
  box.querySelectorAll<HTMLButtonElement>('.ws-pin').forEach(b => {
    b.onclick = ev => { ev.stopPropagation(); void client.toggleWorkspacePin(b.dataset.ws!); };
  });
  box.querySelectorAll<HTMLButtonElement>('.ws-new').forEach(b => {
    b.onclick = ev => {
      ev.stopPropagation();
      wsCollapsed.delete(b.dataset.ws!);
      void client.createThread(b.dataset.ws!)
        .then(() => toast('已新建会话'))
        .catch(e => toast('新建会话失败：' + String(e)));
    };
  });
  box.querySelectorAll<HTMLButtonElement>('.thread-pin').forEach(b => {
    b.onclick = ev => { ev.stopPropagation(); void client.toggleThreadPin(b.dataset.id!); };
  });
  const openThread = (id: string) => {
    document.querySelector('.layout')?.classList.remove('show-left');
    void client.selectThread(id);
  };
  box.querySelectorAll<HTMLElement>('.thread').forEach(row => {
    row.onclick = () => openThread(row.dataset.id!);
    row.onkeydown = ev => {
      if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); openThread(row.dataset.id!); }
    };
  });
}

function renderGrants(s: UiState) {
  $('grants').innerHTML = s.grants.length
    ? s.grants.map(g => `
        <div class="grant">
          <div class="grant-path" title="${esc(g.path)}">${esc(g.path)}</div>
          <div class="grant-meta">
            <span class="tag">${esc(g.grant)}</span>
            <span class="tag">${g.writable ? 'writable' : 'read-only'}</span>
            <button class="revoke" data-key="${esc(g.key)}">撤销</button>
          </div>
        </div>`).join('')
    : '<div class="empty">无临时授权</div>';
  $('grants').querySelectorAll<HTMLButtonElement>('.revoke').forEach(btn => {
    btn.onclick = () => void client.revokeScope(btn.dataset.key!);
  });
}

// ---------------------------------------------------------------------------
// 中栏：时间线 + 内联审批（Codex 把确认放在聊天里）
// ---------------------------------------------------------------------------
function itemText(item: Item): string {
  const p = item.payload ?? {};
  const fmt = (v: unknown) => (typeof v === 'string' ? v : JSON.stringify(v ?? ''));
  switch (item.type) {
    case 'user_message': return String(p.text ?? p.input ?? '');
    case 'assistant_message': case 'reasoning': return String(p.text ?? '');
    case 'tool_call': return `${String(p.tool ?? '')} ${fmt(p.arguments ?? p.args ?? '')}`.trim();
    case 'tool_result': return String(p.content ?? p.text ?? '').slice(0, 400);
    case 'file_change': return `${String(p.path ?? '')}  +${p.additions ?? 0} −${p.deletions ?? 0}`;
    case 'scope_grant': return `授权 ${String(p.path ?? '')}（${p.writable ? '可写' : '只读'}）`;
    case 'approval': return `${p.allow ? '✓ 已批准' : '✕ 已拒绝'} ${String(p.ticket ?? '').slice(0, 16)}`;
    case 'final': return String(p.summary ?? p.text ?? '');
    default: return item.type;
  }
}

// 审批卡片里「同时允许写入」的勾选草稿：DOM 重绘（后台 tick/审批队列变化）时不能丢
const approvalWritable = new Map<string, boolean>();

function approvalCard(a: ApprovalRequest) {
  const isScope = a.kind === 'scope';
  const pending = client.state.pendingTickets.includes(a.ticket);
  const expired = !!a.expires_at && Date.parse(a.expires_at) <= Date.now();
  const locked = pending || expired;
  const checked = approvalWritable.get(a.ticket) ? 'checked' : '';
  const dis = locked ? 'disabled' : '';
  const body = isScope
    ? `<div class="kv"><span>路径</span><code>${esc(a.path)}</code></div>
       <div class="kv"><span>操作</span><b>${esc(a.operation)}</b></div>
       <div class="kv"><span>粒度</span><b>${esc(a.suggest)}</b></div>
       ${a.sandbox_visible === false ? '<div class="warn">沙箱当前看不到该路径（被遮罩），授权后仍可能无法访问。</div>' : ''}
       <label class="check"><input type="checkbox" class="writable" ${checked} ${dis}> 同时允许写入（默认只读）</label>`
    : `<div class="summary">${esc(a.request?.summary)}</div>
       <div class="kv"><span>工具</span><b>${esc(a.request?.tool)}</b></div>
       <div class="kv"><span>风险</span><b class="level-${esc(a.request?.level)}">${esc(a.request?.level)}</b></div>
       <div class="kv"><span>目标</span><code>${esc((a.request?.targets ?? []).join(', '))}</code></div>
       ${a.request?.preview ? `<pre class="preview">${esc(a.request.preview)}</pre>` : ''}
       ${(a.request?.details ?? []).map(d => `<div class="detail">· ${esc(d)}</div>`).join('')}`;
  return `
    <div class="approval ${isScope ? 'scope' : 'action'}" data-ticket="${esc(a.ticket)}">
      <div class="ap-title"><span class="ap-icon">${isScope ? '⚿' : '!'}</span>${isScope ? '目录外访问授权' : '需要确认'}</div>
      ${body}
      <div class="ap-actions">
        <button class="act allow once" data-d="allow" data-g="once" ${dis}>允许一次</button>
        <button class="act allow" data-d="allow" data-g="session" ${dis}>本会话</button>
        <button class="act allow" data-d="allow" data-g="always" ${dis}>30 天</button>
        <button class="act deny" data-d="deny" ${dis}>拒绝</button>
      </div>
      ${expired ? '<div class="warn">该确认已过期，请重新发起任务。</div>'
        : pending ? '<div class="note">正在提交…</div>' : ''}
    </div>`;
}

function wireApprovalButtons(root: HTMLElement) {
  root.querySelectorAll<HTMLInputElement>('.approval .writable').forEach(cb => {
    cb.onchange = () => {
      const ticket = cb.closest<HTMLElement>('.approval')?.dataset.ticket;
      if (ticket) approvalWritable.set(ticket, cb.checked);
    };
  });
  root.querySelectorAll<HTMLButtonElement>('.act').forEach(btn => {
    btn.onclick = () => {
      if (btn.disabled) return;
      const card = btn.closest<HTMLElement>('.approval')!;
      const writable = (card.querySelector('.writable') as HTMLInputElement | null)?.checked ?? false;
      if (approvalWritable.has(card.dataset.ticket!)) approvalWritable.set(card.dataset.ticket!, writable);
      client.resolveApproval(card.dataset.ticket!, btn.dataset.d as 'allow' | 'deny', btn.dataset.g ?? 'once', writable);
    };
  });
}

let lastItemCount = 0;
function renderTimeline(s: UiState) {
  const box = $('timeline');
  // 清理已处理/已移除审批的草稿勾选
  for (const t of [...approvalWritable.keys()]) {
    if (!s.approvals.some(a => a.ticket === t)) approvalWritable.delete(t);
  }
  if (!s.items.length && !s.approvals.length) {
    box.innerHTML = `<div class="blank">
      <div class="blank-mark">⌘</div>
      <h2>开始一个任务</h2>
      <p>输入任务后，事件与确认会内联出现在这里。</p>
      <div class="suggestions">
        <button data-q="列出工作区结构，找出可疑的重试逻辑">列出工作区结构，找出可疑的重试逻辑</button>
        <button data-q="审查 retry.ts 的改动并说明影响">审查 retry.ts 的改动并说明影响</button>
      </div>
    </div>`;
    box.querySelectorAll<HTMLButtonElement>('.suggestions button').forEach(b => {
      b.onclick = () => { ($('input') as HTMLTextAreaElement).value = b.dataset.q!; ($('input') as HTMLTextAreaElement).focus(); };
    });
    lastItemCount = 0;
    applySearchFilter();
    return;
  }
  // 只有用户本来就在底部附近（或消息变多）才自动贴底，避免回看历史时被拽走
  const nearBottom = box.scrollHeight - box.scrollTop - box.clientHeight < 90;
  const grew = s.items.length > lastItemCount;
  // 待确认内联到时间线末尾（Codex 风格）
  const approvalHtml = s.approvals.length
    ? `<div class="inline-approvals"><div class="inline-title">等待你的确认 · ${s.approvals.length}</div>${s.approvals.map(approvalCard).join('')}</div>`
    : '';
  // 每次重绘前先把当前勾选写入草稿，保证即便 DOM 被重建也不丢
  box.querySelectorAll<HTMLElement>('.approval').forEach(card => {
    const ticket = card.dataset.ticket;
    const w = card.querySelector<HTMLInputElement>('.writable');
    if (ticket && w) approvalWritable.set(ticket, w.checked);
  });
  box.innerHTML = s.items.map(i => `
    <div class="item item-${esc(i.type)}">
      <div class="item-head">
        <span class="item-type">${esc(i.type.replace('_', ' '))}</span>
        <span class="cursor">#${i.cursor}</span>
      </div>
      <div class="item-body">${esc(itemText(i))}${i.status === 'in_progress' ? '<span class="running-badge">运行中</span>' : ''}</div>
    </div>`).join('') + approvalHtml;
  wireApprovalButtons(box);
  if (nearBottom || grew || box.scrollHeight <= box.clientHeight + 1) box.scrollTop = box.scrollHeight;
  lastItemCount = s.items.length;
  applySearchFilter();
}

// ---------------------------------------------------------------------------
// 右栏：项目目录树（扁平 path 构建树，带变更标记）
// ---------------------------------------------------------------------------
interface TreeNode { name: string; path: string; children: TreeNode[]; file?: FileEntry; }

function buildTree(files: FileEntry[]): TreeNode[] {
  const root: TreeNode[] = [];
  const dirs = new Map<string, TreeNode>();
  for (const f of files) {
    const parts = f.path.split('/');
    let level = root;
    let prefix = '';
    for (let i = 0; i < parts.length; i++) {
      prefix = prefix ? prefix + '/' + parts[i] : parts[i];
      const isFile = i === parts.length - 1 && f.kind !== 'dir';
      let node = dirs.get(prefix);
      if (!node) {
        node = { name: parts[i], path: prefix, children: [] };
        dirs.set(prefix, node);
        level.push(node);
      }
      if (isFile) node.file = f;
      level = node.children;
    }
  }
  const sort = (nodes: TreeNode[]) => {
    nodes.sort((a, b) => {
      const ad = a.file ? 1 : 0, bd = b.file ? 1 : 0;
      return ad - bd || a.name.localeCompare(b.name);
    });
    nodes.forEach(n => sort(n.children));
  };
  sort(root);
  return root;
}

const collapsed = new Set<string>();
let searchQuery = '';

// 搜索过滤：状态存在 state 外，重绘后自动重新应用（不再随 innerHTML 丢失）
function applySearchFilter() {
  const q = searchQuery.trim().toLowerCase();
  $('filetree').querySelectorAll<HTMLElement>('.tree-row').forEach(row => {
    row.style.display = !q || (row.dataset.path ?? '').toLowerCase().includes(q) ? '' : 'none';
  });
  $('timeline').querySelectorAll<HTMLElement>('.item').forEach(it => {
    it.style.display = !q || (it.textContent ?? '').toLowerCase().includes(q) ? '' : 'none';
  });
}

function renderFileTree(s: UiState) {
  const changed = s.fileTree.filter(f => f.status).length;
  $('change-count').textContent = changed ? `${changed} 个改动` : '';
  const wsList = s.activeThread?.workspaces?.length ? s.activeThread.workspaces : s.workspaces;
  $('ws-switch').innerHTML = wsList.map(w =>
    `<button class="ws-chip ${w.id === s.activeWorkspaceId ? 'active' : ''}" data-id="${esc(w.id)}"
      aria-pressed="${w.id === s.activeWorkspaceId}">${esc(w.label)}</button>`
  ).join('');
  $('ws-switch').querySelectorAll<HTMLButtonElement>('.ws-chip').forEach(b => {
    b.onclick = () => { void client.setWorkspace(b.dataset.id!); };
  });

  const tree = buildTree(s.fileTree);
  const renderNode = (n: TreeNode, depth: number): string => {
    const isDir = !n.file;
    const isCollapsed = collapsed.has(n.path);
    const st = n.file?.status;
    const diff = st ? `<span class="diff">${n.file?.additions ? '+' + n.file.additions : ''}${n.file?.deletions ? '−' + n.file.deletions : ''}</span>` : '';
    const marker = st ? `<i class="mark ${esc(st)}"></i>` : '';
    const ops = !isDir ? `<span class="row-ops">
        ${st ? '<button class="row-op revert" data-act="revert" title="撤销改动">↩</button>' : ''}
        <button class="row-op del" data-act="delete" title="删除文件">✕</button>
      </span>` : '';
    return `<div class="tree-row ${isDir ? 'dir' : 'file'}" role="treeitem" tabindex="0" data-path="${esc(n.path)}"
        ${isDir ? `aria-expanded="${!isCollapsed}"` : ''} style="padding-left:${8 + depth * 14}px">
      <span class="twisty ${isDir ? '' : 'leaf'}">${isDir ? (isCollapsed ? '▸' : '▾') : ''}</span>
      ${isDir ? '<span class="ico dir">▣</span>' : '<span class="ico file">·</span>'}
      <span class="name">${esc(n.name)}</span>${marker}${diff}${ops}
    </div>` + (isDir && !isCollapsed ? n.children.map(c => renderNode(c, depth + 1)).join('') : '');
  };

  const treeEl = $('filetree');
  const prevScroll = treeEl.scrollTop;
  treeEl.innerHTML = tree.map(n => renderNode(n, 0)).join('');
  treeEl.scrollTop = prevScroll;
  treeEl.querySelectorAll<HTMLElement>('.tree-row').forEach(row => {
    const activate = (ev?: Event) => {
      if (ev) {
        const target = ev.target as HTMLElement;
        const op = target.closest<HTMLButtonElement>('.row-op');
        if (op) {
          ev.stopPropagation();
          void client.fileAction(row.dataset.path!, op.dataset.act as 'revert' | 'delete');
          return;
        }
      }
      const p = row.dataset.path!;
      const flat = tree.flatMap(function flatten(x: TreeNode): TreeNode[] { return [x, ...x.children.flatMap(flatten)]; });
      const node = flat.find(n => n.path === p);
      if (node && node.children.length) {
        collapsed.has(p) ? collapsed.delete(p) : collapsed.add(p);
        renderFileTree(client.state);
      } else if (node?.file) {
        void openFileView(p);
      }
    };
    row.onclick = activate;
    row.onkeydown = ev => {
      if (ev.target !== row) return;   // 内部按钮自己处理
      if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); activate(); }
    };
  });
  applySearchFilter();
}

// 文件 diff 预览（VS Code 风格：点目录树文件就地打开）
async function openFileView(path: string) {
  const box = $('fileview');
  box.classList.remove('hidden');
  box.innerHTML = `<div class="fv-head"><span class="fv-title">${esc(path)}</span><button class="fv-close" title="关闭">✕</button></div>
    <div class="fv-body"><div class="fv-loading">读取 diff…</div></div>`;
  (box.querySelector('.fv-close') as HTMLButtonElement).onclick = () => box.classList.add('hidden');
  try {
    const diff: FileDiff = await client.fileDiff(path);
    const lines = diff.hunks.flatMap(h => [
      ...(h.header ? [`<div class="dl hunk">${esc(h.header)}</div>`] : []),
      ...h.lines.map(l => {
        const isHunk = l.startsWith('@@');
        const kind = isHunk ? 'hunk' : l.startsWith('+') ? 'add' : l.startsWith('-') ? 'del' : 'ctx';
        return isHunk
          ? `<div class="dl hunk">${esc(l)}</div>`
          : `<div class="dl ${kind}"><span class="dl-sign">${esc(l.slice(0, 1))}</span>${esc(l.slice(1))}</div>`;
      }),
    ]).join('');
    box.querySelector('.fv-body')!.innerHTML = `
      <div class="fv-stat"><span class="add">+${diff.additions ?? 0}</span> <span class="del">−${diff.deletions ?? 0}</span>
        <span class="fv-actions">
          <button class="fv-op" data-act="revert">↩ 撤销改动</button>
          <button class="fv-op danger" data-act="delete">✕ 删除文件</button>
        </span></div>
      <div class="diff">${lines || '<div class="fv-loading">该文件本轮无改动</div>'}</div>
      ${diff.truncated ? '<div class="fv-note">diff 已截断，完整内容请用 file.read 查看</div>' : ''}`;
    box.querySelectorAll<HTMLButtonElement>('.fv-op').forEach(b => {
      b.onclick = () => void client.fileAction(path, b.dataset.act as 'revert' | 'delete');
    });
  } catch (e) {
    box.querySelector('.fv-body')!.innerHTML = `<div class="fv-note">读取失败：${esc(e)}</div>`;
  }
}

function renderConn(s: UiState) {
  const dot = $('conn-dot');
  dot.className = 'conn-dot conn-' + s.connected;
  const stale = Date.now() - s.heartbeatAt > 45_000;
  $('conn-text').textContent = stale && s.connected === 'connected'
    ? 'daemon 疑似失联' : s.connected;
}

let bgExpanded = false;
const REASONING_LABEL: Record<string, string> = { minimal: '极低', low: '低', medium: '中', high: '高' };
const PERMISSION_LABEL: Record<string, string> = {
  'read-only': '只读', default: '默认权限', auto: '自动授权', full: '完全访问',
};

function fmtTokens(n: number): string {
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1).replace(/\.0$/, '') + 'M';
  if (n >= 1000) return (n / 1000).toFixed(1).replace(/\.0$/, '') + 'k';
  return String(n);
}

// 自定义下拉（替代原生 select）：深色菜单 + 选中勾 + 说明文字
interface DdOption { value: string; label: string; hint?: string; }
let openDropdown: string | null = null;
let ctxPopOpen = false;

function renderDropdown(rootId: string, icon: string, options: DdOption[], value: string, title: string, align: 'left' | 'right' = 'right') {
  const root = $(rootId);
  if (!root) return;
  const open = openDropdown === rootId;
  const sig = JSON.stringify(options) + '#' + value + '#' + open + '#' + title;
  if (root.dataset.sig === sig) return;
  root.dataset.sig = sig;
  root.classList.toggle('open', open);
  const current = options.find(o => o.value === value);
  root.innerHTML = `
    <button type="button" class="chip-dd-btn" aria-haspopup="listbox" aria-expanded="${open}" title="${esc(title)}">
      <span class="chip-ico">${icon}</span>
      <span class="chip-dd-label">${esc(current?.label ?? value)}</span>
      <span class="chip-dd-caret">▾</span>
    </button>
    <div class="dd-menu ${align === 'left' ? 'left' : ''} ${open ? '' : 'hidden'}" role="listbox" aria-label="${esc(title)}">
      ${options.map(o => `<button type="button" class="dd-item ${o.value === value ? 'active' : ''}" role="option" aria-selected="${o.value === value}" data-v="${esc(o.value)}">
        <span class="dd-check">${o.value === value ? '✓' : ''}</span>
        <span class="dd-text">${esc(o.label)}</span>
        ${o.hint ? `<span class="dd-hint">${esc(o.hint)}</span>` : ''}
      </button>`).join('')}
    </div>`;
  (root.querySelector('.chip-dd-btn') as HTMLButtonElement).onclick = ev => {
    ev.stopPropagation();
    openDropdown = openDropdown === rootId ? null : rootId;
    renderComposer(client.state);
  };
  root.querySelectorAll<HTMLButtonElement>('.dd-item').forEach(btn => {
    btn.onclick = ev => {
      ev.stopPropagation();
      openDropdown = null;
      const v = btn.dataset.v!;
      if (rootId === 'dd-permission') {
        client.setPermission(v as import('./types').PermissionMode);
        toast('权限模式：' + (PERMISSION_LABEL[v] ?? v));
      } else if (rootId === 'dd-reasoning') client.setReasoning(v as ReasoningEffort);
      else if (rootId === 'dd-model') client.setModel(v);
      renderComposer(client.state);
    };
  });
}

const CTX_PRESETS: { limit: number; label: string; desc: string }[] = [
  { limit: 128000, label: '128K', desc: '标准' },
  { limit: 256000, label: '256K', desc: '长' },
  { limit: 1000000, label: '1M', desc: '超长' },
];

function renderContextPopover(s: UiState) {
  const pop = $('ctx-pop');
  if (!pop) return;
  pop.classList.toggle('hidden', !ctxPopOpen);
  $('ctx-meter').setAttribute('aria-expanded', String(ctxPopOpen));
  if (!ctxPopOpen) { pop.dataset.sig = ''; return; }
  const limit = Math.max(1, s.contextLimit);
  const used = Math.min(s.contextUsed, limit);
  const bd = s.contextBreakdown ?? { system: 0, tools: 0, messages: 0, mcp: 0, skills: 0 };
  const rows = [
    { key: 'system', label: '系统提示词', color: '#6ba7ff', tokens: bd.system },
    { key: 'tools', label: '工具及子智能体', color: '#4ec27a', tokens: bd.tools },
    { key: 'messages', label: '对话消息', color: '#e8a33d', tokens: bd.messages },
    { key: 'mcp', label: '连接器及 MCP', color: '#b08cf0', tokens: bd.mcp },
    { key: 'skills', label: '技能', color: '#e06c9f', tokens: bd.skills },
  ];
  const idx = CTX_PRESETS.reduce((best, p, i) => Math.abs(p.limit - limit) < Math.abs(CTX_PRESETS[best].limit - limit) ? i : best, 0);
  const preset = CTX_PRESETS[idx];
  const sig = JSON.stringify([limit, used, rows.map(r => r.tokens)]);
  if (pop.dataset.sig === sig) return;
  pop.dataset.sig = sig;
  pop.innerHTML = `
    <div class="ctx-pop-head"><span>上下文用量</span><button type="button" class="ctx-pop-close" title="关闭" aria-label="关闭">✕</button></div>
    <div class="ctx-headline"><b>${(used / limit * 100).toFixed(1)}%</b><span>已使用 ${fmtTokens(used)} / ${fmtTokens(limit)}</span></div>
    <div class="ctx-stack" aria-hidden="true">
      ${rows.map(r => `<i style="width:${(r.tokens / limit * 100).toFixed(2)}%;background:${r.color}"></i>`).join('')}
    </div>
    <div class="ctx-legend">
      ${rows.map(r => `<div class="ctx-row"><i class="ctx-dot" style="background:${r.color}"></i><span class="ctx-row-label">${r.label}</span><span class="ctx-row-val">${(r.tokens / limit * 100).toFixed(1)}%</span></div>`).join('')}
    </div>
    <div class="ctx-divider"></div>
    <div class="ctx-len-title"><b>${preset.label} 上下文 · ${preset.desc}</b><span>${fmtTokens(limit)} tokens</span></div>
    <div class="ctx-slider">
      <input type="range" id="ctx-range" min="0" max="${CTX_PRESETS.length - 1}" step="1" value="${idx}" aria-label="上下文长度" />
      <div class="ctx-stops">${CTX_PRESETS.map((p, i) => `<button type="button" class="ctx-stop ${i === idx ? 'active' : ''}" data-i="${i}">${p.label}</button>`).join('')}</div>
    </div>`;
  (pop.querySelector('.ctx-pop-close') as HTMLButtonElement).onclick = () => {
    ctxPopOpen = false;
    renderContextPopover(client.state);
  };
  const range = pop.querySelector('#ctx-range') as HTMLInputElement;
  range.onchange = () => client.setContextLimit(CTX_PRESETS[Number(range.value)].limit);
  pop.querySelectorAll<HTMLButtonElement>('.ctx-stop').forEach(b => {
    b.onclick = () => client.setContextLimit(CTX_PRESETS[Number(b.dataset.i)].limit);
  });
}

// 右下角主按钮状态机：
//   空闲            → 「发送」
//   运行中 + 无输入 → 「取消」（中断当前轮）
//   运行中 + 有输入 → 「提交」→ 弹出「中断 / 追加」选择
let submitChoiceOpen = false;

function isThreadBusy(s: UiState): boolean {
  return s.threadState === 'running' || s.threadState === 'waiting_approval';
}

function renderSubmitChoice() {
  $('submit-choice').classList.toggle('hidden', !submitChoiceOpen);
}

function closeSubmitChoice() {
  if (!submitChoiceOpen) return;
  submitChoiceOpen = false;
  renderSubmitChoice();
}

function syncSendButton(s: UiState) {
  const btn = $('send') as HTMLButtonElement;
  const input = $('input') as HTMLTextAreaElement;
  const busy = isThreadBusy(s);
  const hasText = input.value.trim().length > 0;
  if (!busy) {
    btn.textContent = '发送';
    btn.classList.remove('danger');
    btn.title = '发送（Enter）';
  } else if (hasText) {
    btn.textContent = '提交';
    btn.classList.remove('danger');
    btn.title = '提交：选择 中断 / 追加';
  } else {
    btn.textContent = '取消';
    btn.classList.add('danger');
    btn.title = '取消当前轮';
  }
  if (!busy || !hasText) closeSubmitChoice();
  renderSubmitChoice();
}

function waitThreadIdle(timeoutMs = 8000): Promise<boolean> {
  return new Promise(resolve => {
    const start = Date.now();
    const tick = () => {
      if (!isThreadBusy(client.state)) return resolve(true);
      if (Date.now() - start > timeoutMs) return resolve(false);
      setTimeout(tick, 60);
    };
    tick();
  });
}

function renderComposer(s: UiState) {
  syncSendButton(s);

  // worktree 分支
  $('chip-branch-text').textContent = s.activeThread?.branch || '—';
  ($('chip-branch') as HTMLButtonElement).title = s.activeThread?.worktree
    ? `worktree: ${s.activeThread.worktree}` : '当前 worktree 分支';

  // 权限模式（自定义下拉）
  renderDropdown('dd-permission', '✓', [
    { value: 'read-only', label: '只读', hint: '仅查看' },
    { value: 'default', label: '默认权限', hint: '删除/执行需确认' },
    { value: 'auto', label: '自动授权', hint: '低风险自动放行' },
    { value: 'full', label: '完全访问', hint: '谨慎使用' },
  ], s.permission, '权限模式', 'left');

  // 模型（来自设置里的多模型列表；未加载时退回单模型）
  const list: { id: string; label: string; hint?: string }[] = s.models.length
    ? s.models.map(m => ({
        id: m.id, label: m.label || m.id,
        hint: `${m.provider ?? ''}${m.context_limit ? ' · ' + fmtTokens(m.context_limit) : ''}`.replace(/^ · /, ''),
      }))
    : [{ id: s.modelId || 'default', label: s.modelId || '未配置模型' }];
  if (s.modelId && !list.some(m => m.id === s.modelId)) list.push({ id: s.modelId, label: s.modelId });
  renderDropdown('dd-model', '◈', list.map(m => ({ value: m.id, label: m.label, hint: m.hint })), s.modelId, '模型', 'right');

  // 推理强度：只显示当前模型支持的档位
  const profile = s.models.find(m => m.id === s.modelId);
  const levels = profile?.reasoning?.length ? profile.reasoning : ['minimal', 'low', 'medium', 'high'];
  const effortHint: Record<string, string> = { minimal: '最快', low: '较快', medium: '均衡', high: '更深思考' };
  renderDropdown('dd-reasoning', '✧',
    levels.map(v => ({ value: v, label: REASONING_LABEL[v] ?? v, hint: effortHint[v] })),
    s.reasoning, '推理强度', 'right');

  // 上下文已用长度
  const used = s.contextUsed, limit = s.contextLimit || 0;
  const pct = limit > 0 ? Math.min(100, Math.round(used / limit * 100)) : 0;
  $('ctx-text').textContent = `${fmtTokens(used)} / ${fmtTokens(limit)}`;
  const ring = $('ctx-ring');
  ring.style.setProperty('--p', pct + '%');
  ring.classList.toggle('warn', pct >= 75 && pct < 90);
  ring.classList.toggle('danger', pct >= 90);
  $('ctx-meter').title = `上下文已用 ${used.toLocaleString('zh-CN')} / ${limit.toLocaleString('zh-CN')} token（${pct}%）`;
}

function renderBackground(s: UiState) {
  const bar = $('bgbar');
  const tasks = s.backgroundTasks;
  const running = tasks.filter(t => t.state === 'running').length;
  bar.classList.toggle('hidden', tasks.length === 0);
  $('bg-pill-text').textContent = running > 0
    ? `${running} 个后台任务运行中`
    : `${tasks.length} 个后台任务已结束`;
  $('bgbar-arrow').textContent = bgExpanded ? '▾' : '▴';
  const list = $('bgbar-list');
  list.classList.toggle('hidden', !bgExpanded);
  if (!bgExpanded) return;
  list.innerHTML = tasks.map(t => `
    <div class="bg-card ${t.state}">
      <div class="bg-card-head">
        <span class="bg-state state-${esc(t.state)}"></span>
        <span class="bg-title">${esc(t.title)}</span>
        <button class="bg-stop ${t.state === 'running' ? '' : 'hidden'}" data-turn="${esc(t.turn_id)}" title="停止任务">■ 停止</button>
        <span class="bg-state-label">${esc(t.state)}</span>
      </div>
      <div class="bg-progress"><i style="width:${Math.round((t.progress ?? 0) * 100)}%"></i></div>
    </div>`).join('');
  list.querySelectorAll<HTMLButtonElement>('.bg-stop').forEach(btn => {
    btn.onclick = ev => { ev.stopPropagation(); void client.cancelTurn(btn.dataset.turn!); };
  });
}

// ---------------------------------------------------------------------------
// 用量 / 监控 / 审计 三个只读页面
// ---------------------------------------------------------------------------
let currentPage: import('./types').PageId = 'chat';
let usageRange: '24h' | '7d' | 'all' = '24h';

const PRICE: Record<string, { in: number; cache: number; out: number }> = {
  'deepseek-v4.1-flash': { in: 1.6, cache: 0.16, out: 4.0 },   // ¥/百万 token，示意价
  'deepseek-v4.1-pro': { in: 8, cache: 0.8, out: 16 },
};
const yuan = (n: number) => '¥' + n.toFixed(3);
const num = (n: number) => n.toLocaleString('zh-CN');

async function renderUsage() {
  const box = $('usage-page');
  box.innerHTML = `<div class="dpage-head"><h2>用量</h2>
    <div class="range-switch">${(['24h','7d','all'] as const).map(r =>
      `<button data-r="${r}" class="${usageRange === r ? 'active' : ''}">${r === '24h' ? '24 小时' : r === '7d' ? '7 天' : '全部'}</button>`).join('')}</div></div>
    <div class="loading">加载用量…</div>`;
  box.querySelectorAll<HTMLButtonElement>('.range-switch button').forEach(b => {
    b.onclick = () => { usageRange = b.dataset.r as typeof usageRange; void renderUsage(); };
  });
  try {
    const u = await client.usageSummary(usageRange);
    const fresh = box.querySelector('.loading');
    if (!fresh) return;   // 已切页
    const uncached = Math.max(0, u.total.prompt_tokens - u.total.cached_tokens);
    // 单价是 ¥/百万 token：按各模型 token 占比加权出混合单价，再对总量只算一次
    const totalTok = Math.max(u.total.total_tokens, 1);
    const blended = u.by_model.reduce((acc, m) => {
      const p = PRICE[m.model] ?? PRICE['deepseek-v4.1-flash'];
      const w = m.total_tokens / totalTok;
      return { in: acc.in + p.in * w, cache: acc.cache + p.cache * w, out: acc.out + p.out * w };
    }, { in: 0, cache: 0, out: 0 });
    const price = u.by_model.length ? blended : PRICE['deepseek-v4.1-flash'];
    const cost = (uncached * price.in + u.total.cached_tokens * price.cache + u.total.completion_tokens * price.out) / 1e6;
    const max = Math.max(...u.trend.map(t => t.total_tokens), 1);
    fresh.outerHTML = `
      <div class="stat-grid">
        <div class="stat-card"><div class="stat-label">总 token</div><div class="stat-value">${num(u.total.total_tokens)}</div><div class="stat-sub">输入 ${num(u.total.prompt_tokens)} · 输出 ${num(u.total.completion_tokens)}</div></div>
        <div class="stat-card"><div class="stat-label">缓存命中率</div><div class="stat-value ${u.cache_hit_rate >= 0.85 ? 'good' : 'warn'}">${(u.cache_hit_rate * 100).toFixed(1)}%</div><div class="stat-sub">命中 ${num(u.total.cached_tokens)} token</div></div>
        <div class="stat-card"><div class="stat-label">估算成本</div><div class="stat-value">${yuan(cost)}</div><div class="stat-sub">按本地单价表估算</div></div>
        <div class="stat-card"><div class="stat-label">调用次数</div><div class="stat-value">${u.by_model.reduce((s,m)=>s+m.calls,0)}</div><div class="stat-sub">${u.by_model.length} 个模型</div></div>
      </div>
      <div class="panel"><div class="panel-title">token 趋势</div>
        <div class="chart">${u.trend.map(t => {
          const h = Math.max(3, Math.round(t.total_tokens / max * 100));
          const ch = Math.max(2, Math.round(t.cached_tokens / max * 100));
          return `<div class="bar-col" title="${esc(t.bucket)}: ${num(t.total_tokens)} token">
            <div class="bar total" style="height:${h}%"></div><div class="bar cached" style="height:${ch}%"></div>
            <span>${esc(t.bucket)}</span></div>`;
        }).join('')}</div>
        <div class="chart-legend"><span><i class="lc total"></i>总量</span><span><i class="lc cached"></i>命中缓存</span></div>
      </div>
      <div class="panel"><div class="panel-title">按模型</div>
        <table class="data-table"><thead><tr><th>模型</th><th>token</th><th>调用</th><th>占比</th></tr></thead><tbody>
        ${u.by_model.map(m => `<tr><td>${esc(m.model)}</td><td>${num(m.total_tokens)}</td><td>${m.calls}</td>
          <td><div class="mini-bar"><i style="width:${Math.round(m.total_tokens / u.total.total_tokens * 100)}%"></i></div></td></tr>`).join('')}
        </tbody></table>
      </div>`;
  } catch (e) { const l = box.querySelector('.loading'); if (l) l.textContent = '加载失败：' + String(e); }
}

async function renderMonitor() {
  const box = $('monitor-page');
  box.innerHTML = `<div class="dpage-head"><h2>监控</h2><span class="hint">实时快照 · 点击刷新</span>
    <button class="mini-btn" id="mon-refresh" style="margin-left:auto">↻</button></div><div class="loading">加载快照…</div>`;
  ($('mon-refresh') as HTMLButtonElement).onclick = () => void renderMonitor();
  try {
    const m = await client.monitorSnapshot();
    const fresh = box.querySelector('.loading');
    if (!fresh) return;
    const maxCalls = Math.max(...m.tools.map(t => t.calls), 1);
    fresh.outerHTML = `
      <div class="stat-grid">
        <div class="stat-card"><div class="stat-label">活跃会话</div><div class="stat-value">${m.threads_active}</div></div>
        <div class="stat-card"><div class="stat-label">运行中后台任务</div><div class="stat-value">${m.background_running}</div></div>
        <div class="stat-card"><div class="stat-label">沙箱后端</div><div class="stat-value sm">${esc(String(m.system.backend))}</div></div>
        <div class="stat-card"><div class="stat-label">运行时长</div><div class="stat-value sm">${Math.floor(Number(m.system.uptime_s)/60)} 分钟</div></div>
      </div>
      <div class="panel"><div class="panel-title">工具调用</div>
        <table class="data-table"><thead><tr><th>工具</th><th>调用</th><th>平均耗时</th><th>错误</th><th>分布</th></tr></thead><tbody>
        ${m.tools.map(t => `<tr><td><code>${esc(t.name)}</code></td><td>${t.calls}</td><td>${t.avg_ms} ms</td>
          <td class="${t.errors ? 'bad' : ''}">${t.errors}</td>
          <td><div class="mini-bar"><i style="width:${Math.round(t.calls/maxCalls*100)}%"></i></div></td></tr>`).join('')}
        </tbody></table>
        <div class="note">工具调用数据来自 calls.jsonl；错误数非零不代表 run 失败。</div>
      </div>
      <div class="panel"><div class="panel-title">系统</div>
        <div class="kv-list">${Object.entries(m.system).map(([k,v]) => `<div class="kv"><span>${esc(k)}</span><code>${esc(v)}</code></div>`).join('')}</div>
      </div>`;
  } catch (e) { const l = box.querySelector('.loading'); if (l) l.textContent = '加载失败：' + String(e); }
}

async function renderAudit() {
  const box = $('audit-page');
  box.innerHTML = `<div class="dpage-head"><h2>审计</h2><span class="hint">审批决策 · 工具调用 · 授权</span></div><div class="loading">加载审计日志…</div>`;
  try {
    const entries = await client.auditList();
    const fresh = box.querySelector('.loading');
    if (!fresh) return;
    const kindLabel: Record<string,string> = { 'approval.decision':'审批', 'tool.call':'工具', 'scope.grant':'授权', 'run.error':'错误' };
    // 按对话分组：有 thread_id 的按 thread 聚合，无 thread_id 的（CLI 历史）归到一组。
    const groups = new Map<string, typeof entries>();
    for (const e of entries) {
      const key = e.thread_id || '';
      if (!groups.has(key)) groups.set(key, []);
      groups.get(key)!.push(e);
    }
    const rowHtml = (e: typeof entries[number]) => {
      const time = new Date(e.at).toLocaleString('zh-CN', { hour12: false });
      return `<div class="audit-row ${esc(e.kind)}">
        <div class="audit-time">${esc(time)}</div>
        <div class="audit-kind k-${esc(e.kind.replace('.','-'))}">${kindLabel[e.kind] ?? e.kind}</div>
        <div class="audit-main">
          <div class="audit-summary">${esc(e.tool ?? '')} ${esc((e.targets ?? []).join(', '))}${e.reason ? ' · ' + esc(e.reason) : ''}</div>
          <div class="audit-meta">
            ${e.category ? `<span class="tag">${esc(e.category)}</span>` : ''}
            ${e.level ? `<span class="tag level-${esc(e.level)}">${esc(e.level)}</span>` : ''}
            ${e.scope ? `<span class="tag">${esc(e.scope)}</span>` : ''}
            ${e.allow !== undefined ? `<span class="tag ${e.allow ? 'ok' : 'no'}">${e.allow ? 'allow' : 'deny'}</span>` : ''}
            ${e.decided_by ? `<span>by ${esc(e.decided_by)}</span>` : ''}
            ${e.grant ? `<span class="tag">${esc(e.grant)}</span>` : ''}
            ${e.duration_ms !== undefined ? `<span>${e.duration_ms} ms</span>` : ''}
          </div>
        </div>
      </div>`;
    };
    fresh.outerHTML = `<div class="panel"><div class="panel-title">最近 ${entries.length} 条 · 按对话分组 · 事实源 calls.jsonl</div>
      ${[...groups.entries()].map(([tid, items]) => {
        const label = tid ? `对话 ${esc(tid.slice(0, 12))}` : '其他 / CLI 历史';
        return `<div class="audit-group">
          <div class="audit-group-head"><span>${label}</span><span class="audit-group-count">${items.length} 条</span></div>
          <div class="audit-list">${items.map(rowHtml).join('')}</div>
        </div>`;
      }).join('')}
    </div>`;
  } catch (e) { const l = box.querySelector('.loading'); if (l) l.textContent = '加载失败：' + String(e); }
}

// ---------------------------------------------------------------------------
// 设置页：多模型编辑草稿（增删改在本地，点保存才写回 daemon）
// ---------------------------------------------------------------------------
let settingsModels: ModelProfile[] = [];
let settingsDefaultIdx = 0;

function readModelDraft() {
  const box = document.getElementById('model-editor');
  if (!box) return;
  box.querySelectorAll<HTMLElement>('.model-row').forEach((row, i) => {
    const m = settingsModels[i];
    if (!m) return;
    row.querySelectorAll<HTMLInputElement | HTMLSelectElement>('[data-f]').forEach(el => {
      const f = el.dataset.f!;
      if (f === 'context_limit') m.context_limit = Number(el.value) || 120000;
      else (m as unknown as Record<string, unknown>)[f] = el.value;
    });
    const rs = (['minimal', 'low', 'medium', 'high'] as const)
      .filter(r => (row.querySelector(`[data-r="${r}"]`) as HTMLInputElement | null)?.checked);
    m.reasoning = rs.length ? rs : ['low', 'medium', 'high'];
    if (!m.default_reasoning || !m.reasoning.includes(m.default_reasoning)) m.default_reasoning = m.reasoning[0];
  });
  const checked = box.querySelector<HTMLInputElement>('input[name="default-model"]:checked');
  if (checked) settingsDefaultIdx = Number(checked.value);
}

function renderModelEditor() {
  const box = document.getElementById('model-editor');
  if (!box) return;
  box.innerHTML = settingsModels.map((m, i) => {
    const rs = new Set(m.reasoning ?? ['low', 'medium', 'high']);
    return `<div class="model-row" data-i="${i}">
      <div class="model-row-head">
        <label class="model-default"><input type="radio" name="default-model" value="${i}" ${i === settingsDefaultIdx ? 'checked' : ''} /> 默认模型</label>
        <code class="model-row-id">${esc(m.id || '新模型')}</code>
        <button type="button" class="mini-btn model-remove" data-i="${i}" title="删除模型">✕</button>
      </div>
      <div class="set-grid">
        <label class="set-field"><span>显示名</span><input data-f="label" value="${esc(m.label ?? '')}" placeholder="DeepSeek V4.1 Flash" /></label>
        <label class="set-field"><span>模型 ID</span><input data-f="id" value="${esc(m.id)}" placeholder="deepseek-v4.1-flash" /></label>
        <label class="set-field"><span>Provider</span><input data-f="provider" value="${esc(m.provider ?? '')}" placeholder="deepseek / anthropic / openai" /></label>
        <label class="set-field"><span>上下文上限 <em>token</em></span><input type="number" data-f="context_limit" value="${m.context_limit ?? 120000}" /></label>
      </div>
      <div class="model-row-foot">
        <div class="reasoning-checks"><span>支持推理强度</span>
          ${(['minimal', 'low', 'medium', 'high'] as const).map(r =>
            `<label class="chk"><input type="checkbox" data-r="${r}" ${rs.has(r) ? 'checked' : ''}/> ${REASONING_LABEL[r]}</label>`).join('')}
        </div>
        <label class="set-field inline"><span>默认强度</span><select data-f="default_reasoning">
          ${(['minimal', 'low', 'medium', 'high'] as const).map(r =>
            `<option value="${r}" ${(m.default_reasoning ?? 'medium') === r ? 'selected' : ''}>${REASONING_LABEL[r]}</option>`).join('')}
        </select></label>
      </div>
    </div>`;
  }).join('') + `<button type="button" id="model-add" class="mini-btn model-add">＋ 添加模型</button>`;

  box.querySelectorAll<HTMLButtonElement>('.model-remove').forEach(btn => {
    btn.onclick = () => {
      readModelDraft();
      const i = Number(btn.dataset.i);
      if (settingsModels.length <= 1) { toast('至少保留一个模型'); return; }
      settingsModels.splice(i, 1);
      if (settingsDefaultIdx === i) settingsDefaultIdx = 0;
      else if (settingsDefaultIdx > i) settingsDefaultIdx--;
      renderModelEditor();
    };
  });
  (box.querySelector('#model-add') as HTMLButtonElement).onclick = () => {
    readModelDraft();
    settingsModels.push({ id: '', label: '', provider: 'deepseek', context_limit: 120000, reasoning: ['low', 'medium', 'high'], default_reasoning: 'medium' });
    renderModelEditor();
  };
  box.querySelectorAll<HTMLInputElement>('input[name="default-model"]').forEach(r => {
    r.onchange = () => { settingsDefaultIdx = Number(r.value); };
  });
}

async function renderSettings() {
  const box = $('settings-page');
  box.innerHTML = `<div class="dpage-head"><h2>设置</h2><span class="hint">改动实时写入 daemon 配置</span></div><div class="loading">加载配置…</div>`;
  try {
    const c = await client.configGet();
    const fresh = box.querySelector('.loading');
    if (!fresh) return;
    settingsModels = (c.models ?? []).map(m => ({ ...m, reasoning: [...(m.reasoning ?? ['low', 'medium', 'high'])] }));
    if (!settingsModels.length) {
      settingsModels = [{
        id: c.default_model ?? '', label: c.default_model ?? '', provider: '', context_limit: c.context_limit ?? 120000,
        reasoning: ['minimal', 'low', 'medium', 'high'], default_reasoning: c.default_reasoning ?? 'medium',
      }];
    }
    settingsDefaultIdx = Math.max(0, settingsModels.findIndex(m => m.id === c.default_model));
    const field = (label: string, key: string, val: string | number, type = 'text', hint = '', step = '1') => `
      <label class="set-field"><span>${label}${hint ? ` <em>${hint}</em>` : ''}</span>
        <input type="${type}" data-key="${key}" value="${esc(val)}" ${type === 'number' ? `step="${step}"` : ''} /></label>`;
    const selectField = (label: string, key: string, val: string, opts: [string, string][], hint = '') => `
      <label class="set-field"><span>${label}${hint ? ` <em>${hint}</em>` : ''}</span>
        <select data-key="${key}">${opts.map(([v, l]) => `<option value="${v}" ${v === val ? 'selected' : ''}>${l}</option>`).join('')}</select></label>`;
    fresh.outerHTML = `
      <div class="set-layout">
        <div class="set-main">
          <div class="panel"><div class="panel-title">模型 <span class="hint">可配置多个，会话框下方切换</span></div>
            <div id="model-editor" class="model-editor"></div>
            <div class="set-grid" style="margin-top:14px">
              ${selectField('默认推理强度', 'default_reasoning', c.default_reasoning ?? 'medium',
                [['minimal', '极低'], ['low', '低'], ['medium', '中'], ['high', '高']])}
              ${field('温度', 'temperature', c.temperature ?? 0.2, 'number', '0-2', '0.1')}
              ${selectField('默认权限', 'permission_mode', c.permission_mode ?? 'default',
                [['read-only', '只读'], ['default', '默认权限'], ['auto', '自动授权'], ['full', '完全访问']])}
              ${selectField('联网搜索', 'web_search', c.web_search ?? 'deepseek',
                [['deepseek', 'deepseek（服务端工具）'], ['off', '关闭']])}
            </div>
            <div class="set-readonly"><span>凭据 / base_url</span><em>不经过客户端，需在 daemon 侧配置</em></div>
          </div>

          <div class="panel"><div class="panel-title">预算与上下文</div>
            <div class="set-grid">
              ${field('最大步数', 'max_steps', c.max_steps ?? 16, 'number')}
              ${field('上下文上限', 'context_limit', c.context_limit ?? 120000, 'number', 'token')}
              ${field('压缩水位', 'compact_at_tokens', c.compact_at_tokens ?? 96000, 'number', 'token')}
              ${field('工具结果裁剪', 'tool_result_chars', c.tool_result_chars ?? 6000, 'number', '字符')}
              ${field('记忆注入预算', 'memory_budget_chars', c.memory_budget_chars ?? 6000, 'number', '字符')}
            </div>
          </div>

          <div class="panel"><div class="panel-title">沙箱与授权</div>
            <div class="set-grid">
              <label class="set-field"><span>沙箱后端</span><select data-key="sandbox_backend">
                ${(c.sandbox_available ?? ['local']).map(b => `<option value="${esc(b)}" ${c.sandbox_backend === b ? 'selected' : ''}>${esc(b)}</option>`).join('')}
              </select></label>
              <label class="set-field switch"><span>自动授权 <em>高危</em></span>
                <input type="checkbox" data-key="auto_approve" ${c.auto_approve ? 'checked' : ''} /></label>
            </div>
            <div class="note">auto_approve 只放行低风险与可回滚动作；删除/执行/软件目录仍需确认。开启会写审计日志。</div>
          </div>

          <div class="set-actions">
            <button id="set-save" class="send-main">保存改动</button>
            <button id="set-reset" class="send-alt">放弃</button>
            <span id="set-status" class="set-status"></span>
          </div>
        </div>

        <div class="set-side">
          <div class="panel"><div class="panel-title">凭据（只读）</div>
            <div class="cred-card">
              <div class="cred-row"><span>状态</span><b class="${c.credentials.configured ? 'ok' : 'bad'}">${c.credentials.configured ? '已配置' : '未配置'}</b></div>
              <div class="cred-row"><span>来源</span><code>${esc(c.credentials.key_source)}</code></div>
              ${c.credentials.masked_tail ? `<div class="cred-row"><span>尾号</span><code>${esc(c.credentials.masked_tail)}</code></div>` : ''}
            </div>
            <div class="warn">api_key 明文永不经过客户端。修改凭据请回 daemon 侧改 <code>config.local.json</code> 或 env 文件（权限 600），不要在这里输入。</div>
          </div>
          <div class="panel"><div class="panel-title">运行时（只读）</div>
            <div class="cred-row"><span>data_dir</span><code>${esc(c.data_dir ?? '')}</code></div>
          </div>
        </div>
      </div>`;

    renderModelEditor();

    ($('set-reset') as HTMLButtonElement).onclick = () => void renderSettings();
    ($('set-save') as HTMLButtonElement).onclick = async () => {
      const status = $('set-status');
      const patch: import('./types').ConfigPatch = {};
      let enablingAuto = false;
      box.querySelectorAll<HTMLInputElement | HTMLSelectElement>('[data-key]').forEach(el => {
        const key = el.dataset.key as keyof typeof patch;
        if (el instanceof HTMLInputElement && el.type === 'checkbox') {
          (patch as Record<string, unknown>)[key] = el.checked;
          if (key === 'auto_approve' && el.checked && !c.auto_approve) enablingAuto = true;
        }
        else if (el instanceof HTMLInputElement && el.type === 'number') (patch as Record<string, unknown>)[key] = Number(el.value);
        else (patch as Record<string, unknown>)[key] = el.value;
      });
      // 多模型列表：先读草稿再校验
      readModelDraft();
      const cleaned = settingsModels
        .map(m => ({
          ...m,
          id: m.id.trim(),
          label: (m.label || m.id).trim() || m.id.trim(),
          provider: m.provider?.trim() || undefined,
        }))
        .filter(m => m.id);
      if (!cleaned.length) { status.textContent = '至少需要一个模型（模型 ID 不能为空）'; status.className = 'set-status bad'; return; }
      const dup = cleaned.find((m, i) => cleaned.findIndex(x => x.id === m.id) !== i);
      if (dup) { status.textContent = `模型 ID 重复：${dup.id}`; status.className = 'set-status bad'; return; }
      const defCandidate = settingsModels[settingsDefaultIdx]?.id?.trim();
      patch.models = cleaned;
      patch.default_model = cleaned.find(m => m.id === defCandidate)?.id ?? cleaned[0].id;
      if (enablingAuto && !window.confirm('开启自动授权会放行低风险与工作区内可回滚动作（删除/执行仍需确认）。确定开启？')) return;
      status.textContent = '保存中…';
      try {
        await client.configSet(patch);
        status.textContent = '✓ 已保存';
        status.className = 'set-status ok';
      } catch (e) { status.textContent = '保存失败：' + String(e); status.className = 'set-status bad'; }
    };
  } catch (e) { const l = box.querySelector('.loading'); if (l) l.textContent = '加载失败：' + String(e); }
}

async function switchPage(page: import('./types').PageId) {
  currentPage = page;
  document.querySelectorAll<HTMLButtonElement>('.page').forEach(b => {
    b.classList.toggle('active', b.dataset.page === page);
    b.setAttribute('aria-selected', String(b.dataset.page === page));
  });
  const pv = $('pageview');
  pv.classList.toggle('hidden', page === 'chat');
  (['usage','monitor','audit','settings'] as const).forEach(p =>
    ($(p + '-page') as HTMLElement).classList.toggle('hidden', p !== page));
  if (page === 'usage') await renderUsage();
  else if (page === 'monitor') await renderMonitor();
  else if (page === 'audit') await renderAudit();
  else if (page === 'settings') await renderSettings();
  else if (page === 'chat') renderTimeline(client.state);
}

// 分区渲染：只重绘发生变化的状态切片（引用比较），避免每条通知整页重绘
let prevState: UiState | null = null;
function render(s: UiState) {
  const prev = prevState;
  prevState = s;
  renderConn(s);
  if (!prev || s.threads !== prev.threads || s.workspaces !== prev.workspaces || s.activeThreadId !== prev.activeThreadId) {
    renderSidebar(s);
  }
  if (!prev || s.grants !== prev.grants) renderGrants(s);
  if (currentPage === 'chat' && (!prev || s.items !== prev.items || s.approvals !== prev.approvals || s.pendingTickets !== prev.pendingTickets)) {
    renderTimeline(s);
  }
  if (!prev || s.fileTree !== prev.fileTree || s.workspaces !== prev.workspaces || s.activeWorkspaceId !== prev.activeWorkspaceId || s.activeThread !== prev.activeThread) {
    renderFileTree(s);
  }
  renderComposer(s);
  renderContextPopover(s);
  renderBackground(s);
  if (!prev || s.log !== prev.log) $('log').innerHTML = s.log.map(l => `<div>${esc(l)}</div>`).join('');
}

client.subscribe(render);
client.connect().catch(e => {
  // 传输层会自动重连；不插致命遮罩，靠状态圆点 + toast 提示
  console.error('connect failed', e);
  toast('连接失败，正在自动重连…');
});

document.querySelectorAll<HTMLButtonElement>('.page').forEach(btn => {
  btn.onclick = () => void switchPage(btn.dataset.page as import('./types').PageId);
});

$('composer').addEventListener('submit', ev => {
  ev.preventDefault();
  const input = $('input') as HTMLTextAreaElement;
  const text = input.value.trim();
  const s = client.state;
  if (isThreadBusy(s)) {
    // 运行中：输入为空 → 按钮是「取消」，中断当前轮；有输入 → 按钮是「提交」，弹 中断/追加 选择
    if (!text) {
      if (s.activeTurnId) void client.cancelTurn(s.activeTurnId);
      return;
    }
    submitChoiceOpen = !submitChoiceOpen;
    renderSubmitChoice();
    return;
  }
  if (!text) return;
  input.value = '';
  closeSkillMenu();
  closeSubmitChoice();
  // 首次发送（daemon 重启后 thread.list 为空）必须先建 thread，
  // 否则 turn.start 带 thread_id=null 被拒，且 void 调用会吞掉错误 → 看似"没反应"。
  void (async () => {
    try {
      if (!client.state.activeThreadId) await client.createThread();
      await client.sendTurn(text);
    } catch (e) {
      toast('发送失败：' + String(e));
      input.value = text; // 失败时把文本还回去，避免丢失
    }
    renderComposer(client.state);
  })();
});

// 运行中「提交」后的选择：「中断」当前轮再发送 / 「追加」到当前轮
$('choice-interrupt').onclick = () => {
  const input = $('input') as HTMLTextAreaElement;
  const text = input.value.trim();
  closeSubmitChoice();
  if (!text) return;
  void (async () => {
    try {
      const turnId = client.state.activeTurnId;
      if (turnId) await client.cancelTurn(turnId);
      // 等当前轮真正收尾（thread.state 离开 running/waiting_approval）再起新一轮，避免并发。
      await waitThreadIdle(8000);
      if (!client.state.activeThreadId) await client.createThread();
      input.value = '';
      closeSkillMenu();
      await client.sendTurn(text);
    } catch (e) {
      toast('中断发送失败：' + String(e));
      input.value = text;
    }
    renderComposer(client.state);
  })();
};
$('choice-steer').onclick = () => {
  const input = $('input') as HTMLTextAreaElement;
  const text = input.value.trim();
  closeSubmitChoice();
  const turnId = client.state.activeTurnId;
  if (!text || !turnId) return;
  void (async () => {
    try {
      await client.steerTurn(turnId, text);
      input.value = '';
      closeSkillMenu();
      toast('已追加到当前轮');
    } catch (e) {
      toast('追加失败：' + String(e));
    }
    renderComposer(client.state);
  })();
};
// 会话框下方工具条：模型 / 推理强度 / 权限走自定义下拉；点上下文打开用量弹层
$('ctx-meter').onclick = ev => {
  ev.stopPropagation();
  ctxPopOpen = !ctxPopOpen;
  openDropdown = null;
  renderComposer(client.state);
  renderContextPopover(client.state);
};
$('chip-branch').onclick = () => {
  const t = client.state.activeThread;
  toast(t?.worktree ? `⎇ ${t.branch ?? '—'} · ${t.worktree}` : '当前会话没有 worktree 信息');
};

// 后台任务条：展开/收起（向上平铺），清掉已完成任务
$('bgbar-toggle').onclick = () => { bgExpanded = !bgExpanded; renderBackground(client.state); };

// ---------------------------------------------------------------------------
// 技能斜杠菜单：在输入框输入 / 或 /关键词 唤起，方向键选择、Enter/Tab 选中
// ---------------------------------------------------------------------------
import type { SkillInfo } from './types';
let skillOpen = false;
let skillMatches: SkillInfo[] = [];
let skillActive = 0;

// 取光标前最后一段 /token：仅当 / 出现在行首或空白之后才视为技能触发
function skillToken(): { token: string; start: number } | null {
  const input = $('input') as HTMLTextAreaElement;
  const caret = input.selectionStart;
  const before = input.value.slice(0, caret);
  const m = before.match(/(^|\s)\/([^\s/]*)$/);
  if (!m) return null;
  return { token: m[2], start: caret - m[2].length - 1 };
}

function closeSkillMenu() {
  skillOpen = false;
  skillMatches = [];
  skillActive = 0;
  $('skill-menu').classList.add('hidden');
}

function renderSkillMenu() {
  const menu = $('skill-menu');
  menu.classList.toggle('hidden', !skillOpen);
  if (!skillOpen) return;
  const sig = JSON.stringify([skillMatches.map(s => s.name), skillActive]);
  if (menu.dataset.sig === sig) return;
  menu.dataset.sig = sig;
  if (!skillMatches.length) {
    menu.innerHTML = '<div class="skill-empty">没有匹配的技能</div>';
    return;
  }
  menu.innerHTML = `<div class="skill-menu-head">技能 <span>↑↓ 选择 · Enter 插入</span></div>` +
    skillMatches.map((s, i) => `
      <button type="button" class="skill-item ${i === skillActive ? 'active' : ''}" role="option" aria-selected="${i === skillActive}" data-name="${esc(s.name)}">
        <span class="skill-ico">✦</span>
        <span class="skill-text"><b>/${esc(s.name)}</b><small>${esc(s.description)}</small></span>
        <span class="skill-meta">v${s.version} · ${esc(s.status)}</span>
      </button>`).join('');
  menu.querySelectorAll<HTMLButtonElement>('.skill-item').forEach((btn, i) => {
    btn.onmouseenter = () => {
      if (skillActive === i) return;
      skillActive = i;
      menu.querySelectorAll<HTMLElement>('.skill-item').forEach((el, j) => {
        el.classList.toggle('active', j === i);
        el.setAttribute('aria-selected', String(j === i));
      });
    };
    btn.onclick = ev => { ev.stopPropagation(); pickSkill(btn.dataset.name!); };
  });
  (menu.querySelector('.skill-item.active') as HTMLElement | null)?.scrollIntoView({ block: 'nearest' });
}

function updateSkillMenu() {
  const t = skillToken();
  if (!t) { closeSkillMenu(); return; }
  const q = t.token.toLowerCase();
  skillMatches = client.state.skills.filter(s =>
    s.name.toLowerCase().includes(q) || s.description.toLowerCase().includes(q));
  if (!skillMatches.length) { closeSkillMenu(); return; }
  skillOpen = true;
  skillActive = Math.min(skillActive, skillMatches.length - 1);
  renderSkillMenu();
}

// 选中：把 /token 替换为 /<skill name> 加一个空格，光标落在后面
function pickSkill(name: string) {
  const input = $('input') as HTMLTextAreaElement;
  const t = skillToken() ?? { token: '', start: input.selectionStart };
  const prefix = input.value.slice(0, t.start);
  const suffix = input.value.slice(input.selectionStart);
  const insert = '/' + name + ' ';
  input.value = prefix + insert + suffix;
  const caret = prefix.length + insert.length;
  input.setSelectionRange(caret, caret);
  closeSkillMenu();
  input.focus();
}

$('input').addEventListener('input', () => { skillActive = 0; updateSkillMenu(); syncSendButton(client.state); });
$('input').addEventListener('click', updateSkillMenu);
$('input').addEventListener('keydown', ev => {
  if (skillOpen) {
    if (ev.key === 'ArrowDown') {
      ev.preventDefault();
      skillActive = (skillActive + 1) % skillMatches.length;
      renderSkillMenu();
      return;
    }
    if (ev.key === 'ArrowUp') {
      ev.preventDefault();
      skillActive = (skillActive - 1 + skillMatches.length) % skillMatches.length;
      renderSkillMenu();
      return;
    }
    if (ev.key === 'Enter' || ev.key === 'Tab') {
      if (skillMatches[skillActive]) {
        ev.preventDefault();
        pickSkill(skillMatches[skillActive].name);
        return;
      }
    }
    if (ev.key === 'Escape') {
      ev.preventDefault();
      closeSkillMenu();
      return;
    }
  }
  if (ev.key === 'Enter' && !ev.shiftKey) {
    ev.preventDefault();
    // 运行中空输入按 Enter 不应触发「取消」中断，只在有输入时才提交。
    const text = ($('input') as HTMLTextAreaElement).value.trim();
    if (!text && isThreadBusy(client.state)) return;
    ($('composer') as HTMLFormElement).requestSubmit();
  }
});

// 添加工作区
const wsAddForm = $('ws-add-form') as HTMLFormElement;
let newChatOpen = false;
function renderNewChatPop() {
  const pop = $('newchat-pop');
  pop.classList.toggle('hidden', !newChatOpen);
  ($('new-chat') as HTMLButtonElement).setAttribute('aria-expanded', String(newChatOpen));
  if (!newChatOpen) return;
  const wsSorted = [...client.state.workspaces]
    .map((w, i) => ({ w, i }))
    .sort((a, b) => Number(!!b.w.pinned) - Number(!!a.w.pinned) || a.i - b.i)
    .map(x => x.w);
  pop.innerHTML = `<div class="newchat-pop-title">选择工作区</div>` + (wsSorted.length
    ? wsSorted.map(w => `
      <button class="newchat-ws ${w.id === client.state.activeWorkspaceId ? 'current' : ''}" data-ws="${esc(w.id)}" role="menuitem">
        <span class="nc-ico">▣</span>
        <span class="nc-text"><b>${esc(w.label)}</b><small>${esc(w.path)}</small></span>
        ${w.id === client.state.activeWorkspaceId ? '<span class="nc-tag">当前</span>' : ''}
      </button>`).join('')
    : '<div class="empty">暂无工作区，请先添加</div>');
  pop.querySelectorAll<HTMLButtonElement>('.newchat-ws').forEach(btn => {
    btn.onclick = ev => {
      ev.stopPropagation();
      const wsId = btn.dataset.ws!;
      newChatOpen = false;
      renderNewChatPop();
      void client.createThread(wsId)
        .then(() => toast(`已在 ${btn.querySelector('b')?.textContent ?? '工作区'} 新建对话`))
        .catch(e => toast('新建对话失败：' + String(e)));
    };
  });
}

$('new-chat').onclick = ev => {
  ev.stopPropagation();
  newChatOpen = !newChatOpen;
  renderNewChatPop();
};

$('ws-add-btn').onclick = () => {
  wsAddForm.classList.toggle('hidden');
  if (!wsAddForm.classList.contains('hidden')) {
    ($('ws-add-path') as HTMLInputElement).focus();
  }
};
$('ws-add-cancel').onclick = () => {
  wsAddForm.reset();
  wsAddForm.classList.add('hidden');
};
wsAddForm.addEventListener('submit', ev => {
  ev.preventDefault();
  const pathInput = $('ws-add-path') as HTMLInputElement;
  const labelInput = $('ws-add-label') as HTMLInputElement;
  const path = pathInput.value.trim();
  if (!path) { toast('请输入工作区路径'); pathInput.focus(); return; }
  void client.addWorkspace(path, labelInput.value.trim() || undefined)
    .then(ws => {
      wsAddForm.reset();
      wsAddForm.classList.add('hidden');
      toast(`已添加工作区 ${ws.label}`);
    })
    .catch(e => toast('添加工作区失败：' + String(e)));
});

// ---------------------------------------------------------------------------
// 顶栏交互：打开（菜单）/ 查找 / 分享 / 展开 / 文件夹 / 终端
// ---------------------------------------------------------------------------
const menu = $('menu');
const toggleMenu = (show?: boolean) => menu.classList.toggle('hidden', show === undefined ? undefined : !show);
$('btn-open').onclick = ev => { ev.stopPropagation(); toggleMenu(); };
document.addEventListener('click', ev => {
  const t = ev.target as HTMLElement;
  if (!t.closest('#composer') && skillOpen) closeSkillMenu();
  if (!t.closest('#new-chat, #newchat-pop') && newChatOpen) { newChatOpen = false; renderNewChatPop(); }
  if (!t.closest('#menu, #btn-open')) toggleMenu(false);
  // 窄屏抽屉：点侧栏外部收起
  if (document.querySelector('.layout.show-left') && !t.closest('.sidebar, #btn-side')) {
    document.querySelector('.layout')?.classList.remove('show-left');
  }
  // 自定义下拉 / 上下文弹层：点外部关闭
  let needsComposer = false;
  if (openDropdown && !t.closest('.chip-sel')) {
    openDropdown = null;
    needsComposer = true;
  }
  if (ctxPopOpen && !t.closest('#ctx-pop, #ctx-meter')) {
    ctxPopOpen = false;
    renderContextPopover(client.state);
  }
  if (submitChoiceOpen && !t.closest('#submit-choice, #send')) closeSubmitChoice();
  if (needsComposer) renderComposer(client.state);
});
document.addEventListener('keydown', ev => {
  if (ev.key !== 'Escape') return;
  if (skillOpen) closeSkillMenu();
  if (newChatOpen) { newChatOpen = false; renderNewChatPop(); }
  if (submitChoiceOpen) closeSubmitChoice();
  if (openDropdown || ctxPopOpen) {
    openDropdown = null;
    ctxPopOpen = false;
    renderComposer(client.state);
    renderContextPopover(client.state);
  }
});

const toast = (msg: string) => {
  const el = document.createElement('div');
  el.className = 'toast';
  el.setAttribute('role', 'status');
  el.setAttribute('aria-live', 'polite');
  el.textContent = msg;
  document.body.appendChild(el);
  window.setTimeout(() => el.remove(), 2200);
};

menu.querySelectorAll<HTMLButtonElement>('[data-act]').forEach(btn => {
  btn.onclick = () => {
    const act = btn.dataset.act!;
    toggleMenu(false);
    if (act === 'browser') toast('接入 daemon 后：在系统浏览器打开项目预览');
    else if (act === 'changes') { toast('已定位到变更文件'); $('filetree').querySelector('.mark')?.scrollIntoView({ block: 'center' }); }
    else if (act === 'artifact') toast(`打开产物：${btn.textContent?.trim()}`);
  };
});

let searchOpen = false;
$('btn-search').onclick = () => {
  searchOpen = !searchOpen;
  let bar = document.getElementById('searchbar');
  if (searchOpen && !bar) {
    bar = document.createElement('div');
    bar.id = 'searchbar';
    bar.className = 'searchbar';
    bar.innerHTML = '⌕ <input id="search-input" aria-label="查找会话、文件、时间线" placeholder="查找会话、文件、时间线…" autocomplete="off" /> <button id="search-close" title="关闭查找">✕</button>';
    document.querySelector('.center')!.prepend(bar);
    (bar.querySelector('#search-close') as HTMLButtonElement).onclick = () => $('btn-search').click();
    (bar.querySelector('#search-input') as HTMLInputElement).oninput = ev => {
      searchQuery = (ev.target as HTMLInputElement).value;
      applySearchFilter();
    };
    (bar.querySelector('#search-input') as HTMLInputElement).focus();
  } else if (!searchOpen && bar) {
    bar.remove();
    searchOpen = false;
    searchQuery = '';
    applySearchFilter();
  }
};

$('btn-share').onclick = () => {
  const url = location.href;
  if (navigator.clipboard) void navigator.clipboard.writeText(url).then(() => toast('已复制会话链接'));
  else toast('分享：' + url);
};

let rightCollapsed = false;
const layoutEl = document.querySelector('.layout') as HTMLElement;
// 窄视口默认收起右栏，避免中间栏被压扁
if (window.innerWidth <= 920) {
  rightCollapsed = true;
  layoutEl.classList.add('no-right');
  ($('btn-toggle') as HTMLButtonElement).title = '展开项目文件';
}
$('btn-toggle').onclick = () => {
  rightCollapsed = !rightCollapsed;
  layoutEl.classList.toggle('no-right', rightCollapsed);
  ($('btn-toggle') as HTMLButtonElement).title = rightCollapsed ? '展开项目文件' : '收起项目文件';
};

// 窄视口：左栏改为抽屉，☰ 开关
$('btn-side').onclick = () => layoutEl.classList.toggle('show-left');

$('btn-folder').onclick = () => toast('接入 daemon 后：在文件管理器打开工作区目录');

// 终端
const term = $('terminal');
const termBody = $('term-body');
$('btn-terminal').onclick = () => {
  const opening = term.classList.contains('hidden');
  term.classList.toggle('hidden', !opening);
  if (opening) {
    ($('term-input') as HTMLInputElement).focus();
    const ws = client.state.workspaces.find(w => w.primary);
    $('term-ws').textContent = ws?.label ?? 'repo';
    $('term-cwd').textContent = ws?.path ?? '/home/me/repo';
  }
};
$('term-close').onclick = () => term.classList.add('hidden');
$('term-form').addEventListener('submit', ev => {
  ev.preventDefault();
  const input = $('term-input') as HTMLInputElement;
  const cmd = input.value.trim();
  if (!cmd) return;
  input.value = '';
  termBody.insertAdjacentHTML('beforeend',
    `<div class="term-line"><span class="prompt">$</span> ${esc(cmd)}</div>` +
    `<div class="term-line dim">mock：接入 daemon 后由 terminal.exec 执行并流式返回</div>`);
  termBody.scrollTop = termBody.scrollHeight;
});

// 心跳失联提示 + 审批过期重绘（状态变化时才触发时间线重绘，不打扰用户）
let lastExpiredSig = '';
window.setInterval(() => {
  renderConn(client.state);
  const approvals = client.state.approvals;
  if (!approvals.length) { lastExpiredSig = ''; return; }
  const sig = approvals
    .filter(a => a.expires_at && Date.parse(a.expires_at) <= Date.now())
    .map(a => a.ticket).join(',');
  if (sig !== lastExpiredSig) {
    lastExpiredSig = sig;
    if (currentPage === 'chat') renderTimeline(client.state);
  }
}, 1000);
