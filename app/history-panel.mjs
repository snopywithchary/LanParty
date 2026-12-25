import { renderMarkdown } from './markdown.mjs';
import { searchHistory } from './library.mjs';

const dateKey = (date) =>
  [
    date.getFullYear(),
    String(date.getMonth() + 1).padStart(2, '0'),
    String(date.getDate()).padStart(2, '0'),
  ].join('-');
const stamp = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
});
const categories = { all: '全部', image: '图片', file: '文件', link: '链接', bot: '助手' };
const extraFields = { filename: '精确文件名', project: '项目', status: '知识状态' };

function highlight(text, query, h, max = Infinity) {
  let value = String(text ?? '').normalize('NFC');
  const key = query.trim().normalize('NFC');
  if (value.length > max) {
    const found = key ? value.toLowerCase().indexOf(key.toLowerCase()) : 0;
    const offset = Math.max(0, found - Math.floor(max / 3));
    value =
      (offset ? '…' : '') + value.slice(offset, offset + max) + (value.length > offset + max ? '…' : '');
  }
  if (!key) return h(value);
  const pattern = new RegExp('(' + key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + ')', 'giu');
  return value
    .split(pattern)
    .map((part, i) => (i % 2 ? '<mark>' + h(part) + '</mark>' : h(part)))
    .join('');
}

// Keep the panel inside the current conversation, leaving desktop session switching available.
export function openHistory({
  chat,
  room,
  call,
  pageSearch,
  face,
  ic,
  h,
  locate,
  reply,
  quoted,
  collect,
  media,
  onClose,
}) {
  const panel = document.createElement('section');
  panel.id = 'chat-history';
  panel.setAttribute('aria-label', '查找聊天记录');
  const el = (id) => panel.querySelector(id);
  const button = (op, icon, title, text = '') =>
    `<button type="button" data-history="${op}" title="${title}" aria-label="${title}">${icon ? ic(icon, 17) : ''}${text}</button>`;
  panel.innerHTML = `
  <div class="history-top">
    ${button('back', 'ArrowLeft', '返回搜索结果')}
    <strong>查找聊天记录</strong><span>${h(room.title)}</span>
    ${button('close', 'X', '关闭聊天记录')}
  </div>
  <div id="history-controls">
    <form id="history-search">${ic('Search', 18)}
      <input type="search" autocomplete="off" id="history-query" maxlength="2000" placeholder="搜索聊天记录、文件名或文件内容" aria-label="搜索聊天记录">
      ${button('clear', 'X', '清空关键词')}
    </form>
    <div id="history-criteria">
      <nav aria-label="记录分类">${Object.entries(categories)
        .map(([kind, name]) => `<button type="button" data-kind="${kind}">${name}</button>`)
        .join('')}</nav>
      <div class="history-options">
        ${button('sender', 'UserRound', '发送人', '发送人')}
        ${button('date', 'CalendarDays', '日期', '日期')}
        ${button('advanced', 'SlidersHorizontal', '更多筛选')}
      </div>
      <div id="history-menu" hidden></div>
    </div>
    <div id="history-filters"></div>
  </div>
  <div id="history-status" role="status"></div>
  <div id="history-error" role="alert" hidden></div>
  <div id="history-results"></div>
  <div id="history-context" hidden></div>`;
  const previous = [...chat.children];
  for (const section of previous) section.inert = true;
  chat.append(panel);
  const input = el('#history-query'),
    results = el('#history-results'),
    context = el('#history-context');
  const menu = el('#history-menu'),
    status = el('#history-status'),
    problem = el('#history-error');
  const clear = el('[data-history=clear]'),
    back = el('[data-history=back]');
  const records = new Map();
  let filters = { kind: 'all' },
    month = new Date(),
    search,
    facets,
    locating,
    debounce,
    retry;
  let scroll = 0,
    target = '',
    closed = false;
  back.hidden = true;
  function hideMenu() {
    facets?.abort();
    if (menu.dataset.open) {
      const owner = el('[data-history=' + menu.dataset.open + ']');
      owner.setAttribute('aria-expanded', 'false');
      if (menu.contains(document.activeElement)) owner.focus();
    }
    menu.hidden = true;
    delete menu.dataset.open;
  }
  function close() {
    if (closed) return;
    closed = true;
    clearTimeout(debounce);
    search?.abort();
    locating?.abort();
    hideMenu();
    panel.remove();
    media.hydrate();
    for (const section of previous) section.inert = false;
    onClose();
  }
  function parameters() {
    const { kind, uid, from, start, end, filename, project, status } = filters;
    const data = { kind, q: input.value.trim(), uid, from, filename, project, status };
    if (start) data.start = new Date(start + 'T00:00:00').getTime();
    if (end) data.end = new Date(end + 'T23:59:59.999').getTime();
    return data;
  }
  function drawFilters() {
    clear.hidden = !input.value;
    for (const tab of panel.querySelectorAll('[data-kind]'))
      tab.setAttribute('aria-pressed', String(tab.dataset.kind === filters.kind));
    const date =
      filters.start === filters.end
        ? filters.start
        : [filters.start || '起始', filters.end || '至今'].join(' 至 ');
    const chips = {
      sender: filters.sender,
      date,
      ...Object.fromEntries(
        Object.keys(extraFields).map((k) => [k, filters[k] && extraFields[k] + ' · ' + filters[k]]),
      ),
    };
    const selected = Object.entries(chips).filter(([, value]) => value);
    el('#history-filters').innerHTML =
      selected
        .map(
          ([id, value]) =>
            `<button type="button" data-remove="${id}" title="移除筛选"><span>${h(value)}</span>${ic('X', 13)}</button>`,
        )
        .join('') + (selected.length ? button('reset', null, '重置筛选', '重置') : '');
  }
  function renderRow(row, inContext = false) {
    const query = input.value;
    const body = highlight(row.text, query, h, inContext ? Infinity : 360);
    // Keep the highlighted excerpt and expose the same validated destinations as chat.
    const links = [];
    if (/https?:\/\//i.test(row.text)) {
      const template = document.createElement('template');
      template.innerHTML = renderMarkdown(row.text);
      for (const link of template.content.querySelectorAll('a[href]')) {
        link.textContent = link.href;
        links.push(link.outerHTML);
      }
    }
    const hits = row.matches || [];
    const attachments = !inContext && hits.length ? hits : row.files || [];
    const cards = attachments
      .map((match) => {
        const data = (row.files || []).find((f) => f.id === match.id);
        const info = media.prepare(data);
        if (!info) return '';
        const hint = [match.digest?.slice(0, 12), match.line ? '第 ' + match.line + ' 行' : '']
          .filter(Boolean)
          .join(' · ');
        return `<div class="history-attachment">${info.preview}
        <button type="button" class="history-file" data-download="${h(match.id)}" title="下载附件">
        ${ic(info.preview ? 'Image' : 'FileText', 19)}
        <span>${highlight(match.name, query, h)}${hint ? '<small>' + h(hint) + '</small>' : ''}
          ${match.excerpt ? '<span class="history-excerpt">' + highlight(match.excerpt, query, h) + '</span>' : ''}
        </span>${ic('Download', 15)}</button></div>`;
      })
      .join('');
    const current = inContext && row.id === target;
    return `<article class="history-hit${current ? ' target' : ''}" data-key="${h(row.id)}" tabindex="-1">
      ${face(row.from, row.role === 'bot')}
      <div class="history-content">
        <div class="history-person"><b>${h(row.from)}</b>${row.role === 'bot' ? '<small class="badge">Codex</small>' : ''}<time>${h(stamp.format(new Date(row.ts)))}</time></div>
        ${quoted?.(row) || ''}
        ${body ? '<div class="history-text">' + body + '</div>' : ''}
        ${links.length ? '<div class="history-text">' + [...new Set(links)].join('<br>') + '</div>' : ''}
        ${cards}
        <div class="history-actions">
          ${inContext ? '' : button('context', 'MessagesSquare', '查看上下文', '上下文')}
          ${button('locate', 'LocateFixed', '定位原消息', '定位')}
          ${button('reply', 'CornerUpLeft', '引用回复', '引用')}
          ${button('collect', 'BookOpen', '加入知识库', '加入知识库')}
        </div>
      </div>
    </article>`;
  }
  function showError(error, again) {
    retry = again;
    problem.innerHTML =
      '<span>' +
      h(error.message || '查询失败，请稍后重试。') +
      '</span>' +
      button('retry', null, '重试', '重试');
    problem.hidden = false;
    status.textContent = '';
  }
  function begin(delay = 0) {
    clearTimeout(debounce);
    search?.abort();
    locating?.abort();
    hideMenu();
    problem.hidden = true;
    drawFilters();
    results.replaceChildren();
    media.hydrate();
    records.clear();
    results.scrollTop = 0;
    status.textContent = '正在查找…';
    if (delay) debounce = setTimeout(() => load(), delay);
    else void load();
  }
  async function load(before) {
    search?.abort();
    search = new AbortController();
    const { signal } = search;
    problem.hidden = true;
    const older = el('[data-history=more]');
    if (older) older.disabled = true;
    try {
      const rows =
        (await searchHistory(call, { ...parameters(), before }, signal, (indexed, total) => {
          status.textContent = indexed < total ? '正在索引群记录 · ' + indexed + ' / ' + total : '正在查找…';
        })) || [];
      if (signal.aborted) return;
      older?.remove();
      const newRows = rows.filter((row) => !records.has(row.id));
      for (const row of newRows) records.set(row.id, row);
      results.insertAdjacentHTML('beforeend', newRows.map((row) => renderRow(row)).join(''));
      media.hydrate();
      if (!records.size) {
        results.innerHTML =
          '<div id="history-empty">' + ic('FileSearch', 33) + '没有找到匹配的聊天记录</div>';
      }
      if (rows.length === 50 && newRows.length) {
        results.insertAdjacentHTML('beforeend', button('more', null, '查看更多记录', '查看更多记录'));
        el('[data-history=more]').dataset.before = rows.at(-1).cursor;
      }
      status.textContent = '';
    } catch (error) {
      if (!signal.aborted) {
        if (older) older.disabled = false;
        showError(error, () => load(before));
      }
    }
  }
  function goBack() {
    locating?.abort();
    problem.hidden = true;
    context.hidden = back.hidden = true;
    context.replaceChildren();
    results.hidden = el('#history-controls').hidden = false;
    results.scrollTop = scroll;
    status.textContent = '';
    const hit = [...results.querySelectorAll('.history-hit')].find((n) => n.dataset.key === target);
    hit?.focus({ preventScroll: true });
  }
  let surrounding = [];
  async function find(row, direct) {
    hideMenu();
    search?.abort();
    const older = el('[data-history=more]');
    if (older) older.disabled = false;
    locating?.abort();
    locating = new AbortController();
    const { signal } = locating;
    problem.hidden = true;
    status.textContent = '正在读取上下文…';
    try {
      const messages = context.hidden ? await call('history.locate', { id: row.id }, signal) : surrounding;
      if (signal.aborted) return;
      if (!messages?.some((m) => m.id === row.id)) throw Error('找不到这条消息。');
      if (direct) {
        close();
        locate(messages, row.id);
        return;
      }
      surrounding = messages;
      target = row.id;
      scroll = results.scrollTop;
      results.hidden = el('#history-controls').hidden = true;
      context.hidden = back.hidden = false;
      status.textContent = '消息上下文';
      context.innerHTML = messages.map((row) => renderRow(row, true)).join('');
      media.hydrate();
      const selected = el('.history-hit.target');
      selected.scrollIntoView({ block: 'center' });
      selected.focus({ preventScroll: true });
    } catch (error) {
      if (!signal.aborted) showError(error, () => find(row, direct));
    }
  }
  function calendar(days) {
    const year = month.getFullYear(),
      n = month.getMonth();
    const marked = new Set(days);
    const today = dateKey(new Date());
    const first = (new Date(year, n, 1).getDay() + 6) % 7;
    const count = new Date(year, n + 1, 0).getDate();
    const dates = Array.from({ length: count }, (_, i) => {
      const value = dateKey(new Date(year, n, i + 1));
      const selected =
        (filters.start || filters.end) &&
        (!filters.start || value >= filters.start) &&
        (!filters.end || value <= filters.end);
      return `<button type="button" data-day="${value}" aria-label="${value}" aria-pressed="${!!selected}"
          ${value === today ? 'aria-current="date"' : ''} class="${marked.has(i + 1) ? 'has-records' : ''}">${i + 1}</button>`;
    });
    menu.innerHTML = `<div class="history-month">${button('prev', 'ChevronLeft', '上个月')}<b>${year} 年 ${n + 1} 月</b>${button('next', 'ChevronRight', '下个月')}</div>
      <div class="history-calendar">${[...'一二三四五六日'].map((d) => '<span>' + d + '</span>').join('')}${'<span></span>'.repeat(first)}${dates.join('')}</div>
      <form id="history-range">
        <label>从<input type="date" name="start" value="${h(filters.start)}"></label>
        <label>至<input type="date" name="end" value="${h(filters.end)}"></label>
        <span class="history-validation" role="alert"></span>
        <div>${button('anyDate', null, '不限日期', '不限日期')}${button('today', null, '今天', '今天')}<button class="primary">应用日期</button></div>
      </form>`;
    el('#history-range').onsubmit = (event) => {
      event.preventDefault();
      const { start, end } = Object.fromEntries(new FormData(event.target));
      if (start && end && start > end) {
        el('.history-validation').textContent = '起始日期应早于或等于截止日期。';
        return;
      }
      setDates(start, end);
    };
  }
  function setDates(start, end = start) {
    filters.start = start || undefined;
    filters.end = end || undefined;
    begin();
  }
  function senders(items) {
    menu.innerHTML = `<input type="search" id="history-person" aria-label="查找发送人" placeholder="搜索发送人">
      <div class="history-people"><button type="button" data-sender="">全部发送人</button>
      ${items
        .map(
          (
            item,
          ) => `<button type="button" data-sender="${h(item.uid || item.name)}" data-uid="${h(item.uid)}" data-name="${h(item.name)}">
        ${face(item.name, item.role === 'bot')}<span>${h(item.name)}</span><small>${h(item.count)}</small></button>`,
        )
        .join('')}</div>`;
    const search = el('#history-person');
    search.oninput = () => {
      const value = search.value.trim().toLowerCase();
      for (const b of menu.querySelectorAll('[data-name]'))
        b.hidden = !b.dataset.name.toLowerCase().includes(value);
    };
    search.onkeydown = (event) => {
      if (event.isComposing || !['ArrowDown', 'Enter'].includes(event.key)) return;
      event.preventDefault();
      const first = menu.querySelector('[data-name]:not([hidden])');
      if (event.key === 'Enter') first?.click();
      else first?.focus();
    };
    search.focus();
  }
  async function openMenu(type, refresh = false) {
    const same = menu.dataset.open === type;
    hideMenu();
    if (same && !refresh) return;
    menu.dataset.open = type;
    menu.hidden = false;
    el('[data-history=' + type + ']').setAttribute('aria-expanded', 'true');
    if (type === 'advanced') {
      menu.innerHTML = `<form id="history-extra">${Object.entries(extraFields)
        .map(([id, label]) => `<label>${label}<input name="${id}" value="${h(filters[id])}"></label>`)
        .join('')}
        <div>${button('page', null, '仅筛选已加载的消息 (Ctrl+Shift+F)', '查找本页')}<button class="primary">应用筛选</button></div></form>`;
      el('#history-extra').onsubmit = (event) => {
        event.preventDefault();
        for (const [key, value] of new FormData(event.target)) filters[key] = value.trim() || undefined;
        begin();
      };
      menu.querySelector('input').focus();
      return;
    }
    facets = new AbortController();
    const { signal } = facets;
    menu.innerHTML = '<p>正在读取…</p>';
    if (!refresh)
      month =
        filters.start || filters.end ? new Date((filters.start || filters.end) + 'T12:00:00') : new Date();
    const year = month.getFullYear(),
      n = month.getMonth();
    // Local midnight may shift relative to UTC during this month.
    const midnights = Array.from({ length: new Date(year, n + 1, 0).getDate() + 1 }, (_, day) =>
      new Date(year, n, day + 1).getTime(),
    );
    try {
      const info = await call(
        'history.facets',
        {
          ...parameters(),
          year,
          month: n + 1,
          offset: month.getTimezoneOffset(),
          midnights,
        },
        signal,
      );
      if (signal.aborted) return;
      if (type === 'date') calendar(info.days || []);
      else senders(info.senders || []);
    } catch (error) {
      if (signal.aborted) return;
      menu.innerHTML =
        '<p>' + h(error.message || '读取失败') + '</p>' + button('retryMenu', null, '重试', '重试');
    }
  }
  function remove(name) {
    const fields = { date: ['start', 'end'], sender: ['sender', 'uid', 'from'] };
    for (const key of fields[name] || [name]) delete filters[key];
    begin();
    if (document.activeElement === document.body) input.focus();
  }
  function focus() {
    if (!context.hidden) goBack();
    hideMenu();
    input.focus();
    input.select();
  }
  panel.onclick = async (event) => {
    const b = event.target.closest('button'),
      data = b?.dataset || {};
    const hit = event.target.closest('.history-hit');
    const row =
      hit &&
      (context.hidden ? records.get(hit.dataset.key) : surrounding.find((m) => m.id === hit.dataset.key));
    if (!menu.contains(event.target) && !['date', 'sender', 'advanced'].includes(data.history)) hideMenu();
    if (data.kind) {
      filters.kind = data.kind;
      return begin();
    }
    if (data.remove) return remove(data.remove);
    if (data.day) return setDates(data.day);
    if (data.sender !== undefined) {
      filters.uid = data.uid || undefined;
      filters.from = data.uid ? undefined : data.name;
      filters.sender = data.name;
      return begin();
    }
    if (event.target.closest('a[href]')) return;
    if (!b && row && context.hidden && !window.getSelection()?.toString()) return find(row, false);
    switch (data.history) {
      case 'close':
        return close();
      case 'page':
        return pageSearch(input.value);
      case 'clear':
        input.value = '';
        input.focus();
        return begin();
      case 'reset':
        filters = { kind: 'all' };
        input.value = '';
        input.focus();
        return begin();
      case 'more':
        return load(data.before);
      case 'retry':
        return retry?.();
      case 'context':
        return find(row, false);
      case 'locate':
        return find(row, true);
      case 'back':
        return goBack();
      case 'reply':
        close();
        return reply(row);
      case 'collect':
        close();
        return collect(row);
      case 'sender':
      case 'advanced':
      case 'date':
        return openMenu(data.history);
      case 'prev':
      case 'next':
        month = new Date(month.getFullYear(), month.getMonth() + (data.history === 'prev' ? -1 : 1), 1);
        return openMenu('date', true);
      case 'today':
        return setDates(dateKey(new Date()));
      case 'anyDate':
        return remove('date');
      case 'retryMenu':
        return openMenu(menu.dataset.open, true);
    }
  };
  panel.onkeydown = (event) => {
    if (event.isComposing) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      if (!menu.hidden) hideMenu();
      else if (!context.hidden) goBack();
      else close();
      return;
    }
    if (!menu.hidden) return;
    const hit = event.target.closest('.history-hit');
    if (hit && event.key === 'Enter' && event.target === hit) {
      event.preventDefault();
      hit.querySelector('[data-history=context],[data-history=locate]').click();
    } else if ((hit || event.target === input) && ['ArrowDown', 'ArrowUp'].includes(event.key)) {
      event.preventDefault();
      const list = [...(context.hidden ? results : context).querySelectorAll('.history-hit')];
      const next = list.indexOf(hit) + (event.key === 'ArrowUp' ? -1 : 1);
      if (next < 0 && context.hidden) input.focus();
      else list[next]?.focus();
    }
  };
  input.oninput = (event) => {
    if (!event.isComposing) begin(220);
  };
  el('#history-search').onsubmit = (event) => {
    event.preventDefault();
    begin();
  };
  begin();
  focus();
  return { close, focus };
}
