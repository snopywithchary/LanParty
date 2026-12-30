import { connectDesktop } from './desktop-bridge.mjs';
import {
  button,
  h,
  sidebar,
  heading,
  skeleton,
  entry,
  promptCard,
  promptAnswers,
  queueView,
  selectors,
  icon,
} from './assistant-view.mjs';
import { configure, values } from './assistant-settings.mjs';

const $ = (s) => document.querySelector(s),
  dialog = $('#editor');
let native,
  selection = { key: '', id: null },
  groups = [],
  destination = -1,
  config = null,
  models = [],
  detail = null;
let history = null,
  busy = false,
  pending = false,
  timer,
  noticeTimer,
  lastTab = '',
  lastPrompt = '',
  sending = false;
let saving = false;
const drafts = new Map(),
  ident = (v = selection) => v.key + '/' + v.id;
const group = () => groups.find((g) => g.key === selection.key);
const status = () => group()?.assistants.find((a) => a.assistantId === selection.id);
const call = (method, data = {}, where = selection) =>
  native.call('assistant.' + method, { ...data, assistantId: where.id }, where.key);
function error(e) {
  notice(e?.message || String(e));
}
function notice(text) {
  const box = $('#toast');
  box.textContent = text;
  box.classList.add('on');
  clearTimeout(noticeTimer);
  noticeTimer = setTimeout(() => box.classList.remove('on'), 5000);
}
function html(selector, value) {
  const node = $(selector);
  if (node.rendered !== value) {
    node.innerHTML = value;
    node.rendered = value;
  }
}
const input = () => $('#local-input');
function setSelection(next) {
  if (ident(next) === ident()) return;
  if (dialog.open) dialog.close();
  selection = next;
  config = null;
  models = [];
  detail = null;
  history = null;
  lastPrompt = '';
  lastTab = '';
  input().value = drafts.get(ident())?.text || '';
}
function draft() {
  const id = ident();
  if (!drafts.has(id)) drafts.set(id, { text: '', files: [] });
  return drafts.get(id);
}
function showFiles() {
  html(
    '.file-list',
    draft()
      .files.map((f, i) => button('drop', f.name, 'X', '', 'data-index="' + i + '"', '移除 ' + f.name))
      .join(''),
  );
}
function displayTimeline(s) {
  const feed = $('.turn-feed');
  const current = history?.entries || detail?.events || [];
  const tab = ident() + '/' + (history ? 'history' : 'now');
  const bottom = tab !== lastTab || feed.scrollHeight - feed.scrollTop - feed.clientHeight < 72;
  const open = new Set([...feed.querySelectorAll('details[open]')].map((e) => e.dataset.key));
  const warning = s?.blocked || s?.state === 'error' || (s?.pending && s?.state !== 'busy');
  const message = !s
    ? '<div class="turn-empty">' +
      icon('Bot', 44) +
      '<h2>在本群创建助手</h2><p>每个助手拥有独立的会话、授权和任务队列。</p>' +
      button('new', '新建助手', 'Plus', 'primary', '', '新建助手') +
      '</div>'
    : !current.length
      ? '<div class="turn-empty">' +
        icon('Bot', 38) +
        '<h2>' +
        h(history ? '暂无历史记录' : s.name) +
        '</h2><p>' +
        h(
          history
            ? '此会话还没有可读的轮次。'
            : warning
              ? ''
              : s.detail || '群内点名会自动回复，直接输入仅在本机显示。',
        ) +
        '</p></div>'
      : '';
  const log = current
    .map((e, i) => {
      if (!history && warning && i === current.length - 1 && e.kind === 'error' && e.text === s.detail)
        return '';
      if (
        e.kind === 'text' &&
        ['answer', 'localDone'].includes(current[i + 1]?.kind) &&
        e.text.trim() === current[i + 1].text.trim()
      )
        return '';
      return entry(e, i, !!history).replace('<details ', '<details data-key="' + i + '" ');
    })
    .join('');
  const more = history?.next ? button('moreHistory', '加载更早的记录', 'History') : '';
  html(
    '.turn-feed',
    more +
      message +
      log +
      (warning
        ? '<div class="turn-error">' +
          h(s.detail) +
          ' ' +
          (s.enabled && !s.pending
            ? button('retry', s.writerBusy ? '重试原会话' : '恢复队列', 'RotateCw', 'secondary')
            : '') +
          '</div>'
        : ''),
  );
  if (tab === lastTab)
    for (const el of feed.querySelectorAll('details')) if (open.has(el.dataset.key)) el.open = true;
  if (bottom) feed.scrollTop = feed.scrollHeight;
  lastTab = tab;
  const ids = (detail?.prompts || []).map((p) => p.id).join('/');
  if (ids !== lastPrompt || !ids) {
    html('.turn-prompts', (detail?.prompts || []).map(promptCard).join(''));
    lastPrompt = ids;
  }
}
function render() {
  const g = group(),
    s = detail?.status || status();
  html('.studio-groups', sidebar(groups, selection));
  html('.studio-head', heading(s, g, history));
  $('.studio-head').dataset.activeGroup = selection.key;
  $('.studio-main').classList.toggle('unbound', !s);
  $('.studio-main').classList.toggle('history', !!history);
  html('.studio-queue', queueView(s, detail?.queue || []));
  displayTimeline(s);
  const disabled = !s?.enabled || !!history;
  $('.composer').hidden = disabled;
  if (disabled) return;
  const direct = s.mode === 'direct' && ['local', 'reply'].includes(s.target);
  const send = s.paused || s.state === 'busy' || s.queued ? '排队' : '发送';
  html(
    '.quick',
    config ? selectors(config, models) + button('models', '', 'RotateCw', '', '', '读取可用模型') : '',
  );
  for (const field of document.querySelectorAll('.quick select')) field.disabled = !s.registered || saving;
  html(
    '.send-tools',
    (direct ? button('steer', '插入', 'CornerDownLeft', 'secondary', '', 'Ctrl+Enter 插入当前轮') : '') +
      (s.mode === 'direct' ? button('stop', '停止', 'Square', 'danger') : '') +
      button('local', send, 'SendHorizontal', 'primary'),
  );
  if (sending) for (const b of document.querySelectorAll('.send-tools button')) b.disabled = true;
  $('#hint').textContent = direct ? 'Shift+Enter 换行 · Ctrl+Enter 插入' : 'Shift+Enter 换行';
  $('#target').textContent =
    direct && s.target === 'reply'
      ? '插入内容会影响本轮群回复，排队输入仅本机可见。'
      : '本机输入仅本人可见，可手动分享结果。';
  showFiles();
}

function schedule() {
  pending = true;
  if (!timer && !busy)
    timer = setTimeout(() => {
      timer = null;
      void refresh();
    }, 65);
}
async function refresh() {
  if (busy) {
    pending = true;
    return;
  }
  busy = true;
  pending = false;
  try {
    const view = await native.call('assistant.list');
    groups = view.groups;
    const t = view.target;
    if (t.revision !== destination && !dialog.open) {
      destination = t.revision;
      const g = groups.find((x) => x.key === t.key) || groups[0];
      const selected =
        g?.assistants.find((a) => a.assistantId === t.assistantId) ||
        g?.assistants.find((a) => a.assistantId === selection.id) ||
        g?.assistants[0];
      setSelection({ key: g?.key || '', id: selected?.assistantId ?? null });
    }
    if (!group() || !status()) {
      const g = group() || groups[0];
      setSelection({
        key: g?.key || '',
        id: g?.assistants[0]?.assistantId ?? null,
      });
    }
    const where = selection;
    if (status()) {
      const snap = await call('studio', {}, where);
      const cfg = config || (await call('binding', {}, where));
      if (where !== selection) return;
      detail = snap;
      config = cfg;
    } else {
      detail = null;
      config = null;
    }
    render();
  } catch (e) {
    error(e);
    setTimeout(schedule, 1500);
  } finally {
    busy = false;
    if (pending) schedule();
  }
}

function simple(title, content, run, label = '确定', danger = false) {
  dialog.className = '';
  dialog.innerHTML = `<header><h2>${h(title)}</h2>${button('close', '', 'X', 'tiny', '', '关闭')}</header><form id="confirm">${content}<p class="problem" role="alert"></p><div class="buttons"><span class="spacer"></span>${button('close', '取消', '', 'secondary')}<button type="submit" class="${danger ? 'danger solid' : 'primary'}">${h(label)}</button></div></form>`;
  dialog.showModal();
  const form = $('#confirm');
  form.onsubmit = async (e) => {
    e.preventDefault();
    const btn = form.querySelector('button[type=submit]');
    if (btn.disabled) return;
    btn.disabled = true;
    try {
      await run(new FormData(form));
      if (form.isConnected) dialog.close();
      schedule();
    } catch (err) {
      form.querySelector('.problem').textContent = err.message;
    } finally {
      btn.disabled = false;
    }
  };
}
async function settings(key, create) {
  const g = groups.find((g) => g.key === key);
  if (!g) throw Error('请先加入群聊。');
  const where = create ? { key, id: await native.call('assistant.new', {}, key) } : selection;
  await configure({
    dialog,
    call: (op, data) => call(op, data, where),
    group: g,
    status: create ? null : status(),
    models: create ? [] : models,
    onSave: async (removed, copiedTurns) => {
      config = null;
      history = null;
      setSelection({ key, id: removed ? null : where.id });
      await refresh();
      if (copiedTurns === 0) notice('已创建独立会话。来源没有可导入的文字，新会话将从空白开始。');
      else if (copiedTurns > 0) notice('已创建独立会话，首次本机提问时将带入 ' + copiedTurns + ' 轮问答。');
    },
  });
}
function readData(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () =>
      resolve({
        name: file.name,
        type: file.type,
        data: reader.result.split(',')[1],
      });
    reader.onerror = () => reject(Error('读取附件失败，请重新选择。'));
    reader.readAsDataURL(file);
  });
}
function addFiles(files, where) {
  if (where !== selection) return;
  const d = draft(),
    all = [...d.files, ...files];
  if (all.length > 6 || all.reduce((n, f) => n + f.size, 0) > 50 * 1024 * 1024)
    throw Error('每条输入最多 6 个文件，共 50 MiB。');
  d.files = all;
  showFiles();
}
async function send(op) {
  if (sending || !detail?.status.enabled || history) return;
  const d = draft(),
    text = input().value,
    attachments = d.files,
    where = selection,
    taskToken = detail.status.taskToken;
  if (!text.trim() && !attachments.length) return;
  sending = true;
  render();
  try {
    const files = await Promise.all(attachments.map(readData));
    await call(op, { text, files, taskToken: op === 'steer' ? taskToken : undefined }, where);
    if (d.text === text) {
      d.text = '';
      if (where === selection) input().value = '';
    }
    d.files = d.files.filter((f) => !attachments.includes(f));
  } finally {
    sending = false;
    for (const b of document.querySelectorAll('.send-tools button')) b.disabled = false;
    schedule();
  }
}

async function action(b) {
  const op = b.dataset.do,
    where = selection,
    invoke = (op, data) => call(op, data, where);
  const id = b.closest('[data-item]')?.dataset.item,
    taskToken = detail?.status.taskToken,
    list = detail?.queue || [];
  const pos = list.findIndex((m) => m.id === id);
  const selected = list[pos],
    groupKey = b.closest('[data-group]')?.dataset.group || where.key;
  switch (op) {
    case 'close':
      dialog.close();
      return;
    case 'select':
      setSelection({ key: groupKey, id: b.dataset.id });
      return refresh();
    case 'new':
    case 'settings':
      return settings(groupKey, op === 'new');
    case 'enable':
      if (config?.legacy) return settings(groupKey, false);
      await invoke('enable', { ...values(config), disabled: false });
      config = null;
      break;
    case 'models':
      {
        const result = await invoke('models');
        if (where === selection) {
          models = result;
          render();
        }
        if (!result?.length) throw Error('当前 ACP 适配器未返回可用模型。');
      }
      break;
    case 'history':
    case 'moreHistory': {
      if (history && op === 'history') {
        history = null;
        return render();
      }
      const res = await invoke('history', { cursor: history?.next || '' });
      if (where === selection) {
        const list = $('.turn-feed'),
          height = list.scrollHeight;
        history = {
          entries: [...(res.entries || []), ...(history?.entries || [])],
          next: res.next,
        };
        render();
        if (op === 'moreHistory') list.scrollTop += list.scrollHeight - height;
      }
      return;
    }
    case 'review':
    case 'retry':
      await invoke(op === 'retry' ? 'resume' : 'review');
      break;
    case 'pause':
    case 'resume':
      await invoke('pause', { paused: op === 'pause' });
      break;
    case 'approveOperation':
      if (selected?.operation === 'pending') await invoke(op, { id });
      break;
    case 'up':
    case 'down':
      if (selected) await invoke('move', { id, position: pos + (op === 'up' ? -1 : 1) });
      break;
    case 'failures': {
      const failures = await invoke('failures');
      if (where !== selection) return;
      if (!failures?.length) {
        error('没有失败记录。');
        return;
      }
      return simple(
        '最近的失败记录',
        '<p>仅本人可见，清除记录后不会重复投递。</p>' +
          failures.map((item) => '<p class="turn-error">' + h(item) + '</p>').join(''),
        () => invoke('clearFailures'),
        '清除全部记录',
        true,
      );
    }
    case 'clear':
      return simple(
        '清空待投递项',
        '<p>尚未投递的消息和本机附件快照将被删除。当前任务继续执行。</p>',
        () => invoke('clear'),
        '确认清空',
        true,
      );
    case 'cancel':
      if (selected) await invoke(selected.operation === 'pending' ? 'rejectOperation' : 'cancel', { id });
      break;
    case 'insert':
      if (selected) await invoke('steer', { id, taskToken });
      break;
    case 'edit':
      if (selected?.role === 'local')
        simple(
          '编辑本机输入',
          `<textarea required name="text" rows="6">${h(selected.text)}</textarea>`,
          (data) => invoke('edit', { id, text: data.get('text') }),
          '保存',
        );
      return;
    case 'stop':
      return simple(
        '停止当前任务',
        '<p>同频会等待 Codex 确认中断。已经写入的文件不会自动恢复。</p><label class="tick"><input type="checkbox" name="paused" ' +
          (detail.status.paused ? 'checked' : '') +
          '>同时暂停队列</label>',
        (data) => invoke('stop', { paused: data.has('paused'), taskToken }),
        '停止执行',
        true,
      );
    case 'local':
    case 'steer':
      return send(op);
    case 'attach':
      addFiles(await native.pick(false), where);
      return;
    case 'drop':
      draft().files.splice(Number(b.dataset.index), 1);
      showFiles();
      return;
    case 'respond': {
      const panel = b.closest('[data-prompt]'),
        id = panel.dataset.prompt;
      const prompt = detail.prompts.find((q) => q.id === id);
      if (!prompt) throw Error('该请求已经结束。');
      const answers = promptAnswers(panel, prompt);
      await invoke('respond', { id, decision: b.dataset.choice, answers });
      break;
    }
    case 'copy':
    case 'share': {
      const index = Number(b.closest('[data-index]').dataset.index);
      const item = (history?.entries || detail?.events || [])[index];
      if (!item?.text) return;
      if (op === 'copy') {
        await navigator.clipboard.writeText(item.text);
        return;
      }
      if (history || item.kind !== 'localDone') return;
      return simple(
        '分享到' + group().name,
        `<p>以下内容将由 ${h(status().name)} 公开发送到本群。</p><textarea name="text" required rows="7">${h(item.text)}</textarea>`,
        (data) => invoke('share', { text: data.get('text') }),
        '确认分享',
      );
    }
  }
  schedule();
}

async function start() {
  const { Events } = await import('/wails/runtime.js');
  native = await connectDesktop(() => {}, error);
  $('#studio').innerHTML = skeleton;
  dialog.addEventListener('close', schedule);
  document.addEventListener('click', async (e) => {
    const b = e.target.closest('button[data-do]');
    if (!b || b.disabled || e.defaultPrevented) return;
    b.disabled = true;
    try {
      await action(b);
    } catch (e) {
      error(e);
    } finally {
      if (b.isConnected) b.disabled = false;
    }
  });
  $('.quick').onchange = async (e) => {
    const where = selection;
    if (!config || saving) return;
    saving = true;
    for (const field of document.querySelectorAll('.quick select')) field.disabled = true;
    const data = { ...values(config), [e.target.name]: e.target.value };
    if (e.target.name === 'model') data.effort = '';
    try {
      await call('update', data, where);
      if (where === selection) config = null;
    } catch (err) {
      error(err);
      $('.quick').rendered = null;
    } finally {
      saving = false;
      schedule();
    }
  };
  input().oninput = () => {
    draft().text = input().value;
  };
  input().onkeydown = (e) => {
    if (e.key !== 'Enter' || e.shiftKey || e.isComposing || e.keyCode === 229) return;
    e.preventDefault();
    if (e.ctrlKey && !$('.send-tools [data-do=steer]')) {
      error('当前没有可插入的本机受控任务。');
      return;
    }
    send(e.ctrlKey ? 'steer' : 'local').catch(error);
  };
  input().onpaste = (e) => {
    if (e.clipboardData.files.length) {
      e.preventDefault();
      try {
        addFiles(e.clipboardData.files, selection);
      } catch (err) {
        error(err);
      }
    }
  };
  $('.composer').ondragover = (e) => e.preventDefault();
  $('.composer').ondrop = (e) => {
    e.preventDefault();
    try {
      addFiles(e.dataTransfer.files, selection);
    } catch (err) {
      error(err);
    }
  };
  Events.On('assistant:changed', schedule);
  window.addEventListener('focus', schedule);
  document.addEventListener('visibilitychange', schedule);
  await refresh();
}
start().catch(error);
