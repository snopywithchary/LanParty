import { createGroupTasks } from './group-tasks.mjs';
import { library } from './library.mjs';
import { openHistory } from './history-panel.mjs';

function locateOriginal(key, records, id) {
  if (room?.key !== key) return;
  filtered = '';
  $('#query').value = '';
  $('#search').hidden = true;
  mergeMessages(records);
  renderLog(false);
  const node = [...$('#log').querySelectorAll('[data-key]')].find((n) => n.dataset.key === id);
  node?.scrollIntoView({ block: 'center' });
  node?.animate(
    [{ backgroundColor: desktop ? '#c8efd9' : '#efeaff' }, { backgroundColor: 'transparent' }],
    1700,
  );
}

function groupCall(key) {
  const channel = client;
  return desktop
    ? (op, data, signal) => ctl(op, { ...data, group: key }, signal)
    : (op, data, signal) => channel.call(op, data, signal);
}

function pageSearch(value = '') {
  historyPanel?.close();
  $('#rail').classList.remove('open');
  $('#search').hidden = false;
  $('#query').value = value;
  filtered = value.trim().toLowerCase();
  renderLog(true);
  $('#query').focus();
  $('#query').select();
}

let historyPanel;
function showHistory() {
  if (!room || modal.open) return;
  if (historyPanel) return historyPanel.focus();
  $('#rail').classList.remove('open');
  const key = room.key;
  historyPanel = openHistory({
    chat: $('.chat'),
    quoted: (row) =>
      quoteMarkup(
        row,
        rows.find((m) => m.id === row.replyTo),
      ),
    pageSearch,
    room,
    call: groupCall(key),
    face,
    h,
    ic,
    locate: (records, id) => locateOriginal(key, records, id),
    reply: replyTo,
    collect: (m) => resources('knowledge', m).catch((e) => toast(err(e))),
    media,
    onClose() {
      historyPanel = undefined;
      $('.chathead [data-do=history]')?.focus({ preventScroll: true });
    },
  });
}

async function resources(tab, source) {
  const current = room.key;
  await library({
    room,
    lobby,
    h,
    show,
    local: desktop,
    call: groupCall(current),
    openHistory: showHistory,
    reply: replyTo,
    toast,
    modal,
    tab,
    source,
    locate: (records, id) => locateOriginal(current, records, id),
  });
}
import { identity } from './wire.mjs';
import { connect as goConnect } from './go-wire.mjs';
import { joinGuest } from './go-client.mjs';
import { renderMarkdown } from './markdown.mjs';
import { clearDiagrams, hydrateDiagrams, reuseDiagrams, toggleDiagram } from './diagrams.mjs';
import { createMedia } from './media.mjs';
import { createDesktopUI } from './desktop-ui.mjs';
import { connectDesktop } from './desktop-bridge.mjs';
import {
  History,
  ArrowLeft,
  ChevronLeft,
  CalendarDays,
  LocateFixed,
  SlidersHorizontal,
  Bell,
  BellOff,
  Ellipsis,
  Image,
  Paperclip,
  FileText,
  Download,
  Eye,
  Workflow,
} from 'lucide';

const desktop = typeof __TONGPIN_DESKTOP__ !== 'undefined' && __TONGPIN_DESKTOP__;
let native;
const guestKey = 'tpGoGuest';
let media,
  previewMode = 'auto',
  previewLast = null;
const inviteURL = () => (!desktop ? location.origin : 'http://' + room.address) + '/#room=' + room.roomId;
function preview() {
  const el = $('#draft'),
    box = $('#mdPreview');
  if (!el || !box) return;
  const text = el.value;
  const show =
    !!text.trim() &&
    (previewMode === 'on' ||
      (previewMode === 'auto' && /(?:[*_`~#>|]|^\s*[-+] |^\s*\d+[.][ )]|\]\()/m.test(text)));
  box.hidden = !show;
  $('#previewToggle').classList.toggle('active', show);
  $('#previewToggle').setAttribute('aria-pressed', String(show));
  if (!show) {
    box.innerHTML = '';
    previewLast = null;
    return;
  }
  if (text !== previewLast) {
    const log = $('#log'),
      bottom = log.scrollHeight - log.scrollTop - log.clientHeight < 150;
    const prior = reuseDiagrams(box);
    box.innerHTML = renderMarkdown(text);
    hydrateDiagrams(box, prior, true);
    previewLast = text;
    box.scrollTop = box.scrollHeight;
    if (bottom) log.scrollTop = log.scrollHeight;
  }
}
function summary(m) {
  return m.text || m.files?.map((f) => f.name).join('、') || '';
}

import {
  AtSign,
  Bot,
  Check,
  ChevronDown,
  ChevronRight,
  CircleHelp,
  Clipboard,
  Copy,
  CornerUpLeft,
  Hash,
  Link2,
  LogOut,
  MessagesSquare,
  Network,
  Plus,
  Power,
  Search,
  SendHorizontal,
  Settings2,
  ShieldCheck,
  UserRound,
  UsersRound,
  Wifi,
  X,
  ArrowRight,
  ArrowUp,
  Command,
  MessageCircle,
  FileSearch,
  LoaderCircle,
  TriangleAlert,
  BookOpen,
} from 'lucide';
const icons = {
  History,
  ArrowLeft,
  ChevronLeft,
  CalendarDays,
  LocateFixed,
  SlidersHorizontal,
  Bell,
  BellOff,
  Ellipsis,
  Workflow,
  Image,
  Paperclip,
  FileText,
  Download,
  Eye,
  AtSign,
  Bot,
  Check,
  ChevronDown,
  ChevronRight,
  CircleHelp,
  Clipboard,
  Copy,
  CornerUpLeft,
  Hash,
  Link2,
  LogOut,
  MessagesSquare,
  Network,
  Plus,
  Power,
  Search,
  SendHorizontal,
  Settings2,
  ShieldCheck,
  UserRound,
  UsersRound,
  Wifi,
  X,
  ArrowRight,
  ArrowUp,
  Command,
  MessageCircle,
  FileSearch,
  LoaderCircle,
  TriangleAlert,
  BookOpen,
};
const ic = (key, size = 18) =>
  `<svg width="${size}" height="${size}" viewBox="0 0 24 24" stroke="currentColor" fill="none" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${icons[
    key
  ][2]
    .map(
      ([tag, attrs]) =>
        '<' +
        tag +
        ' ' +
        Object.entries(attrs)
          .map(([k, v]) => k + '="' + v + '"')
          .join(' ') +
        '/>',
    )
    .join('')}</svg>`;
const $ = (s) => document.querySelector(s),
  app = $('#app'),
  modal = $('#modal'),
  h = (s) =>
    String(s ?? '').replace(
      /[&<>"']/g,
      (k) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[k],
    );
const btn = (act, i, label = '', tip = label, cls = '') =>
  `<button type="button" data-do="${act}" class="${cls} ${label ? '' : 'tiny'}" title="${h(tip)}" aria-label="${h(tip || label)}">${i ? ic(i) : ''}${label}</button>`;
const brand = `<div class="brand"><img src="/mark.svg" alt="">同频 <span>LAN</span></div>`;
const hash = new URLSearchParams(location.hash.slice(1));

const desk = __TONGPIN_DESKTOP__ && createDesktopUI({ h, ic, btn, face });
const invite = hash.get('room') || '';
if (location.hash) history.replaceState(null, '', '/');
let lobby,
  room,
  client,
  rows = [],
  mode = desktop ? 'host' : 'join',
  quote,
  filtered = '',
  tipTimer,
  oldest = false;

const err = (e) =>
  e?.message?.includes('fetch') ? '连接已断开，请检查同频客户端或网络。' : e?.message || '操作未完成。';
const toastEl = $('#toast');
function toast(text) {
  (modal.open ? modal : document.body).append(toastEl);
  toastEl.textContent = text;
  toastEl.classList.add('on');
  clearTimeout(tipTimer);
  tipTimer = setTimeout(() => toastEl.classList.remove('on'), 3200);
}
function warn(id, text) {
  let t = $(id);
  if (t) {
    t.textContent = text || '';
    t.hidden = !text;
  } else toast(text);
}
function show(title, content, wide = false) {
  modal.className = wide ? 'wide' : '';
  modal.innerHTML = `<header><h2>${title}</h2>${btn('close', 'X', '', '关闭')}</header>${content}`;
  if (!modal.open) modal.showModal();
}
async function ctl(op, data = {}, signal) {
  if (!desktop) throw Error('请在同频桌面端操作。');
  const { group = room?.key || '', ...params } = data;
  return native.call(op, params, group, signal);
}
function recoverGroup(account) {
  const host = !account.roomId;
  show(
    '核验旧群身份',
    `<p>${h(account.name)} · ${h(account.title || '旧群')}</p>
    ${host ? '<p>请输入管理员提供的 V2 地址和新群号。同频会核验原群来源和群主身份。</p>' : ''}
    <form id="recover-form">
      <label>服务器地址<input name="address" required placeholder="IP:端口" value="${h(account.address)}" ${host ? '' : 'readonly'}></label>
      <label>群号<input name="roomId" required pattern="[1-9][0-9]{9}" maxlength="10" inputmode="numeric" value="${h(account.roomId)}" ${host ? '' : 'readonly'}></label>
      <p id="recovery-info" hidden></p>
      <div class="buttons">${btn('close', null, '取消', '', 'secondary')}<button type="submit" class="primary" id="recoverGroup">核对服务端 ID</button></div>
    </form>`,
  );
  const form = $('#recover-form');
  const confirm = $('#recoverGroup');
  let target;
  const probe = async () => {
    const address = form.elements.address.value.trim();
    const roomId = form.elements.roomId.value.trim();
    const serverId = await ctl('probe', { address });
    if (!form.isConnected || !modal.open) return;
    target = { group: account.key, address, roomId, serverId };
    form.elements.address.value = address;
    form.elements.roomId.value = roomId;
    form.elements.address.readOnly = form.elements.roomId.readOnly = true;
    const note = $('#recovery-info');
    note.hidden = false;
    note.textContent = '请与管理员核对服务端 ID ' + serverId + '。确认后使用本机旧身份入群，保留原始文件。';
    confirm.textContent = '已核对，恢复入群';
  };
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (confirm.disabled) return;
    confirm.disabled = true;
    try {
      if (!target) return await probe();
      const state = await ctl('recover', target);
      if (form.isConnected) modal.close();
      desktopState(state);
    } catch (error) {
      toast(err(error));
    } finally {
      confirm.disabled = false;
    }
  };
  if (!host) form.requestSubmit();
}

function help() {
  if (desktop) {
    show(
      '同频 LAN · 使用指南',
      '<p>点左侧 ＋ 加入或创建群聊。搜索群名或群号可以快速切换，点击放大镜或按 Ctrl+F 查找聊天记录，按发送人、日期和类型筛选。Ctrl+Shift+F 仅查找已加载的消息。</p><p>Enter 发送，Shift+Enter 换行。输入 @ 选择成员或助手，也可以粘贴或拖入图片和文件。</p><p>右上角“项目助手”可为本群创建多个独立助手，并在单独窗口中审批、插话或管理队列。群任务答复全群可见，本机输入默认仅本人可见。通过消息上的“本次讨论”可查看接力，发起人和群主能暂停或结束。</p><p>右上角 ··· 可查看成员和设置消息免打扰。关闭窗口会保留托盘图标并继续收消息，从左下角或托盘菜单可完全退出。</p>',
    );
    return;
  }
  show(
    '同频 LAN · 使用指南',
    '<p>用群号或邀请链接加入群聊。每个标签页加入一个群，刷新后会自动重连。</p><p>输入 @ 选择在线成员或助手，悬停在消息上可以引用回复。助手名片可在成员列表中查看，只有获授权的成员可以唤醒助手。可发送图片或文件，每条最多 6 个、合计 50 MiB。</p><p>点击放大镜或按 Ctrl+F，按日期、发送人和类型查找本群记录与文件。Ctrl+Shift+F 仅查找已加载的消息。打开“群资料”可查阅群摘要或提交知识候选。</p>',
  );
}
const art = `<svg class="art" viewBox="0 0 420 232" aria-hidden="true">
 <defs><linearGradient id="box" x1="0" y1="0" x2="0.8" y2="1"><stop stop-color="#9489ff"/><stop offset="1" stop-color="#5944e0"/></linearGradient>
 <filter id="shadow" x="-30%" y="-40%" width="170%" height="200%"><feDropShadow dx="0" dy="9" stdDeviation="9" flood-color="#363383" flood-opacity=".14"/></filter></defs>
 <g stroke="#c5c1f0" fill="none" stroke-width="1.7" stroke-dasharray="5 6"><path d="M53 168Q120 208 250 146T368 34"/><path d="M32 72Q75 8 170 60T370 177"/></g>
 <g fill="#bbaff5"><circle cx="34" cy="69" r="4"/><circle cx="55" cy="168" r="4"/><circle cx="367" cy="35" r="4"/><circle cx="367" cy="177" r="4"/></g>
 <g filter="url(#shadow)" transform="rotate(-7 150 85)"><path fill="white" d="M85 35h147q17 0 17 18v66q0 18-17 18h-102l-34 21v-21H85q-19 0-19-18V53q0-18 19-18Z"/>
 <circle cx="104" cy="73" r="19" fill="#d4f4e6"/><path d="M96 74l6 6 11-13" stroke="#25a382" fill="none" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"/>
 <path d="M137 65h68m-68 17h40M92 111h90" stroke="#dad8f6" stroke-width="8" stroke-linecap="round"/></g>
 <g filter="url(#shadow)" transform="rotate(6 260 128)"><path fill="url(#box)" d="M195 80h137q16 0 16 17v68q0 17-16 17h-12v20l-33-20h-92q-17 0-17-17V97q0-17 17-17Z"/>
 <path d="M209 127v8m14-19v30m14-44v58m14-45v33m14-25v16m14-29v42m14-34v26m14-18v10" stroke="white" stroke-linecap="round" stroke-width="6"/></g>
 <path d="M303 26q0 16 16 16-16 0-16 16 0-16-16-16 16 0 16-16" fill="#8270f4"/><circle cx="143" cy="187" r="6" fill="#65d4b0"/></svg>`;
const drafts = new Map(),
  outbox = new Map();
let watching,
  delivered,
  unseen = 0;
function keepDraft() {
  if (!room || !desktop) return;
  drafts.set(room.key, {
    insertion,
    text: $('#draft').value,
    files: media.selection(),
    quote,
    filtered,
    scroll: $('#log').scrollTop,
    rows,
    delivered,
  });
}
async function guest(id, secret, name, serverId) {
  client = await joinGuest(goConnect, id, name, secret ? { secret, serverId } : undefined);
  sessionStorage[guestKey] = JSON.stringify(client.identity);
  return { ...client.initial, address: location.host, key: identity() };
}
function lobbyPage() {
  groupTasks = null;
  insertion = null;
  historyPanel?.close();
  watching?.abort();
  clearDiagrams();
  media?.dispose();
  media = null;
  room = null;
  rows = [];
  quote = null;
  filtered = '';
  oldest = false;
  document.title = '同频 LAN';
  const hosting = desktop && mode === 'host';
  app.innerHTML = desktop
    ? desk.home(lobby, hosting)
    : `<div class="home"><div class="topbar">${brand}<div class="spacer"></div>${btn('help', 'CircleHelp', '使用指南')}</div>
  <main class="center"><div class="welcome"><section class="intro">${art}
  <div class="headline">项目各自独立，<br>讨论在同一个群里。</div>
  <p>通过群号或专属链接加入。<br>输入 <strong>@</strong>，邀请项目助手一起讨论。</p>
  <div class="caption">${ic('Network', 16)} 局域网服务端</div></section>
  <section class="setup"><h1>加入群聊</h1>
  <p>${h(location.host)}</p>
  <form id="connect">
  <label>我的昵称<input name="name" maxlength="20" autocomplete="nickname" required value="${h(lobby?.display)}"></label>
  <label>群号<input name="roomId" inputmode="numeric" placeholder="10 位群号" value="${h(invite)}" required></label>
  <div class="alert" id="login-error" hidden></div>
  <button class="primary go">加入群聊 ${ic('ArrowRight')}</button>
  </form></section></div></main></div>`;
  if (desktop) desk.update(lobby, null);
  $('#connect').onsubmit = async (e) => {
    e.preventDefault();
    const data = Object.fromEntries(new FormData(e.target)),
      submit = $('.go');
    submit.disabled = true;
    warn('#login-error', '');
    try {
      if (desktop) desktopState(await ctl(mode, data));
      else start(await guest(data.roomId.trim(), undefined, data.name));
    } catch (error) {
      warn('#login-error', err(error));
    } finally {
      submit.disabled = false;
    }
  };
}
function face(n, bot = false) {
  const index = Array.from(n || '?').reduce((a, c) => a + c.charCodeAt(0), 0) % 5;
  return `<span class="face ${bot ? 'robot' : 'c' + index}">${bot ? ic('Bot', 19) : h(Array.from(n || '?')[0].toUpperCase())}</span>`;
}
// The mention picker and the sidebar both use the public room roster only.
function memberButton(m, index) {
  const picker = index !== undefined;
  const bot = m.role === 'bot';
  const project = bot && m.project;
  const role = bot && m.responsibility;
  const owner = bot && m.by && m.by + ' 的 Codex';
  const busy = bot && m.busy && '正在回答';
  const hint = ['点名 @' + m.name, owner, busy, project && '项目 ' + project, role && '负责 ' + role]
    .filter(Boolean)
    .join(' · ');
  const details = bot
    ? [
        project && `<small class="bot-project">${h(project)}</small>`,
        role && `<small class="bot-task">${h(role)}</small>`,
        `<small>${h([owner, busy].filter(Boolean).join(' · ') || 'Codex')}</small>`,
      ]
        .filter(Boolean)
        .join('')
    : '';
  const action = picker
    ? `data-pick="${index}" class="${idx === index ? 'highlight' : ''}"`
    : `class="person" data-mention="${h(m.name)}"`;
  const badge = picker
    ? `<small>${bot ? 'Codex' : m.owner ? '群主' : '成员'}</small>`
    : (m.owner ? '<span class="badge">群主</span>' : m.name === room.me ? '<small>我</small>' : '') +
      `<i class="dot ${m.busy ? 'amber' : ''}"></i>`;
  return `<button type="button" ${action} title="${h(hint)}" aria-label="${h(hint)}">${face(m.name, bot)}<span class="person-id"><b>${h(m.name)}</b>${details}</span>${badge}</button>`;
}
function participants() {
  const group = (role, title) => {
    const list = room.members.filter((x) => x.role === role);
    return `<div class="sect">${title} <small>${list.length}</small></div>${list.map((m) => memberButton(m)).join('')}`;
  };
  $('#members').innerHTML =
    group('human', '在线成员') +
    group('bot', 'Codex 助手') +
    (!room.members.some((m) => m.role === 'bot') ? '<div class="placeholder">暂无助手接入</div>' : '');
}
function start(data) {
  historyPanel?.close();
  posting = false;
  previousMembers = '';
  unseen = 0;
  delivered = '0';
  const draft = desktop && drafts.get(data.key);
  groupTasks = null;
  insertion = null;
  clearDiagrams();
  media?.dispose();
  media = null;
  previewLast = null;
  previewMode = 'auto';

  rows = [];
  oldest = false;
  filtered = '';
  quote = null;
  room = null;
  document.title = data.title + ' · 同频 LAN';
  const head = desktop
    ? `<div class="layout">${desk.sidebar(lobby, data)}
  <aside id="rail" aria-label="群聊信息"><div class="railhead">群聊信息${btn('members', 'X', '', '关闭群聊信息')}</div>
    <div class="group"><div><b>${h(data.title)}</b><small>群号 ${h(data.roomId)}</small></div></div>
    <div id="members"></div><div class="room-settings">${btn('rename', 'UserRound', '修改群昵称')}${btn('history', 'History', '查找聊天记录')}${btn('invite', 'Link2', '邀请成员')}<div id="muteGroup"></div>${btn('leave', 'LogOut', '离开群聊', '', 'danger')}</div>
  </aside><div id="veil" data-do="members"></div>
  <main class="chat"><header class="chathead"><div class="title"><h2>${h(data.title)}</h2><small id="net"></small></div><div class="spacer"></div>
    <button type="button" data-do="wake" id="wake">${ic('Bot')}项目助手<small hidden></small></button>
    ${btn('history', 'Search', '', '查找聊天记录 (Ctrl+F)')}${btn('resources', 'BookOpen', '', '历史、文件、摘要与知识库')}${btn('invite', 'Link2', '', '邀请成员')}${btn('members', 'Ellipsis', '', '群聊信息')}</header>`
    : `<div class="layout"><aside id="rail"><div class="railhead">${brand}${btn('members', 'X', '', '关闭成员列表', 'mobile')}</div>
 <div class="group"><span class="hash">${ic('Hash', 20)}</span><div><b>${h(data.title)}</b><small>群号 ${h(data.roomId)}</small></div></div>
 <div id="members"></div><footer><span id="myNickname">${h(data.me)}</span>${btn('rename', 'UserRound', '修改群昵称')}${btn('help', 'CircleHelp', '', '使用指南')}</footer></aside>
 <div id="veil" data-do="members"></div>
 <main class="chat"><header class="chathead">${btn('members', 'UsersRound', '', '成员', 'mobile')}<div class="title"><h2>${h(data.title)}</h2><small id="net"></small></div><div class="spacer"></div>
 ${btn('history', 'Search', '', '查找聊天记录 (Ctrl+F)')}
 ${btn('resources', 'BookOpen', '群资料', '历史、文件、摘要与知识库', 'secondary')}${btn('invite', 'Link2', '', '邀请成员')}
 ${btn('leave', 'LogOut', '', '离开群聊')}</header>`;
  app.innerHTML =
    head +
    `
 <div id="notice" hidden></div><div id="search" hidden><input type="search" id="query" placeholder="搜索已加载的消息或发言人">${btn('search', 'X', '', '关闭搜索')}</div>
 ${__TONGPIN_DESKTOP__ ? '<section id="groupRequests" aria-label="我的待处理请求" hidden></section>' : ''}
 <div id="log"></div><button hidden id="newMessages" data-do="bottom" class="link"></button>
 ${__TONGPIN_DESKTOP__ ? '<section id="assistantQueues" aria-label="我的队列" hidden></section>' : ''}
 <section class="compose"><div id="replyto" hidden></div>${__TONGPIN_DESKTOP__ ? '<div id="taskActions" hidden></div>' : ''}
 <div id="picker" hidden></div>
 <input id="fileInput" type="file" multiple hidden>
 <input id="imageInput" type="file" accept="image/png,image/jpeg,image/gif,image/webp" multiple hidden>
 <div id="uploadStatus" hidden><span></span>${btn('cancelUpload', null, '取消上传', '', 'link').replace('data-do="cancelUpload"', 'id="cancelUpload"')}</div>
 <div id="fileTray" hidden></div>
 <div id="mdPreview" hidden aria-label="Markdown 实时预览"></div>
 <textarea id="draft" rows="2" placeholder="发送消息，输入 @ 点名成员或助手" aria-label="输入消息"></textarea>
 <div class="actions">${btn('at', 'AtSign', '', '点名成员或助手')}${btn('picture', 'Image', '', '发送图片')}${btn('attach', 'Paperclip', '', '发送文件（每条合计 50 MB）')}${btn('diagram-insert', 'Workflow', '', '插入 Mermaid 图表')}<button class="tiny" id="previewToggle" data-do="preview" type="button" title="Markdown 实时预览" aria-label="Markdown 实时预览">${ic('Eye')}</button><small>Enter 发送 · Shift + Enter 换行</small><span class="spacer"></span>${btn('send', 'SendHorizontal', '发送', '发送消息', 'primary')}</div>
 </section></main></div>`;
  const channel = client,
    key = data.key;
  media = createMedia({
    call: (op, d) => (desktop ? ctl(op, { ...d, group: key }) : channel.call(op, d)),
    download: desktop ? ({ name, size, id }) => ctl('download', { group: key, name, size, id }) : null,
    changed: draftState,
    toast,
    show,
    ic,
    h,
  });
  if (__TONGPIN_DESKTOP__)
    groupTasks = createGroupTasks({
      chat: $('.chat'),
      call: (op, args) => ctl(op, { ...args, group: key }),
      toast,
      error: err,
      arm: armInsert,
      show,
      modal,
      ic,
      async locate(id) {
        const records = rows.some((m) => m.id === id) ? [] : await groupCall(key)('history.locate', { id });
        locateOriginal(key, records, id);
      },
    });
  if (draft) {
    rows = draft.rows;
    filtered = draft.filtered;
    $('#query').value = filtered;
    $('#search').hidden = !filtered;
    delivered = draft.delivered;
  }
  sync(data);
  if (draft) {
    $('#draft').value = draft.text;
    insertion = draft.insertion || null;
    media.select(draft.files);
    replyTo(draft.quote);
    $('#log').scrollTop = draft.scroll;
    draftState();
  }
  const el = $('#draft');
  if (desktop && !draft && data.draft) {
    el.value = data.draft;
    draftState();
  }
  el.oninput = () => {
    if (desktop) native.draft(key, el.value);
    pick();
    draftState();
  };
  el.onkeydown = (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (!$('#picker').hidden) {
      if (e.key === 'Escape') {
        $('#picker').hidden = true;
        e.preventDefault();
        return;
      }
      if (['ArrowUp', 'ArrowDown'].includes(e.key)) {
        e.preventDefault();
        idx = (idx + (e.key === 'ArrowDown' ? 1 : -1) + options.length) % options.length;
        drawPick();
        return;
      }
      if (e.key === 'Tab' || e.key === 'Enter') {
        e.preventDefault();
        insert(options[idx].name, true);
        return;
      }
    }
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      if (e.ctrlKey || e.altKey) {
        if (!__TONGPIN_DESKTOP__) return;
        const action = e.ctrlKey ? 'insertTurn' : 'priority';
        $('#taskActions')
          ?.querySelector('[data-do=' + action + ']')
          ?.click();
        return;
      }
      post();
    }
  };
  $('#query').oninput = (e) => {
    filtered = e.target.value.trim().toLowerCase();
    renderLog(true);
  };
  if (!desktop) void follow();
}
let previousMembers = '';
// Only public records from the selected room are rendered in this view.
let discussionView;
function paintDiscussion() {
  const d = discussionView,
    box = $('#discussion');
  if (!d || !box || d.group !== room?.key || !modal.open) return;
  box.dataset.state = d.state;
  const list = box.querySelector('.thread-items');
  const pinned = list.scrollHeight - list.clientHeight - list.scrollTop < 64;
  const label = { active: '进行中', paused: '已暂停', ended: '已结束' }[d.state];
  box.querySelector('.thread-status').innerHTML =
    '<strong>' + label + '</strong> · ' + d.items.size + ' 条公开消息' + (d.next ? ' · 还有更多' : '');
  const controls = box.querySelector('.thread-controls');
  controls.replaceChildren();
  function add(label, fn, action = '', danger = false) {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = label;
    button.className = danger ? 'danger' : 'secondary';
    if (action) button.dataset.stateAction = action;
    button.onclick = async () => {
      button.disabled = true;
      try {
        await fn();
      } catch (e) {
        toast(err(e));
      } finally {
        button.disabled = false;
      }
    };
    controls.append(button);
    return button;
  }
  if (d.next) add('加载更多', () => openDiscussion(d.id, d.next));
  const change = async (state) => {
    if (d !== discussionView || room?.key !== d.group) return;
    const result = await channelCall('discussion.set', { id: d.id, state });
    if (d !== discussionView || room?.key !== d.group) return;
    d.check++;
    d.state = result.state;
    d.confirm = false;
    paintDiscussion();
  };
  if (d.canControl && d.state !== 'ended') {
    if (d.confirm) {
      add('返回', () => {
        d.confirm = false;
        paintDiscussion();
      });
      add('确认结束', () => change('ended'), '', true).dataset.confirmEnd = 'true';
    } else {
      const paused = d.state === 'paused';
      add(
        paused ? '继续讨论' : '暂停讨论',
        () => change(paused ? 'active' : 'paused'),
        paused ? 'active' : 'paused',
      );
      add(
        '结束讨论',
        () => {
          d.confirm = true;
          paintDiscussion();
        },
        'ended',
        true,
      );
    }
  }
  box.querySelector('.thread-help').textContent = d.confirm
    ? '结束后将取消尚未投递的协作任务。已在执行的助手仍可回复。此操作无法撤销。'
    : d.state === 'ended'
      ? '讨论已结束。后续引用不会继续唤醒助手。'
      : d.state === 'paused'
        ? '已暂停自动唤醒。发起人或群主可以继续讨论。'
        : '引用任一条消息可延续讨论。群内成员都能查看。';
  list.innerHTML = [...d.items.values()]
    .sort((a, b) => Number(a.cursor) - Number(b.cursor))
    .map(
      (m) =>
        '<section data-entry="' +
        h(m.id) +
        '"><header><b>' +
        h(m.from) +
        '</b>' +
        (m.role === 'bot' ? '<small>助手 · ' + h(m.by) + '</small>' : '') +
        '<time>' +
        h(new Date(m.ts).toLocaleString('zh-CN', { hour12: false })) +
        '</time></header>' +
        (m.text ? messageBody(m.text) : '') +
        media.markup(m.files) +
        '</section>',
    )
    .join('');
  if (pinned && d.items.size > 2 && !d.next) list.scrollTop = list.scrollHeight;
  media.hydrate();
}
async function openDiscussion(id, since = '') {
  if (!room || !id) return;
  const group = room.key;
  const d = since
    ? discussionView
    : { id, group, items: new Map(), check: 0, revision: room.discussionRevision, online: room.online };
  if (!d || d.id !== id || d.group !== group) return;
  if (!since) discussionView = d;
  const result = await channelCall('discussion.get', { id, since });
  if (d !== discussionView || room?.key !== group) return;
  d.id = result.id;
  d.state = result.state;
  d.canControl = result.canControl;
  d.next = result.next;
  for (const m of result.messages || []) d.items.set(m.id, m);
  if (!since)
    show(
      '本次讨论',
      '<div id="discussion"><div class="thread-toolbar"><span class="thread-status"></span><div class="thread-controls"></div></div><p class="thread-help"></p><div class="thread-items"></div></div>',
      true,
    );
  paintDiscussion();
}
function updateDiscussion(data) {
  const d = discussionView;
  if (!d || !modal.open || !$('#discussion') || d.group !== data.key) return;
  let changed = false;
  const reconnect = !d.online && data.online;
  d.online = data.online;
  // Wails can coalesce multiple events. A discussion can also outlive all 100
  // messages in the recent window. Never infer its current state from history.
  if (data.online && (reconnect || d.revision !== data.discussionRevision)) {
    d.revision = data.discussionRevision;
    const check = ++d.check;
    const last = [...d.items.values()].at(-1)?.cursor || '';
    const page = reconnect && !d.next;
    const request = page
      ? channelCall('discussion.get', { id: d.id, since: last })
      : channelCall('discussion.state', { id: d.id });
    request
      .then((result) => {
        if (d !== discussionView || d.group !== room?.key || check !== d.check) return;
        if (result.state !== d.state) d.confirm = false;
        d.state = result.state;
        if (page) {
          for (const m of result.messages || []) d.items.set(m.id, m);
          d.next = result.next;
        }
        paintDiscussion();
      })
      .catch((e) => {
        if (d === discussionView && d.group === room?.key && modal.open) toast(err(e));
      });
  }
  for (const m of data.messages || []) {
    if (m.discussionId !== d.id) continue;
    if (!d.items.has(m.id) && !d.next) {
      d.items.set(m.id, m);
      changed = true;
    }
  }
  if (data.discussion?.id === d.id) {
    d.check++;
    d.confirm = false;
    d.state = data.discussion.state;
    changed = true;
  }
  if (changed) paintDiscussion();
}

function sync(data) {
  if (!data) {
    lobbyPage();
    return;
  }
  const members = JSON.stringify(data.members);
  const changed = !room || members !== previousMembers;
  const bottom = !room || $('#log').scrollHeight - $('#log').scrollTop - $('#log').clientHeight < 100;
  const first = !room;
  room = data;
  let assistantNotice = '';
  if (__TONGPIN_DESKTOP__) {
    desk.update(lobby, room);
    assistantNotice = updateWake();
    updateActions();
    const toggle = $('#muteGroup');
    if (!toggle.firstChild || toggle.dataset.muted !== String(data.muted)) {
      toggle.dataset.muted = String(data.muted);
      toggle.innerHTML = btn(
        'mute',
        data.muted ? 'BellOff' : 'Bell',
        data.muted ? '取消消息免打扰' : '消息免打扰',
      );
    }
  }
  updateDiscussion(data);
  const count = mergeMessages(data.messages);
  if (data.messages.length) delivered = data.messages.at(-1).cursor;
  const must = first || count > 0 || (changed && !rows.length);
  if (!bottom && !first && count) {
    unseen += count;
    $('#newMessages').hidden = false;
    $('#newMessages').textContent = unseen + ' 条新消息 · 回到底部';
  }
  if (changed) {
    participants();
    if (!$('#picker').hidden) pick(options[idx]?.uid);
    previousMembers = members;
  }
  $('#net').dataset.online = String(room.online);
  $('#net').innerHTML =
    `<i class="dot ${room.online ? '' : 'amber'}"></i>${room.online ? '已连接' : '连接中断'}　${h(room.address)} <span>·</span> ${room.members.length} 位在线`;
  warn('#notice', room.online ? assistantNotice : room.problem || '正在尝试重新连接…');
  groupTasks?.sync(data.assistants);
  if (must) renderLog(bottom);
  else updateProgress(bottom);
  draftState();
}
async function follow() {
  watching?.abort();
  const ctrl = (watching = new AbortController());
  return client.follow((patch) => {
    if (!ctrl.signal.aborted) sync({ ...room, messages: [], discussion: null, ...patch });
  }, ctrl.signal);
}
const progressLabels = new Map(
  Object.entries({
    waiting: '⚪ 等待接收',
    queued: '⏳ 已排队',
    running: '🟢 正在处理',
    think: '💭 正在思考',
    search: '🔍 正在搜索',
    read: '📖 正在读取',
    execute: '💻 执行命令',
    edit: '✏️ 正在修改',
    fetch: '🌐 正在联网',
    approval: '🟠 等待审批',
    posting: '📤 正在回帖',
    failed: '⚠️ 执行失败',
    cancelled: '⛔ 已取消',
    offline: '🔌 连接中断',
  }),
);
function updateProgress(bottom) {
  const log = $('#log');
  if (!log) return;
  const items = new Map();
  for (const p of room.progress || []) {
    if (!items.has(p.id)) items.set(p.id, []);
    items.get(p.id).push(p);
  }
  for (const el of log.querySelectorAll('.agent-progress')) {
    const list = items.get(el.closest('article').dataset.key) || [];
    const html = list
      .map((p) => {
        const terminal = p.state === 'failed' || p.state === 'cancelled';
        const label = progressLabels.get(room.online || terminal ? p.state : 'offline');
        return label
          ? `<small data-since="${Number(p.since)}" title="${label}">${h(p.name)} · ${label}</small> `
          : '';
      })
      .join('');
    if (el.dataset.html !== html) {
      el.innerHTML = html;
      el.dataset.html = html;
      for (const tag of el.children) {
        tag.onmouseenter = () => {
          const seconds = Math.max(0, Math.floor((Date.now() - Number(tag.dataset.since)) / 1000));
          tag.title = tag.textContent + ' · ' + seconds + ' 秒';
        };
      }
    }
  }
  if (bottom) log.scrollTop = log.scrollHeight;
}
function messageBody(text) {
  const html = renderMarkdown(text);
  return text.length > 4000
    ? '<details><summary>长消息 · 点击展开全文</summary>' + html + '</details>'
    : html;
}

function quoteMarkup(message, original) {
  if (!message.replyTo) return '';
  if (!original)
    return `<button type="button" class="secondary" data-original="${h(message.replyTo)}">查看引用原文及附件</button>`;
  return `<div class="quoted"><div>${h(original.from + ' · ' + summary(original).slice(0, 90))}</div>${media.markup(original.files)}</div>`;
}

function renderLog(bottom = true) {
  const log = $('#log'),
    oldY = log.scrollTop;
  const list = filtered
    ? rows.filter((x) =>
        (x.from + ' ' + x.text + ' ' + (x.files || []).map((f) => f.name).join(' '))
          .toLowerCase()
          .includes(filtered),
      )
    : rows;
  if (!list.length) {
    log.innerHTML = filtered
      ? '<div class="empty">没有符合的已加载消息</div>'
      : `<div class="empty"><div class="bubblelogo">${ic('MessagesSquare', 34)}</div><h2>已加入群聊</h2><p>在下方发送第一条消息，输入 @ 选择成员或助手。</p><div>${desktop ? btn('invite', 'Link2', '邀请成员', '', 'primary') : ''}</div></div>`;
    displayOutbox();
    return;
  }
  const nodes = new Map([...log.children].map((n) => [n.dataset.row, n]));
  const index = new Map(rows.map((m) => [m.id, m]));
  const liveCursor = !filtered ? BigInt(delivered || '0') : 0n;
  let previous = '',
    previousTime = 0,
    previousCursor,
    cursor = log.firstElementChild;
  function place(key, build) {
    let node = nodes.get(key);
    if (!node) {
      const tpl = document.createElement('template');
      tpl.innerHTML = build().trim();
      node = tpl.content.firstElementChild;
      node.dataset.row = key;
      log.insertBefore(node, cursor);
      hydrateDiagrams(node, new Map());
    } else if (node !== cursor) log.insertBefore(node, cursor);
    cursor = node.nextElementSibling;
  }
  if (!filtered && !oldest && !(desktop && rows[0]?.cursor === '1'))
    place('earlier', () => '<button class="link earlier" data-do="before">查看更早的消息</button>');
  for (const m of list) {
    if (liveCursor) {
      const seq = BigInt(m.cursor);
      if (previousCursor && seq > previousCursor + 1n && seq <= liveCursor) {
        place(
          'between-' + previousCursor + '-' + seq,
          () =>
            `<button class="link earlier" data-do="between" data-since="${previousCursor}" data-until="${seq}">加载中间的消息</button>`,
        );
        previous = '';
      }
      previousCursor = seq;
    }
    const day = (m.day ??= new Date(m.ts).toLocaleDateString('zh-CN'));
    if (desktop && (previous !== day || m.ts - previousTime >= 300000)) {
      const time = new Date(m.ts).toLocaleTimeString('zh-CN', {
        hour: '2-digit',
        minute: '2-digit',
        hourCycle: 'h23',
      });
      place(
        'time-' + m.id,
        () =>
          '<div class="date">' +
          (day === new Date().toLocaleDateString('zh-CN') ? '' : h(day) + ' ') +
          time +
          '</div>',
      );
    } else if (previous !== day)
      place(
        'day-' + m.id,
        () =>
          '<div class="date">' +
          (day === new Date().toLocaleDateString('zh-CN') ? '今天' : h(day)) +
          '</div>',
      );
    previous = day;
    previousTime = m.ts;
    const ref = index.get(m.replyTo);
    place('msg-' + m.id + (ref ? 'q' : ''), () => {
      const bot = m.role === 'bot',
        mine = m.uid === room.uid,
        now = new Date(m.ts);
      // .text uses pre-wrap, so template newlines and indentation must stay outside it.
      return `<article class="msg ${mine ? 'mine' : ''} ${bot ? 'assistant' : ''}" data-key="${h(m.id)}">
      ${face(m.from, bot)}<div class="content"><div class="byline">${h(m.from)}${bot ? '<span class="badge">Codex</span>' : ''}<time>${now.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })}</time></div>
      <div class="mrow"><div class="text">${quoteMarkup(m, ref)}${m.text ? messageBody(m.text) : ''}${media.markup(m.files)}</div>
      <div class="tools">${btn('discussion', 'Workflow', '', '本次讨论')}${btn('reply', 'CornerUpLeft', '', '引用回复')}${btn('copy', 'Copy', '', '复制消息')}${btn('collect', 'BookOpen', '', '加入知识库或查看关联条目')}</div></div><div class="agent-progress"></div></div></article>`;
    });
  }
  while (cursor) {
    const next = cursor.nextElementSibling;
    cursor.remove();
    cursor = next;
  }
  updateProgress(false);
  media.hydrate();
  displayOutbox();
  groupTasks?.mount();
  log.scrollTop = bottom ? log.scrollHeight : oldY;
}
async function loadEarlier() {
  if (!rows.length) return;
  const target = room.key;
  const log = $('#log');
  const data = { before: rows[0].cursor };
  const result = desktop ? await ctl('before', data) : await client.call('poll', data);
  if (!log.isConnected || room?.key !== target || data.before !== rows[0]?.cursor) return;
  const original = log.scrollHeight;
  if (!result.messages.length) {
    oldest = true;
    toast('已到最早的消息');
  }
  const ids = new Set(rows.map((x) => x.id));
  rows.unshift(...result.messages.filter((m) => !ids.has(m.id)));
  renderLog(false);
  log.scrollTop += log.scrollHeight - original;
}

// A search hit can be many pages away. Only read the requested gap, leaving live delivery untouched.
async function loadBetween(button) {
  const key = room.key;
  const { since, until } = button.dataset;
  button.disabled = true;
  try {
    const { messages } = await groupCall(key)('poll', { since });
    if (!button.isConnected || room?.key !== key) return;
    const page = (messages || []).filter((m) => BigInt(m.cursor) < BigInt(until));
    if (!mergeMessages(page)) throw Error('暂时无法读取中间的消息，请重试。');
    const log = $('#log');
    const above = button.getBoundingClientRect().bottom <= log.getBoundingClientRect().top;
    const height = log.scrollHeight;
    renderLog(false);
    if (above) log.scrollTop += log.scrollHeight - height;
  } catch (error) {
    if (button.isConnected && room?.key === key) toast(err(error));
  } finally {
    button.disabled = false;
  }
}
let idx = 0,
  options = [],
  mark = 0,
  posting = false;
let groupTasks, insertion;
function draftMentions(text) {
  return [...text.matchAll(/(?<![\p{L}\p{N}_.+@-])@([\p{L}\p{N}][\p{L}\p{N}._-]*)/gu)];
}
function addressed(text) {
  const tags = draftMentions(text);
  if (tags.length !== 1 || tags[0].index !== 0 || !/^\s/.test(text.slice(tags[0][0].length))) return;
  return tags[0][1];
}

function armInsert(s) {
  const input = $('#draft');
  const draft = input.value.trimStart();
  const hasMention = draftMentions(draft).length > 0;
  if (media.count || quote || (hasMention && addressed(draft) !== s.name))
    throw Error('插入只支持纯文字，请先移除附件、引用或其他点名。');
  if (!hasMention) {
    const next = `@${s.name} ${draft}`;
    input.value = next;
  }
  insertion = { name: s.name, assistantId: s.assistantId, groupTurn: s.groupTurn, armed: true };
  $('#picker').hidden = true;
  native.draft(room.key, input.value);
  draftState();
  input.focus();
}
function updateActions() {
  const bar = $('#taskActions');
  if (!bar || !room) return;
  const text = $('#draft').value.trimStart();
  const name = addressed(text);
  const args = name && text.slice(name.length + 1).trim();
  const own = name && room.assistants?.find((a) => a.registered && a.name === name);
  const direct = own?.groupTurn && own.target === 'reply' && own.mode === 'direct';
  const plain = !!args && !media?.count && !quote;
  // A draft follows its original turn until the author explicitly retargets.
  if (!insertion?.armed && (!text || insertion?.name !== name)) insertion = null;
  if (!insertion && direct && plain)
    insertion = { name, assistantId: own.assistantId, groupTurn: own.groupTurn };
  const eligible =
    direct && plain && insertion?.groupTurn === own.groupTurn && insertion.assistantId === own.assistantId;
  let html = '';
  if (insertion?.armed) {
    html = `<span>插入 ${h(insertion.name)} 的当前任务 · 最终回复全群可见</span>`;
    if (eligible) html += btn('insertTurn', null, '确认插入', 'Ctrl+Enter · 最终回复全群可见');
    else if (!direct || insertion.groupTurn !== own.groupTurn)
      html = '<span>原任务已结束或控制权已变化，已保留草稿。</span>';
    html += btn('cancelInsert', null, '退出插入');
  } else if (own) {
    html = btn('queuePanel', null, '管理队列');
    if (args && (own.state === 'busy' || own.queued || own.paused) && !args.startsWith('/优先 '))
      html += btn('priority', null, '优先执行', 'Alt+Enter');
    if (eligible) html += btn('insertTurn', null, '插入当前任务', 'Ctrl+Enter · 最终回复全群可见');
    else if (insertion && plain) {
      html += '<span>原任务已变化，已保留草稿。</span>';
      if (direct) html += btn('retarget', null, '选择当前任务');
    }
  }
  bar.hidden = !html;
  if (bar._markup !== html) {
    bar.innerHTML = html;
    bar._markup = html;
  }
  bar.dataset.id = own?.assistantId || '';
  bar.dataset.turn = eligible ? insertion.groupTurn : '';
  const send = $('[data-do=send]');
  const armed = !!insertion?.armed;
  if (send.dataset.armed !== String(armed)) {
    send.dataset.armed = String(armed);
    send.innerHTML = ic(armed ? 'CornerUpLeft' : 'SendHorizontal') + (armed ? '插入' : '发送');
    send.title = armed ? '插入当前任务，最终回复全群可见' : '发送消息';
    send.setAttribute('aria-label', send.title);
  }
}
async function taskAction(bar, act) {
  switch (act) {
    case 'queuePanel':
      groupTasks?.manage(bar.dataset.id);
      break;
    case 'cancelInsert':
      insertion = null;
      draftState();
      $('#draft').focus();
      break;
    case 'retarget': {
      const s = room.assistants?.find((s) => s.assistantId === bar.dataset.id);
      if (s?.groupTurn && s.mode === 'direct') armInsert(s);
      break;
    }
    case 'insertTurn':
      await insertTurn(bar);
      break;
    case 'priority': {
      const el = $('#draft');
      if (!room.online || posting || insertion?.armed) return;
      const name = addressed(el.value.trimStart());
      if (
        !name ||
        !room.assistants?.some((a) => a.registered && a.name === name && a.assistantId === bar.dataset.id)
      )
        throw Error('请单独点名自己的助手。');
      const text = el.value.trim().replace(/^(\S+)\s+/, '$1 /优先 ');
      el.value = text;
      await post();
      break;
    }
  }
}
async function insertTurn(bar) {
  const el = $('#draft'),
    text = el.value,
    group = room.key;
  if (posting) return;
  if (
    !bar.dataset.turn ||
    !room.online ||
    media.count ||
    quote ||
    !insertion ||
    insertion.groupTurn !== bar.dataset.turn ||
    addressed(text.trimStart()) !== insertion.name
  )
    throw Error('当前不满足插入条件，已保留草稿。');
  posting = true;
  try {
    await ctl('assistant.groupSteer', {
      group,
      assistantId: bar.dataset.id,
      groupTurn: bar.dataset.turn,
      text,
    });
    if (el.isConnected && el.value === text) {
      el.value = '';
      insertion = null;
      native.draft(group, '');
      toast('已补充当前任务，最终回复全群可见');
    } else if (!el.isConnected) {
      const saved = drafts.get(group);
      if (saved?.text === text && saved.insertion?.groupTurn === bar.dataset.turn) {
        saved.text = '';
        saved.insertion = null;
        native.draft(group, '');
      }
    }
  } finally {
    if (el.isConnected) {
      posting = false;
      draftState();
    }
  }
}
function draftState() {
  if (__TONGPIN_DESKTOP__) updateActions();
  if ($('#draft'))
    $('[data-do=send]').disabled =
      posting ||
      !room?.online ||
      (__TONGPIN_DESKTOP__ && insertion?.armed
        ? !$('#taskActions').dataset.turn
        : !$('#draft').value.trim() && !media?.count);
  preview();
}
function mentionRank(m, query) {
  const name = m.name.toLowerCase();
  if (name === query) return 0;
  if (name.includes(query)) return 1;
  if (
    m.role === 'bot' &&
    [m.project, m.responsibility, m.by].some(
      (value) => typeof value === 'string' && value.toLowerCase().includes(query),
    )
  )
    return 2;
  return -1;
}
function pick(selectedUid) {
  const el = $('#draft'),
    s = el.value.slice(0, el.selectionStart).match(/(?:^|\s)@([\p{L}\p{N}._-]*)$/u);
  if (!s) {
    $('#picker').hidden = true;
    return;
  }
  mark = el.selectionStart - s[1].length - 1;
  const query = s[1].toLowerCase();
  options = room.members
    .filter((m) => m.name !== room.me)
    .map((m) => ({ m, rank: mentionRank(m, query) }))
    .filter(({ rank }) => rank >= 0)
    .sort((a, b) => a.rank - b.rank || Number(b.m.role === 'bot') - Number(a.m.role === 'bot'))
    .map(({ m }) => m);
  idx = Math.max(
    0,
    options.findIndex((m) => m.uid === selectedUid),
  );
  drawPick();
}
function drawPick() {
  const p = $('#picker');
  p.hidden = !options.length;
  p.innerHTML = options.map(memberButton).join('');
  p.querySelector('.highlight')?.scrollIntoView({ block: 'nearest' });
}
function insert(name = '', replace = false) {
  const el = $('#draft'),
    at = replace ? mark : el.selectionStart;
  let word = (at && !/\s/.test(el.value[at - 1]) ? ' ' : '') + '@' + (name ? name + ' ' : '');
  el.setRangeText(word, at, el.selectionEnd, 'end');
  if (desktop) native.draft(room.key, el.value);
  $('#picker').hidden = true;
  $('#rail').classList.remove('open');
  el.focus();
  draftState();
  if (!name) {
    pick();
    if (!options.length) toast('当前没有其他在线成员。');
  }
}
function insertDiagram() {
  const el = $('#draft');
  const { selectionStart: start, selectionEnd: end, value } = el;
  const source = value.slice(start, end).trim() || 'flowchart LR\n  A[采集] --> B[解析] --> C[显示]';
  const prefix = (start && value[start - 1] !== '\n' ? '\n' : '') + '```mermaid\n';
  const suffix = '\n```' + (value[end] === '\n' ? '' : '\n');
  const block = prefix + source + suffix;
  el.setRangeText(block, start, end, 'end');
  if (desktop) native.draft(room.key, el.value);
  el.focus();
  el.setSelectionRange(start + prefix.length, start + prefix.length + source.length);
  $('#picker').hidden = true;
  previewMode = 'auto';
  draftState();
}
function replyTo(m) {
  const log = $('#log');
  const pinned = log.scrollHeight - log.scrollTop - log.clientHeight < 2;
  quote = m;
  $('#replyto').hidden = !m;
  $('#replyto').innerHTML = m
    ? '<span>' +
      h(m.from + ' · ' + summary(m).slice(0, 100)) +
      '</span>' +
      btn('cancelReply', 'X', '', '取消引用')
    : '';
  if (pinned) log.scrollTop = log.scrollHeight;
  $('#draft').focus();
}
function mergeMessages(items) {
  const known = new Set(rows.map((m) => m.id));
  let added = 0;
  for (const m of items) {
    if (m.requestId && m.uid === room.uid) outbox.delete(m.requestId);
    if (!known.has(m.id)) {
      rows.push(m);
      known.add(m.id);
      added++;
    }
  }
  if (added) rows.sort((a, b) => Number(a.cursor) - Number(b.cursor));
  return added;
}
function displayOutbox() {
  const log = $('#log');
  log.querySelectorAll('.pending-message').forEach((n) => n.remove());
  for (const [id, x] of outbox) {
    if (x.key !== room.key) continue;
    const item = document.createElement('article');
    item.className = 'pending-message';
    item.dataset.pending = id;
    item.innerHTML =
      '<div>' +
      h(x.data.text) +
      '</div>' +
      x.files.map((f) => '<small>' + h(f.name) + '</small>').join(' ') +
      '<footer>' +
      h(x.status) +
      (x.failed
        ? btn('retryPost', null, '重试') + btn('dropPost', null, '删除')
        : x.unknown
          ? btn('verifyPost', null, '核对结果')
          : '') +
      '</footer>';
    log.querySelector('.empty')?.remove();
    log.append(item);
  }
}
async function submit(item) {
  const { requestId } = item.data;
  const target = media;
  posting = true;
  draftState();
  item.status = '发送中';
  item.failed = false;
  outbox.set(requestId, item);
  displayOutbox();
  $('#log').scrollTop = $('#log').scrollHeight;
  try {
    const saved = await target.send(item.data, item.files);
    outbox.delete(requestId);
    if (room?.key !== item.key || !room) return;
    mergeMessages([saved]);
    renderLog();
  } catch (e) {
    item.unknown = e.code === 'unknown' || /未能确认|fetch|timeout|断开|aborted|network/i.test(e.message);
    item.failed = !item.unknown;
    item.status = item.unknown ? '待确认' : '发送失败 · ' + err(e);
    if (room && room.key === item.key) displayOutbox();
  } finally {
    if (target === media) {
      posting = false;
      draftState();
    }
  }
}
async function post() {
  if (__TONGPIN_DESKTOP__ && insertion?.armed) {
    try {
      await insertTurn($('#taskActions'));
    } catch (e) {
      toast(err(e));
    }
    return;
  }
  const el = $('#draft'),
    text = el.value.trim();
  if ((!text && !media?.count) || posting || !room?.online) return;
  const requestId = identity(),
    data = { text, replyTo: quote?.id, requestId };
  const files = media.selection();
  el.value = '';
  if (desktop) native.draft(room.key, '');
  replyTo(null);
  media.clear();
  $('#picker').hidden = true;
  if (filtered) {
    filtered = '';
    $('#query').value = '';
    renderLog();
  }
  await submit({ data, files, key: room.key });
}
async function verify(item) {
  const saved = await channelCall('receipt', { requestId: item.data.requestId });
  if (!room || item.key !== room.key) return;
  if (saved) {
    mergeMessages([saved]);
    renderLog();
    return;
  }
  item.unknown = false;
  item.failed = true;
  item.status = '群记录中尚未找到，可用原标识重试';
  displayOutbox();
}
function channelCall(op, data = {}, signal) {
  return desktop ? ctl(op, data) : client.call(op, data, signal);
}
async function copy(text) {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const parent = modal.open ? modal : document.body,
      el = document.createElement('textarea');
    parent.append(el);
    el.value = text;
    el.select();
    const ok = document.execCommand('copy');
    el.remove();
    if (!ok) {
      window.prompt('请复制以下内容', text);
      return;
    }
  }
  toast('已复制到剪贴板');
}
function renameDialog() {
  const key = room.key;
  const channel = client;
  show(
    '修改群昵称',
    `<form id="renameForm"><label>仅在本群生效<input required maxlength="20" value="${h(room.me)}"></label>
    <div class="buttons"><button class="primary" type="submit">保存</button></div></form>`,
  );
  const form = $('#renameForm');
  form.querySelector('input').select();
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (key !== room?.key) return;
    const button = form.querySelector('button');
    button.disabled = true;
    try {
      const name = await groupCall(key)('rename', { name: form.querySelector('input').value.trim() });
      if (key !== room?.key) return;
      room.me = name;
      if (!desktop) {
        sessionStorage[guestKey] = JSON.stringify(channel.identity);
        $('#myNickname').textContent = name;
      }
      if (form.isConnected) modal.close();
    } catch (error) {
      toast(err(error));
    } finally {
      button.disabled = false;
    }
  };
}

function inviteDialog() {
  if (!room) return;
  show(
    '邀请成员',
    `<p class="sub">同事点开链接，填写昵称即可加入，无需邀请码。</p>
  <label>局域网邀请链接<div class="inline"><input readonly value="${h(inviteURL())}">${btn('copylink', 'Copy', '复制链接', '', 'primary')}</div></label>
  <label>群号 ${h(room.roomId)} · IP 和端口<div class="inline"><input readonly value="${h(room.address)}">${btn('copyip', 'Copy', '', '复制地址', 'secondary')}</div></label>
  <div class="note">加入群聊的成员可查看历史消息、附件和知识，请仅向受邀人员分享。</div>`,
  );
  modal.querySelector('input').onclick = (e) => e.target.select();
}
function needsReview(w) {
  return w?.pending > 0 && w.state !== 'busy' && !w.blocked;
}
function wakeLabel(w) {
  if (w.blocked || needsReview(w)) return '待核对';
  return (
    { busy: '正在回答', error: '异常', starting: '连接中', idle: '已启用' }[w.state] ||
    (w.enabled ? '已启用' : '')
  );
}
function updateWake() {
  const all = room.assistants || [];
  const waiting = all.filter((a) => a.waiting).length;
  const problems = all.filter((a) => a.blocked || needsReview(a) || a.state === 'error');
  const w = all.find((a) => a.waiting) || problems[0] || all.find((a) => a.state === 'busy') || all[0] || {};
  const trigger = $('#wake');
  const status = waiting
    ? waiting + ' 个待处理'
    : problems.length && all.length > 1
      ? problems.length + ' 个异常'
      : all.length > 1
        ? all.length + ' 个'
        : wakeLabel(w) || (all.length ? '已保存' : '');
  trigger.dataset.state = w.state || 'off';
  trigger.dataset.pending = String(all.reduce((total, item) => total + (item.pending || 0), 0));
  trigger.dataset.blocked = String(all.some((a) => a.blocked));
  trigger.title = [w.name || '本机项目助手', status, w.detail].filter(Boolean).join(' · ');
  const badge = trigger.querySelector('small');
  badge.hidden = !status;
  badge.textContent = status;
  return problems
    .map((a) => {
      const name = a.name || '项目助手';
      if (needsReview(a))
        return name + ' 有 ' + a.pending + ' 条回帖待核对，请打开项目助手，选择「核对任务」。';
      return name + ' · ' + (a.detail || (a.blocked ? '本机记录待核对' : '助手异常'));
    })
    .join('　');
}

async function leave(quit = false, end = false) {
  if (!desktop && end) await client.call('endRoom');
  watching?.abort();

  if (desktop) {
    if (quit) {
      watching?.abort();
      await ctl('quit');
      modal.close();
      app.innerHTML = `<div class="splash"><img src="/mark.svg" alt="">同频已退出，可以关闭此窗口。</div>`;
      return;
    }
    for (const [id, x] of outbox) if (x.key === room?.key) outbox.delete(id);
    const key = room?.key;
    const state = await ctl(end ? 'endRoom' : 'leave');
    drafts.delete(key);
    gaps.delete(key);
    modal.close();
    desktopState(state);
    return;
  } else {
    if (!end) await client?.call('leave').catch(() => {});
    delete sessionStorage[guestKey];
    for (const [id, x] of outbox) if (x.key === room?.key) outbox.delete(id);
  }
  modal.close();
  lobbyPage();
}
function confirmClose(quit) {
  if (desktop) {
    const title = quit ? '退出同频' : '离开群聊';
    show(
      title,
      '<p>' +
        (quit
          ? '退出可能中断正在执行的助手任务。已排队内容会保留，重启后核对已投递的任务和回帖。'
          : '将清除本群草稿和助手绑定，下次启动时不会自动加入该群。') +
        '</p><div class="buttons"><span class="spacer"></span>' +
        btn('close', null, '取消', '', 'secondary') +
        btn(quit ? 'yesQuit' : 'yesLeave', null, title, '', 'danger solid') +
        '</div>',
    );
    return;
  }
  const verb = '离开群聊';
  show(
    verb,
    `<p class="sub">本标签页将退出群聊，重新加入时需填写昵称。</p><div class="buttons"><div class="spacer"></div>${btn('close', null, '取消', '', 'secondary')}${btn('yesLeave', null, verb, '', 'danger solid')}</div>`,
  );
}
document.addEventListener('click', async (e) => {
  const link = e.target.closest('a[href]');
  if (desktop && link) {
    e.preventDefault();
    if (!e.isTrusted || !/^https?:\/\//i.test(link.href)) return;
    try {
      await ctl('openURL', { text: link.href });
    } catch {
      show('无法打开浏览器，请复制网址', `<input readonly value="${h(link.href)}">`);
      modal.querySelector('input').select();
    }
    return;
  }
  const b = e.target.closest('button,[data-do]');
  if (b?.dataset.original) {
    const id = b.dataset.original;
    b.disabled = true;
    try {
      const list = await groupCall(room.key)('history.locate', { id });
      if (!b.isConnected) return;
      const ref = list.find((m) => m.id === id);
      if (!ref) throw Error('原消息不可用');
      b.outerHTML = quoteMarkup({ replyTo: id }, ref);
      media.hydrate();
    } catch (error) {
      b.textContent = '引用不可用，点击重试';
      b.disabled = false;
      toast(err(error));
    }
    return;
  }
  if (b && (b.hasAttribute('data-view') || b.hasAttribute('data-download'))) {
    try {
      await media?.open(b.dataset.view || b.dataset.download, !!b.dataset.view);
    } catch (ex) {
      toast(err(ex));
    }
    return;
  }
  if (!e.target.closest('#picker') && !e.target.closest('#draft') && $('#picker')) $('#picker').hidden = true;
  if (!b) return;
  if (b.dataset.mention) {
    insert(b.dataset.mention);
    return;
  }
  if (b.dataset.pick !== undefined) {
    insert(options[+b.dataset.pick].name, true);
    return;
  }
  const act = b.dataset.do;
  if (!act) return;
  const msg = rows.find((x) => x.id === b.closest('[data-key]')?.dataset.key);
  try {
    if (__TONGPIN_DESKTOP__) {
      const bar = b.closest('#taskActions');
      if (bar) return await taskAction(bar, act);
    }
    switch (act) {
      case 'switch': {
        if (room?.key !== b.dataset.group) desktopState(await ctl('select', { group: b.dataset.group }));
        else $('#draft')?.focus();
        break;
      }
      case 'focusSessions':
        $('#sessionSearch')?.focus();
        break;
      case 'settings':
        show(
          '消息通知',
          `<form id="alerts"><label><input type="checkbox" name="enabled" ${lobby.silent ? '' : 'checked'}>新消息提醒</label>
          <label><input type="checkbox" name="preview" ${lobby.preview ? 'checked' : ''}>通知显示发送者和消息摘要</label>
          <p class="sub">正在查看的群聊不弹窗。群聊信息里可单独设置消息免打扰。</p>
          <div class="buttons"><span class="spacer"></span>${btn('close', null, '取消', '', 'secondary')}${btn('saveAlerts', null, '确定', '', 'primary')}</div></form>`,
        );
        break;
      case 'saveAlerts':
        desktopState(
          await ctl('settings', {
            enabled: $('#alerts [name=enabled]').checked,
            preview: $('#alerts [name=preview]').checked,
          }),
        );
        modal.close();
        break;
      case 'silent':
      case 'mute':
        desktopState(await ctl(act));
        break;
      case 'recover': {
        const a = lobby.legacy.find((x) => x.key === b.dataset.group);
        if (a) recoverGroup(a);
        break;
      }
      case 'addRoom':
        mode = 'join';
        desktopState(await ctl('home'));
        break;
      case 'bottom':
        $('#log').scrollTop = $('#log').scrollHeight;
        unseen = 0;
        b.hidden = true;
        break;
      case 'retryPost':
      case 'verifyPost':
      case 'dropPost': {
        const id = b.closest('[data-pending]').dataset.pending,
          item = outbox.get(id);
        if (act === 'dropPost') {
          outbox.delete(id);
          renderLog();
        } else if (act === 'verifyPost') await verify(item);
        else if (!posting && room.online) await submit(item);
        break;
      }
      case 'resources':
        await resources();
        break;
      case 'collect':
        await resources('knowledge', msg);
        break;
      case 'end':
        show(
          '结束本群？',
          '<p>所有成员将断开，其他群继续运行。历史和附件保留。</p>' +
            btn('confirmEnd', null, '结束本群', '', 'danger solid'),
        );
        break;
      case 'confirmEnd':
        await leave(false, true);
        break;
      case 'picture':
      case 'attach': {
        if (!desktop) $(act === 'picture' ? '#imageInput' : '#fileInput').click();
        else {
          const target = media;
          const files = await native.pick(act === 'picture');
          if (target === media) target.select(files);
        }
        break;
      }
      case 'preview':
        previewMode = $('#mdPreview').hidden ? 'on' : 'off';
        preview();
        $('#draft').focus();
        break;
      case 'codecopy':
        await copy(b.closest('.md-code').querySelector('pre code').textContent);
        break;
      case 'diagram-insert':
        insertDiagram();
        break;
      case 'diagram-toggle':
        toggleDiagram(b);
        break;
      case 'diagram-open':
        show(
          'Mermaid 图表',
          '<div class="diagram-large"><button type="button" data-do="diagram-zoom" title="切换原始大小"></button></div>',
          true,
        );
        modal.querySelector('.diagram-large button').append(b.querySelector('img').cloneNode());
        break;
      case 'diagram-zoom':
        b.classList.toggle('original');
        break;
      case 'help':
        help();
        break;
      case 'host':
      case 'join':
        lobby.display = $('[name=name]').value;
        mode = act;
        lobbyPage();
        break;
      case 'members':
        $('#rail').classList.toggle('open');
        break;
      case 'close':
        modal.close();
        break;
      case 'quit':
      case 'leave':
        confirmClose(act === 'quit');
        break;
      case 'yesQuit':
      case 'yesLeave':
        await leave(act === 'yesQuit');
        break;
      case 'rename':
        renameDialog();
        break;
      case 'invite':
        inviteDialog();
        break;
      case 'copylink':
        await copy(inviteURL());
        break;
      case 'copyip':
        await copy(room.address);
        break;
      case 'discussion':
        if (msg) await openDiscussion(msg.id);
        break;
      case 'wake':
        if (desktop) await ctl('assistant.open');
        break;
      case 'send':
        await post();
        break;
      case 'at':
        insert();
        break;
      case 'reply':
        replyTo(msg);
        break;
      case 'cancelReply':
        replyTo(null);
        break;
      case 'copy':
        await copy(summary(msg));
        break;
      case 'before':
        await loadEarlier();
        break;
      case 'between':
        await loadBetween(b);
        break;
      case 'history':
        showHistory();
        break;
      case 'search':
        $('#search').hidden = !$('#search').hidden;
        filtered = '';
        $('#query').value = '';
        renderLog();
        $('#query').focus();
        break;
    }
  } catch (e) {
    toast(err(e));
  }
});
function desktopState(next) {
  if (lobby && next.revision <= lobby.revision) return;
  const oldKey = room?.key;
  const incoming = next.active;
  if (oldKey && oldKey !== incoming?.key && next.groups.some((g) => g.key === oldKey)) keepDraft();
  lobby = next;
  const worker = modal.querySelector('#worker-state');
  if (worker && next.worker) worker.textContent = next.worker.detail;
  if (!incoming) {
    if (room || !$('#connect')) lobbyPage();
    else desk.update(lobby, null);
    return;
  }
  const prior = oldKey === incoming.key ? delivered : drafts.get(incoming.key)?.delivered;
  if (oldKey !== incoming.key) {
    if (modal.open) modal.close();
    start(incoming);
  } else {
    sync(incoming);
  }
  // A hidden window can miss more than one page. Only fill gaps in the
  // live tail, never a jump created intentionally by locating a search hit.
  const first = incoming.messages[0]?.cursor;
  if (prior && prior !== '0' && first && BigInt(first) > BigInt(prior) + 1n) {
    const gap = gaps.get(room.key) || { since: prior };
    gap.until = first;
    gaps.set(room.key, gap);
  }
  if (room.online && gaps.has(room.key)) void fillGap(room.key, gaps.get(room.key));
}
const gaps = new Map();
async function fillGap(key, gap) {
  if (gap.loading) return;
  gap.loading = true;
  try {
    while (BigInt(gap.since) + 1n < BigInt(gap.until)) {
      const { messages } = await ctl('poll', { group: key, since: gap.since });
      if (room?.key !== key || gaps.get(key) !== gap || !messages?.length) return;
      const end = messages.at(-1).cursor;
      if (BigInt(end) <= BigInt(gap.since)) return;
      gap.since = end;
      if (mergeMessages(messages)) renderLog(false);
    }
    gaps.delete(key);
  } catch (error) {
    if (room?.key === key) toast(err(error));
  } finally {
    gap.loading = false;
  }
}

async function init() {
  try {
    document.addEventListener('keydown', (e) => {
      if (!room || modal.open || e.isComposing) return;
      if (e.key === 'Escape') $('#rail')?.classList.remove('open');
      if (e.ctrlKey && !e.altKey && e.key.toLowerCase() === 'f') {
        e.preventDefault();
        if (e.shiftKey) pageSearch();
        else showHistory();
      }
    });
    if (__TONGPIN_DESKTOP__) {
      native = await connectDesktop(desktopState, toast);
      await native.start();
      return;
    }
    const prev = JSON.parse(sessionStorage[guestKey] || 'null');
    if (prev?.roomId && (!invite || prev.roomId === invite)) {
      try {
        start(await guest(prev.roomId, prev.secret, prev.name, prev.serverId));
        return;
      } catch {
        delete sessionStorage[guestKey];
      }
    }
    lobbyPage();
  } catch (e) {
    app.innerHTML = '<div class="splash">' + h(err(e)) + '</div>';
  }
}
init();
