import { h, icon, promptCard, promptAnswers } from './assistant-view.mjs';

const taskButton = (action, label, symbol = '', title = label, extra = '') =>
  `<button type="button" data-task="${action}" aria-label="${h(title)}" title="${h(title)}" ${extra}>${symbol ? icon(symbol, 14) : ''}${h(label)}</button>`;
const rowText = (m) => m.text || (m.files || []).map((f) => f.name).join('、') || '附件';
const short = (m) => `<span class="task-title" title="${h(rowText(m))}">${h(rowText(m))}</span>`;
const taskTime = (m) =>
  new Date(m.ts).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false });
const queued = (q) => q.operation !== 'pending';
const groupTurnActive = (s) => s.target === 'reply' && !!s.groupTurn;
const direct = (s) => groupTurnActive(s) && s.mode === 'direct';
const canMerge = (m, head) =>
  head &&
  !m.discussionState?.match(/^(paused|ended)$/) &&
  ((!m.operation && !head.operation) ||
    (m.operation === 'owner' && head.operation === 'owner' && m.uid === head.uid));
const anchor = (s, id = '') =>
  `data-slot="${h(s.assistantId)}" data-turn="${h(s.groupTurn)}" data-input="${h(id)}"`;

function itemControls(m, index, list, s, head) {
  const up = index > 0,
    down = index < list.length - 1;
  return `<span class="task-actions">
 ${up ? taskButton('top', '置顶') : ''}
 ${up ? taskButton('up', '', 'ArrowUp', '上移') : ''}
 ${down ? taskButton('down', '', 'ArrowDown', '下移') : ''}
 ${direct(s) && canMerge(m, head) ? taskButton('merge', '插入本轮', '', '将这条待投递的消息插入当前群任务') : ''}
 ${taskButton('cancel', '撤回', '', '取消待投递项，保留群消息')}</span>`;
}

function stateLabel(s, active, prompts) {
  if (prompts.length) return prompts[0].kind === 'question' ? '等待回答' : '等待审批';
  if (active.length) {
    if (s.mode === 'queue') return '等待外部会话执行';
    if (s.mode === 'verify') return '核对中';
    return direct(s) ? '执行中' : '投递中';
  }
  if (s.pending) return '待核对';
  if (s.paused) return '已暂停';
  if (!s.registered) return '等待重连';
  if (s.state === 'busy') return '助手忙碌';
  return '空闲';
}

function queueCard(view) {
  const { status: s, active, queue, prompts } = view;
  const list = queue.filter(queued),
    waiting = queue.length - list.length,
    head = active[0];
  const label = stateLabel(s, active, prompts);
  const pending = waiting + prompts.length;
  return `<section class="task-queue" ${anchor(s)}>
 <header><span class="task-icon">${icon('Bot', 19)}</span>
 <strong title="${h(s.name)}">${h(s.name)}</strong>
 ${taskButton(s.paused ? 'resume' : 'pause', s.paused ? '继续投递' : '暂停投递', s.paused ? 'Play' : 'Pause', s.paused ? '继续投递该助手的队列' : '仅暂停后续投递，当前任务继续')}
 </header>
 ${
   head || pending
     ? `<div class="task-now ${pending ? 'attention' : ''}">
 <div><b>${h(label)}</b>
 ${pending ? taskButton('review', `${pending} 项待处理`, 'ChevronRight') : ''}
 ${direct(s) ? taskButton('insert', '插入', 'CornerDownLeft', '补充当前任务，最终回复全群可见') + taskButton('stop', '', 'Square', '停止当前任务') : ''}
 </div>
 ${active.map((m) => `<button type="button" data-task="locate" data-input="${h(m.id)}" title="定位原消息">${short(m)}</button>`).join('')}
 </div>`
     : `<small>${h(label)}</small>`
 }
 <div class="task-count">待投递 ${list.length}<small>${s.paused ? '已暂停 · 仍接收新消息' : s.registered ? '按顺序投递' : '连接后投递'}</small></div>
 <ol>${list
   .map(
     (m, i) => `<li ${anchor(s, m.id)}>
 <div><span class="task-index">${i + 1}</span><button data-task="locate" type="button" title="定位原消息">${short(m)}</button></div>
 <div><small>${h(m.from)} · ${taskTime(m)}${m.discussionState === 'paused' ? ' · 讨论暂停' : ''}</small>
 ${itemControls(m, i, list, s, head)}</div></li>`,
   )
   .join('')}</ol>
 </section>`;
}

function approval(s, m, prompt) {
  const who = m.role === 'bot' ? `${m.from}（${m.by} 的助手）` : m.from;
  const body = prompt
    ? promptCard(prompt)
    : `<section class="prompt-card"><b>${icon('ShieldCheck')}项目操作申请</b><p>允许 ${h(s.name)} 按以下要求执行一次，结果回复本群。</p>
 <pre>${h(rowText(m))}</pre>${m.files?.length ? `<p>${icon('Paperclip')} ${h(m.files.map((f) => f.name).join('、'))}</p>` : ''}
 <div class="prompt-buttons">${taskButton('reject', '拒绝')}${taskButton('approve', '允许本次执行', 'Check')}</div></section>`;
  return `<header>${icon('Bot', 18)}<strong>${h(s.name)}</strong><span>仅你可见</span></header>
 <div class="task-origin">${h(who)} 发起 · ${taskTime(m)}${prompt ? ' · 结果回复本群' : ''}</div>${body}`;
}
export function createGroupTasks({ chat, call, toast, error, arm, locate, show, modal, ic }) {
  const panel = chat.querySelector('#assistantQueues'),
    log = chat.querySelector('#log'),
    notices = chat.querySelector('#groupRequests');
  const views = new Map(),
    versions = new Map(),
    cards = new Map(),
    loading = new Set();
  let lastFocus,
    expanded = false,
    labels = new Map(),
    requests = [],
    seenOrder = '';
  const live = () => chat.isConnected;
  const invoke = (s, op, args = {}) => call('assistant.' + op, { assistantId: s.assistantId, ...args });
  function expand(open = true) {
    expanded = open;
    panel.querySelector('.task-deck').hidden = !expanded;
    const toggle = panel.querySelector('[data-task=toggle]');
    toggle.setAttribute('aria-expanded', String(open));
    toggle.querySelector('span').textContent = open ? '收起队列' : '展开队列';
  }
  function focusCard(slot) {
    const relevant = requests.filter((r) => slot == null || r.status.assistantId === slot);
    if (!relevant.length) return;
    const previous = relevant.findIndex((r) => r.key === lastFocus);
    const item = relevant[(previous + 1) % relevant.length];
    lastFocus = item.key;
    const el = cards.get(item.key);
    if (!el) return;
    el.focus({ preventScroll: true });
    el.scrollIntoView({ block: 'center' });
    el.animate([{ outline: '3px solid #ebae57' }, { outline: '3px solid transparent' }], 950);
  }
  function queuePanel() {
    const visible = [...versions.keys()].map((id) => views.get(id)).filter(Boolean);
    panel.hidden = !visible.length;
    if (!visible.length) {
      panel.replaceChildren();
      return;
    }
    if (!panel.firstChild)
      panel.innerHTML = `<button type="button" data-task="toggle" aria-controls="queueCards">
   ${ic('SlidersHorizontal', 15)}<b>我的队列</b><small></small><em></em><span></span>${ic('ChevronDown', 15)}</button>
   <div id="queueCards" class="task-deck"></div>`;
    const count = visible.reduce((n, v) => n + v.queue.filter(queued).length, 0);
    const running = visible.filter((v) => v.active.length && !v.prompts.length).length;
    panel.querySelector('small').textContent = `本群 ${visible.length} 个助手`;
    panel.querySelector('em').textContent = [
      running && `${running} 执行中`,
      requests.length && `${requests.length} 待处理`,
      `${count} 待投递`,
    ]
      .filter(Boolean)
      .join(' · ');
    const deck = panel.querySelector('.task-deck');
    const html = visible.map(queueCard).join('');
    if (deck._markup !== html) {
      const old = deck.scrollLeft,
        positions = new Map([...deck.children].map((el) => [el.dataset.slot, el.scrollTop]));
      deck.innerHTML = html;
      deck._markup = html;
      deck.scrollLeft = old;
      for (const el of deck.children) el.scrollTop = positions.get(el.dataset.slot) || 0;
    }
    expand(expanded);
  }
  function mount() {
    if (!live()) return;
    for (const node of log.querySelectorAll('article[data-key]')) {
      const key = node.dataset.key,
        html = labels.get(key)?.join('') || '';
      let box = node.querySelector('.task-states');
      if (!box && html) {
        box = document.createElement('div');
        box.className = 'task-states';
        node.querySelector('.content').append(box);
      }
      if (box && box._markup !== html) {
        box.innerHTML = html;
        box._markup = html;
        box.hidden = !html;
      }
    }
    // Keep each form alive across streaming updates and history filters. A
    // prompt can be answered even when its original message isn't loaded.
    for (const req of requests) {
      const target =
        log.querySelector(`article[data-key="${CSS.escape(req.m.id)}"] .content`) ||
        notices.querySelector('.unplaced-requests');
      const el = cards.get(req.key);
      if (el.parentElement !== target) target.append(el);
    }
  }
  function render() {
    if (!live()) return;
    const bottom = log.scrollHeight - log.scrollTop - log.clientHeight < 90;
    labels = new Map();
    requests = [];
    const add = (id, html) => {
      if (!labels.has(id)) labels.set(id, []);
      labels.get(id).push(html);
    };
    for (const [slot, { status: s, active, queue, prompts }] of views) {
      const list = queue.filter(queued);
      for (const m of queue) {
        if (!queued(m)) {
          requests.push({ key: JSON.stringify([slot, 'grant', m.id]), status: s, m });
          continue;
        }
        add(
          m.id,
          `<span class="task-status" ${anchor(s, m.id)}><b>${h(s.name)}</b>${s.paused ? '暂停投递' : '待投递'} · ${list.indexOf(m) + 1}
     ${taskButton('cancel', '撤回')}${taskButton('manage', '管理')}</span>`,
        );
      }
      for (const m of active) {
        add(
          m.id,
          `<span class="task-status ongoing" ${anchor(s, m.id)}><b>${h(s.name)}</b>${h(stateLabel(s, active, prompts))}
    ${direct(s) ? taskButton('insert', '插入') + taskButton('stop', '停止') : ''}</span>`,
        );
      }
      if (active.length && groupTurnActive(s))
        for (const prompt of prompts)
          requests.push({
            key: JSON.stringify([slot, s.groupTurn, prompt.id]),
            status: s,
            m: active[0],
            prompt,
          });
    }
    const keys = new Set(requests.map((r) => r.key));
    for (const [key, el] of cards)
      if (!keys.has(key)) {
        el.remove();
        cards.delete(key);
      }
    for (const req of requests)
      if (!cards.has(req.key)) {
        const el = document.createElement('form');
        el.onsubmit = (e) => e.preventDefault();
        el.className = 'task-private';
        el.tabIndex = -1;
        el.dataset.slot = req.status.assistantId;
        el.dataset.turn = req.status.groupTurn || '';
        el.dataset.input = req.m.id;
        el.innerHTML = approval(req.status, req.m, req.prompt);
        cards.set(req.key, el);
      }
    notices.hidden = !requests.length;
    if (requests.length) {
      if (!notices.firstChild)
        notices.innerHTML = `<button type="button" data-task="review">${icon('ShieldCheck')}<strong></strong><span>仅你可见</span>${icon('ChevronRight')}</button><div class="unplaced-requests"></div>`;
      notices.querySelector('strong').textContent =
        `${requests.length} 项待处理 · ${[...new Set(requests.map((r) => r.status.name))].join('、')}`;
    }
    queuePanel();
    mount();
    if (bottom) log.scrollTop = log.scrollHeight;
  }
  async function loadView(id) {
    if (loading.has(id)) return;
    loading.add(id);
    try {
      while (live() && versions.has(id)) {
        const version = versions.get(id);
        const view = await call('assistant.groupView', { assistantId: id });
        if (!live() || !versions.has(id)) return;
        if (version !== versions.get(id) && view.status.revision !== versions.get(id)) continue;
        if (view.status.assistantId !== id || !view.status.enabled) views.delete(id);
        else
          views.set(id, {
            status: view.status,
            active: view.active || [],
            queue: view.queue || [],
            prompts: (view.prompts || []).filter((p) => direct(view.status) || p.kind === 'approval'),
          });
        render();
        return;
      }
    } catch (e) {
      if (live() && versions.has(id)) {
        versions.delete(id);
        views.delete(id);
        render();
        toast(error(e));
      }
    } finally {
      loading.delete(id);
    }
  }
  function sync(assistants) {
    const next = (assistants || []).filter((s) => s.enabled && s.name);
    const ids = new Set(next.map((s) => s.assistantId));
    const order = JSON.stringify([...ids]);
    const dirty = order !== seenOrder;
    seenOrder = order;
    for (const id of versions.keys())
      if (!ids.has(id)) {
        versions.delete(id);
        views.delete(id);
      }
    for (const s of next) {
      if (versions.get(s.assistantId) === s.revision) continue;
      versions.set(s.assistantId, s.revision);
      void loadView(s.assistantId);
    }
    if (dirty) render();
  }
  function manage(id) {
    if (panel.hidden) return;
    expand(true);
    const card = [...panel.querySelectorAll('.task-queue')].find((el) => el.dataset.slot === id);
    card?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }
  async function act(b) {
    const op = b.dataset.task || b.dataset.do;
    const root = b.closest('[data-slot]'),
      id = b.closest('[data-input]')?.dataset.input;
    if (op === 'toggle') return expand(!expanded);
    if (op === 'review') return focusCard(root?.dataset.slot);
    if (op === 'locate') return locate(id);
    const view = views.get(root?.dataset.slot);
    if (!view) throw Error('助手状态已变化。');
    const { status: s, queue, prompts } = view,
      groupTurn = root.dataset.turn;
    const list = queue.filter(queued),
      index = list.findIndex((m) => m.id === id);
    if (op === 'respond' && (!groupTurnActive(s) || s.groupTurn !== groupTurn))
      throw Error('当前审批或提问已失效。');
    if (['insert', 'stop', 'merge'].includes(op) && (!direct(s) || s.groupTurn !== groupTurn))
      throw Error('当前任务已变化，请重新核对。');
    if (op === 'manage') return manage(s.assistantId);
    if (op === 'insert') return arm(s);
    if (op === 'stop') {
      show(
        '停止当前任务',
        `<p>请求 ${h(s.name)} 停止当前群任务。已完成的修改会保留，后续消息按原队列设置投递。</p>
   <button type="button" class="danger" id="confirmGroupStop">停止执行</button>`,
      );
      modal.querySelector('#confirmGroupStop').onclick = async (e) => {
        e.currentTarget.disabled = true;
        modal.close();
        if (!live()) return;
        try {
          await invoke(s, 'groupStop', { groupTurn });
          if (live()) toast('已请求停止，等待 Codex 确认。');
        } catch (e) {
          if (live()) toast(error(e));
        }
      };
      return;
    }
    if (op === 'pause' || op === 'resume') await invoke(s, 'pause', { paused: op === 'pause' });
    else if (op === 'approve' || op === 'reject')
      await invoke(s, op === 'approve' ? 'approveOperation' : 'rejectOperation', { id });
    else if (op === 'cancel') await invoke(s, 'groupCancel', { id });
    else if (op === 'merge') await invoke(s, 'groupSteer', { groupTurn, id });
    else if (op === 'respond') {
      const el = b.closest('[data-prompt]'),
        prompt = prompts.find((p) => p.id === el.dataset.prompt);
      if (!prompt) throw Error('该请求已经结束。');
      await invoke(s, 'groupRespond', {
        groupTurn,
        id: prompt.id,
        decision: b.dataset.choice,
        answers: promptAnswers(el, prompt),
      });
    } else if (['up', 'down', 'top'].includes(op)) {
      const position = op === 'top' ? 0 : index + (op === 'up' ? -1 : 1);
      if (index < 0 || !list[position]) throw Error('队列已变化，请重新核对。');
      await invoke(s, 'groupMove', { id, position, anchor: list[position].id });
    }
  }
  chat.addEventListener('click', async (e) => {
    const b = e.target.closest('button[data-task], .task-private [data-do="respond"]');
    if (!b) return;
    e.preventDefault();
    e.stopPropagation();
    if (b.disabled) return;
    b.disabled = true;
    try {
      await act(b);
    } catch (e) {
      if (live()) toast(error(e));
    } finally {
      b.disabled = false;
    }
  });
  return { sync, mount, manage };
}
