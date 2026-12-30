import {
  Bot,
  Plus,
  Paperclip,
  History,
  Settings2,
  Pause,
  Play,
  SendHorizontal,
  Square,
  ArrowUp,
  ArrowDown,
  CornerDownLeft,
  Trash2,
  Pencil,
  X,
  ChevronRight,
  ShieldCheck,
  MessageCircle,
  Check,
  Clipboard,
  RotateCw,
  UsersRound,
  Folder,
  Share2,
} from 'lucide';
import { renderMarkdown } from './markdown.mjs';
const icons = {
  Bot,
  Plus,
  Paperclip,
  History,
  Settings2,
  Pause,
  Play,
  SendHorizontal,
  Square,
  ArrowUp,
  ArrowDown,
  CornerDownLeft,
  Trash2,
  Pencil,
  X,
  ChevronRight,
  ShieldCheck,
  MessageCircle,
  Check,
  Clipboard,
  RotateCw,
  UsersRound,
  Folder,
  Share2,
};
export const h = (s) =>
  String(s ?? '').replace(
    /[&<>"']/g,
    (k) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[k],
  );
export const icon = (key, size = 16) =>
  `<svg width="${size}" height="${size}" viewBox="0 0 24 24" stroke="currentColor" fill="none" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${icons[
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
export function button(op, label, i = '', cls = '', attr = '', tip = label) {
  return `<button type="button" class="${cls}" data-do="${op}" aria-label="${h(tip)}" title="${h(tip)}" ${attr}>${i ? icon(i) : ''}${h(label)}</button>`;
}
const modeName = { direct: '同频控制', verify: '正在核对', '': '会话已释放' };
export function state(s) {
  if (s.blocked) return '需要核对';
  if (!s.enabled) return s.state === 'starting' ? '准备中' : s.state === 'error' ? '需要检查' : '已停用';
  if (s.waiting) return s.waiting === 'question' ? '等待回答' : '等待审批';
  if (s.state === 'busy') return s.target === 'group' ? '判断分组' : '执行中';
  if (s.pending) return '待核对';
  if (s.writerBusy) return '会话被占用';
  if (s.state === 'error') return '需要检查';
  if (s.paused) return '队列已暂停';
  return s.registered ? '空闲' : '群已断线';
}

export const skeleton = `<div class="studio-side">
 <header><img src="/mark.svg" alt=""><b>项目助手</b></header>
 <div class="studio-groups"></div>
 <footer>仅显示我的助手</footer>
 </div>
 <div class="studio-main">
 <div class="studio-head"></div>
 <div class="studio-body">
 <div class="thread-main">
 <div class="turn-feed" tabindex="0" aria-label="会话"></div>
 <div class="turn-prompts" aria-live="polite"></div>
 <div class="composer">
  <div class="quick"></div>
  <div class="input-box">
   <div class="file-list"></div>
   <textarea id="local-input" rows="3" maxlength="200000" aria-label="本机输入" placeholder="给助手发送本机消息…"></textarea>
   <div class="composer-tools">${button('attach', '', 'Paperclip', '', '', '选择图片或文件')}<small id="hint"></small><span class="spacer"></span><div class="send-tools"></div></div>
  </div>
  <div id="target"></div>
 </div>
 </div>
 <div class="studio-queue"></div>
 </div>
 </div>`;

export function sidebar(groups, selected) {
  return (
    groups
      .map(
        (g) => `<section data-group="${h(g.key)}">
 <div class="group-title"><span class="pilot-dot ${g.online ? 'online' : ''}"></span><b title="${h(g.name)}">${h(g.name)}</b>${button('new', '', 'Plus', '', '', '在' + g.name + '新建助手')}</div>
 ${g.assistants.map((s) => `<button data-do="select" data-id="${h(s.assistantId)}" class="studio-choice ${selected.key === g.key && selected.id === s.assistantId ? 'chosen' : ''}" data-state="${h(s.state)}"><span class="bot-square">${icon('Bot', 19)}</span><span><strong>${h(s.name || '未命名助手')}</strong><small>${state(s)}</small></span>${s.queued ? '<em>' + s.queued + '</em>' : ''}</button>`).join('') || button('new', '创建首个助手', '', 'empty-new')}</section>`,
      )
      .join('') || '<p>请先在同频中加入群聊。</p>'
  );
}

export function heading(s, g, history) {
  if (!s) return `<strong>${h(g?.name || '项目助手')}</strong>`;
  return `<div class="identity"><strong>${h(s.name)}</strong><small title="${h(s.detail)}">${h(g.name)} · ${s.enabled ? '已启用' : '未启用'} · ${state(s)} · ${s.writerBusy ? '队列已暂停' : modeName[s.mode] || '会话已释放'}</small></div>
 <div class="head-actions">
 ${s.pending && s.state !== 'busy' ? button('review', '核对任务', 'RotateCw', 'secondary') : ''}
 ${button('history', history ? '当前会话' : '历史记录', history ? 'MessageCircle' : 'History')}
 ${!s.enabled && !s.blocked ? button('enable', '启用', 'Play', 'secondary') : ''}
 ${button('settings', '设置', 'Settings2')}</div>`;
}

export function entry(e, index, history = false) {
  const t = h(e.text);
  switch (e.kind) {
    case 'user':
    case 'input':
      return `<article class="self-line"><small>${h(e.detail || '输入')}</small><div>${t}</div></article>`;
    case 'summary':
      return `<details class="process"><summary>${icon('ChevronRight', 14)}思考摘要</summary><pre>${t}</pre></details>`;
    case 'tool': {
      const status = { pending: '等待中', completed: '已完成', failed: '失败' }[e.method] || '执行中';
      return `<details class="process"><summary>${icon('ChevronRight', 14)}<b>${h(status)}</b><span>${t || '工具调用'}</span></summary><pre>${h(e.detail || '暂无输出')}</pre></details>`;
    }
    case 'item':
    case 'output':
    case 'diff':
    case 'review':
      return `<details class="process"><summary>${icon('ChevronRight', 14)}${e.kind === 'output' ? '命令输出' : t}</summary><pre>${e.kind === 'output' ? t : h(e.detail || '暂无输出')}</pre></details>`;
    case 'error':
      return `<p class="turn-error">${t} ${h(e.detail)}</p>`;
    case 'text':
      return `<div class="delta">${t}</div>`;
    case 'localDone':
    case 'answer':
      return `<article class="assistant-line"><small>${icon('Bot')}${history ? '会话记录' : e.kind === 'localDone' ? '仅本机' : '群任务答复'}</small>${renderMarkdown(e.text)}
   <div class="entry-controls" data-index="${index}">${button('copy', '复制', 'Clipboard')}${!history && e.kind === 'localDone' ? button('share', '分享到本群', 'Share2') : ''}</div></article>`;
    default:
      return '<p class="turn-note">' + t + '</p>';
  }
}

const decisions = {
  accept: '允许一次',
  acceptForSession: '本会话允许',
  decline: '拒绝',
  cancel: '取消任务',
};
export function promptAnswers(panel, prompt) {
  const answers = Object.create(null);
  for (const [i, q] of (prompt.questions || []).entries()) {
    const value =
      panel.querySelector('[name=other' + i + ']').value.trim() ||
      panel.querySelector('[name=q' + i + ']:checked')?.value;
    if (!value) throw Error('请回答全部问题。');
    answers[q.id] = [value];
  }
  return answers;
}

const approvalTitles = {
  'item/fileChange/requestApproval': '文件修改审批',
  'item/commandExecution/requestApproval': '命令执行审批',
  'item/permissions/requestApproval': '权限申请',
};
export function promptCard(p) {
  const questions = (p.questions || [])
    .map(
      (q, i) => `<fieldset><legend>${h(q.header)} · ${h(q.question)}</legend>
 ${(q.options || []).map((o) => `<label><input type="radio" name="q${i}" value="${h(o.label)}"><span>${h(o.label)} <small>${h(o.description)}</small></span></label>`).join('')}
 <input type="${q.isSecret ? 'password' : 'text'}" name="other${i}" aria-label="${h(q.question)}" autocomplete="off" placeholder="也可以直接填写回答"></fieldset>`,
    )
    .join('');
  return `<section data-prompt="${h(p.id)}" class="prompt-card">
 <b>${icon(p.kind === 'question' ? 'MessageCircle' : 'ShieldCheck')}${p.kind === 'question' ? '需要回答' : approvalTitles[p.method] || '执行审批'}</b>
 <pre>${h(p.text)}${p.detail ? '\n' + h(p.detail) : ''}</pre>
 ${questions}
 <div class="prompt-buttons">${p.kind === 'question' ? button('respond', '提交回答', 'Check', 'primary') : (p.choices || []).map((choice) => button('respond', decisions[choice] || choice, '', choice === 'accept' ? 'primary' : 'secondary', 'data-choice="' + h(choice) + '"')).join('')}</div>
 </section>`;
}

export function queueView(s, list) {
  if (!s) return '';
  const controls = button(
    s.paused ? 'resume' : 'pause',
    s.paused ? '继续' : '暂停',
    s.paused ? 'Play' : 'Pause',
    'secondary',
    s.enabled ? '' : 'disabled',
  );
  const items = list
    .map((m, i) => {
      const local = m.role === 'local',
        paused = m.discussionState === 'paused';
      const canSteer =
        (!m.operation || m.operation === 'owner') &&
        s.mode === 'direct' &&
        (s.target === 'reply' || (local && s.target === 'local')) &&
        !paused;
      return `<li data-item="${h(m.id)}"><small>${i + 1} · ${local ? '本机' : h(m.from)}${paused ? ' · 讨论暂停' : ''}</small>
   <p>${h(m.text || '附件')}</p>
   ${m.operation === 'pending' ? '<strong>项目操作待确认 · ' + (m.role === 'bot' ? '助手，所属成员 ' + h(m.by) : '群成员') + ' · 结果回到本群</strong>' : m.operation === 'approved' ? '<strong>已允许本次执行</strong>' : ''}<small>${(m.files || []).map((f) => h(f.name)).join(' · ')}</small>
   <div class="item-controls">${m.operation === 'pending' ? button('approveOperation', '允许本次执行', '', 'primary') + button('cancel', '拒绝', '', 'danger') : ''}
    ${m.operation === 'pending' ? '' : button('up', '', 'ArrowUp', '', i ? '' : 'disabled', '上移') + button('down', '', 'ArrowDown', '', i + 1 < list.length ? '' : 'disabled', '下移')}
    ${local ? button('edit', '', 'Pencil', '', '', '编辑') : ''}
    ${canSteer ? button('insert', '', 'CornerDownLeft', '', '', '插入当前轮') : ''}
    ${m.operation === 'pending' ? '' : button('cancel', '', 'X', '', '', '取消排队')}</div></li>`;
    })
    .join('');
  return `<header><strong>待投递 ${list.filter((m) => m.operation !== 'pending').length}</strong>${controls}</header>
 <small>${s.paused ? '已暂停 · 仍可接收输入' : s.registered ? '按顺序自动投递' : '离线 · 只投递本机输入'}</small>
 <ol>${items || '<p class="queue-empty">队列为空</p>'}</ol>
 ${list.length ? button('clear', '清空待投递', 'Trash2', 'danger') : ''}
 ${button('failures', '失败记录', 'History')}`;
}

export function select(name, caption, items, value) {
  const options = [...items];
  if (value && !options.some(([id]) => id === value)) options.push([value, value]);
  return `<select name="${name}" aria-label="${caption}" title="${caption}">${options.map(([id, title]) => `<option value="${h(id)}" ${id === value ? 'selected' : ''}>${h(title)}</option>`).join('')}</select>`;
}
export function selectors(cfg, models) {
  const current = models.find((m) => m.model === cfg.model) || models.find((m) => m.default);
  const efforts = current?.efforts || ['low', 'medium', 'high'];
  return [
    select('model', '模型', [['', '默认模型'], ...models.map((m) => [m.model, m.name])], cfg.model),
    select(
      'effort',
      '推理强度',
      [
        ['', '默认强度'],
        ...efforts.map((x) => [
          x,
          {
            minimal: '最低',
            low: '低',
            medium: '中',
            high: '高',
            xhigh: '极高',
          }[x] || x,
        ]),
      ],
      cfg.effort,
    ),
    select(
      'reviewer',
      '审批方式',
      [
        ['user', '人工审批'],
        ['auto_review', '自动审批'],
      ],
      cfg.reviewer || 'user',
    ),
    select(
      'sandbox',
      '访问范围',
      [
        ['readOnly', '只读'],
        ['workspaceWrite', '工作区读写'],
      ],
      cfg.sandbox || 'readOnly',
    ),
  ].join('');
}
