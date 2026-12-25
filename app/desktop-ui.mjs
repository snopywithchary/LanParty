// The desktop owns connection and read state. This view only filters the
// current snapshot, so typing in the sidebar does not change the active group.
export function createDesktopUI({ h, ic, btn, face }) {
  const fold = (value) =>
    String(value ?? '')
      .normalize('NFC')
      .trim()
      .toLowerCase();
  const clock = new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
  const date = new Intl.DateTimeFormat('zh-CN', { month: 'numeric', day: 'numeric' });

  function time(ts) {
    if (!ts) return '';
    const d = new Date(ts);
    if (!Number.isFinite(d.getTime())) return '';
    const now = new Date();
    if (now.toDateString() === d.toDateString()) return clock.format(d);
    now.setDate(now.getDate() - 1);
    return now.toDateString() === d.toDateString() ? '昨天' : date.format(d);
  }

  function mosaic(group) {
    const names = (group.faces || []).filter(Boolean).slice(0, 4);
    if (!names.length) names.push(group.title);
    const tiles = names.map((name) => face(name));
    if (names.length === 2) tiles.splice(1, 0, '<span></span>', '<span></span>');
    if (names.length === 3) tiles.push('<span></span>');
    return `<span class="mosaic${names.length === 1 ? ' single' : ''}" aria-hidden="true">${tiles.join('')}</span>`;
  }

  function row(g, selected) {
    const draft = !selected && String(g.draft || '').trim();
    const unread = Math.max(0, Number(g.unread) || 0);
    const status =
      (g.mention ? '<em class="mention">[有人@我]</em> ' : '') +
      (g.online === false ? '<em>重连中</em> ' : '');
    const count = g.muted ? '' : unread > 99 ? '99+' : unread;
    const preview = draft
      ? '<em class="draft">[草稿]</em> ' + h(draft)
      : h(g.preview || (!g.online && g.problem) || '暂无消息');
    return `<button type="button" data-do="switch" data-group="${h(g.key)}" data-room="${h(g.roomId)}"
      data-unread="${unread}" aria-current="${selected}" class="room-link${selected ? ' selected' : ''}${g.muted ? ' muted' : ''}"
      title="${h([g.title, g.roomId, g.online === false && g.problem].filter(Boolean).join(' · '))}">
      ${mosaic(g)}<b>${h(g.title)}</b><time>${h(time(g.ts))}</time>
      <small>${status}${preview}</small>${g.muted ? ic('BellOff', 14) : ''}
      ${unread ? `<i class="unread${g.muted ? ' unread-dot' : ''}" aria-label="${unread} 条未读">${count}</i>` : ''}
    </button>`;
  }

  function groups(lobby, room, search = '') {
    const q = fold(search);
    const items = (lobby?.groups || [])
      .filter((g) => !q || fold(g.title).includes(q) || fold(g.roomId).includes(q))
      .sort((a, b) => (b.ts || 0) - (a.ts || 0));
    if (!items.length) return `<p class="session-empty">${q ? '没有找到相关群聊' : '暂无群聊'}</p>`;
    return items.map((g) => row(g, g.key === room?.key)).join('');
  }

  function dock(lobby, room) {
    const silent = !!lobby?.silent;
    return `${face(room?.me || lobby?.display || '我')}
      ${btn('focusSessions', 'MessagesSquare', '', '搜索群聊', 'selected')}
      <span class="spacer"></span>
      ${btn('silent', silent ? 'BellOff' : 'Bell', '', silent ? '关闭全局静音' : '开启全局静音').replace('<button ', `<button aria-pressed="${silent}" `)}
      ${btn('settings', 'Settings2', '', '提醒设置')}
      ${btn('help', 'CircleHelp', '', '使用指南')}
      ${btn('quit', 'Power', '', '退出同频 LAN')}`;
  }

  function sidebar(lobby, room) {
    return `<nav class="dock" aria-label="同频工具">${dock(lobby, room)}</nav>
      <section class="sessions" aria-label="群聊列表">
        <div class="session-search">
          <label>${ic('Search', 16)}<input id="sessionSearch" type="search" autocomplete="off" placeholder="搜索" aria-label="搜索群名或群号"></label>
          ${btn('addRoom', 'Plus', '', '加入或创建群聊')}
        </div>
        <div class="session-warning alert" role="alert" ${lobby?.warning ? '' : 'hidden'}>${h(lobby?.warning)}</div>
        <div id="switcher" class="saved-groups">${groups(lobby, room)}</div>
      </section>`;
  }

  const rendered = new WeakMap();
  function patch(node, html) {
    if (!node || rendered.get(node) === html) return;
    const previous = node.contains(document.activeElement) ? document.activeElement.dataset : null;
    const top = node.scrollTop;
    node.innerHTML = html;
    rendered.set(node, html);
    if (previous) {
      const target = Array.from(node.querySelectorAll('button')).find(
        (b) => b.dataset.do === previous.do && b.dataset.group === previous.group,
      );
      target?.focus({ preventScroll: true });
    }
    node.scrollTop = top;
  }

  function update(lobby, room) {
    const input = document.getElementById('sessionSearch');
    if (!input) return;
    const list = document.getElementById('switcher');
    const filter = () => patch(list, groups(lobby, room, input.value));
    input.oninput = filter;
    input.onkeydown = (event) => {
      if (event.isComposing) return;
      if (event.key === 'Enter') list.querySelector('button')?.click();
      if (event.key === 'Escape') {
        input.value = '';
        filter();
      }
    };
    filter();
    patch(document.querySelector('#app .dock'), dock(lobby, room));
    const warning = document.querySelector('.session-warning');
    warning.hidden = !lobby?.warning;
    if (warning.textContent !== (lobby?.warning || '')) warning.textContent = lobby?.warning || '';
    patch(document.querySelector('.legacy-groups'), legacy(lobby));
  }

  function legacy(lobby) {
    if (!lobby?.legacy?.length) return '';
    return (
      '<h2>待核验旧群</h2>' +
      lobby.legacy
        .map(
          (g) => `<button type="button" data-do="recover" class="room-link"
      data-group="${h(g.key)}" title="${h([g.name, g.address, g.roomId].filter(Boolean).join(' · '))}">
      <span>${h(g.title || g.roomId || '旧单群')}</span><small>${g.roomId ? '核验身份' : '恢复群主身份'}</small></button>`,
        )
        .join('')
    );
  }

  function home(lobby, hosting) {
    const form = globalThis.document?.getElementById('connect');
    const address =
      form?.elements.address?.value ?? lobby?.active?.address ?? lobby?.groups?.[0]?.address ?? '';
    const name = form?.elements.name?.value ?? lobby?.display ?? '';
    return `<div class="layout">${sidebar(lobby, null)}
      <main class="desktop-home">
        <section class="setup">
          <h1>同频 LAN</h1>
          <div class="tabs">
            <button type="button" data-do="host" class="${hosting ? 'chosen' : ''}" aria-pressed="${!!hosting}">创建群聊</button>
            <button type="button" data-do="join" class="${hosting ? '' : 'chosen'}" aria-pressed="${!hosting}">加入群聊</button>
          </div>
          <form id="connect">
            <label>服务器地址${hosting ? '' : '或群专属链接'}<input name="address" required autocomplete="off" placeholder="192.168.1.20:7799" value="${h(address)}"></label>
            <label>我的昵称<input name="name" maxlength="20" autocomplete="nickname" required value="${h(name)}"></label>
            ${hosting ? '<label>群聊名称<input name="title" maxlength="36" placeholder="例如 采集与显示联调" required></label>' : '<label>群号<input name="roomId" inputmode="numeric" placeholder="10 位群号，使用链接时可留空"></label>'}
            <div class="alert" id="login-error" role="alert" hidden></div>
            <button class="primary go" type="submit">${hosting ? '创建并进入' : '加入群聊'} ${ic('ArrowRight')}</button>
          </form>
        </section>
        <section class="legacy-groups">${legacy(lobby)}</section>
      </main>
    </div>`;
  }

  return { sidebar, groups, update, home };
}
