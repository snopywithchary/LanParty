// The Go server can rebuild the text index while handling a search. Keep
// progress optional so short searches and the existing Node server need no poll.
export async function searchHistory(call, query, signal, onProgress) {
  if (!onProgress) return call('history.search', query, signal);
  const done = new AbortController();
  const active = AbortSignal.any([signal, done.signal]);
  let timer;
  async function check() {
    if (active.aborted) return;
    try {
      const { indexed, total } = await call('history.progress', {}, active);
      if (active.aborted) return;
      onProgress(indexed, total);
      if (indexed < total) timer = setTimeout(check, 1000);
    } catch {
      // Progress is best effort. The search itself reports any request error.
    }
  }
  timer = setTimeout(check, 500);
  try {
    return await call('history.search', query, signal);
  } finally {
    clearTimeout(timer);
    done.abort();
  }
}

export async function library({
  room,
  lobby,
  h,
  show,
  local,
  openHistory,
  call,
  locate,
  reply,
  toast,
  modal,
  tab,
  source,
}) {
  const el = (s) => modal.querySelector(s);
  const time = (ts) => new Date(ts).toLocaleString('zh-CN');
  const button = (cmd, label, id = '') =>
    '<button type="button" class="link" data-action="' +
    cmd +
    '" data-id="' +
    h(id) +
    '">' +
    h(label) +
    '</button>';
  const links = (ids) => (ids ?? []).map((id, i) => button('locate', '原文 ' + (i + 1), id)).join('');
  const attr = (label, name, value = '') =>
    '<label>' + h(label) + '<input name="' + name + '" value="' + h(value) + '"></label>';
  const row = (body) => '<section class="resource-row">' + body + '</section>';
  const tabs = { summary: '群摘要', knowledge: '知识库', settings: '设置' };
  const sections = openHistory ? { ...tabs, history: '查找聊天记录' } : { history: '历史与文件', ...tabs };
  show(
    h(room.title),
    '<nav class="resource-tabs">' +
      Object.entries(sections)
        .map(([k, v]) => button('tab', v, k))
        .join('') +
      '</nav><div id="resources"></div>',
    true,
  );
  const view = el('#resources');
  let request;
  // close is queued. A previous dialog can finish closing after this group
  // has reused the same element. Keep listening for this view's own close.
  function onClose() {
    if (modal.open && view.isConnected) return;
    modal.removeEventListener('close', onClose);
    request?.abort();
  }
  modal.addEventListener('close', onClose);
  let page = [],
    items = [],
    notes = [],
    before,
    filter = {},
    offset = 0;
  function propose(ids, title, text, replaces = '', projects = '') {
    view.innerHTML =
      '<form id="proposal">' +
      attr('标题', 'title', title) +
      attr('适用项目 · 留空为全群', 'projects', projects) +
      '<label>结论<textarea name="text" rows="5" maxlength="4000">' +
      h(text) +
      '</textarea></label>' +
      links(ids) +
      '<button class="primary">提交候选</button></form>';
    el('#proposal').onsubmit = async (e) => {
      e.preventDefault();
      try {
        await call('knowledge.review', {
          action: 'propose',
          sourceIds: ids,
          replaces,
          ...Object.fromEntries(new FormData(e.target)),
        });
        source = null;
        await render('knowledge');
      } catch (e) {
        toast(e.message);
      }
    };
  }
  async function render(section) {
    request?.abort();
    request = new AbortController();
    const { signal } = request;
    const currentView = () => !signal.aborted && modal.open && view.isConnected;
    const read = async (action, params) => {
      try {
        const result = await call(action, params, signal);
        if (currentView()) return result;
      } catch (error) {
        if (currentView()) throw error;
      }
    };
    tab = section;
    for (const b of modal.querySelectorAll('[data-action=tab]'))
      b.classList.toggle('selected', b.dataset.id === tab);
    if (tab === 'history') {
      if (openHistory) {
        modal.close();
        return openHistory();
      }
      page = (await read('history.search', { ...filter, before })) ?? [];
      if (!currentView()) return;
      view.innerHTML =
        '<form id="lookup"><div class="inline"><input name="q" placeholder="搜索群记录和文件正文" value="' +
        h(filter.q) +
        '"><button class="primary">搜索</button></div><details><summary>筛选条件</summary><div class="fields">' +
        [
          ['发言人', 'from'],
          ['精确文件名', 'filename'],
          ['项目', 'project'],
          ['知识状态', 'status'],
        ]
          .map(([label, key]) => attr(label, key, filter[key]))
          .join('') +
        '<label>起始日期<input type="date" name="start"></label><label>截止日期<input type="date" name="end"></label></div></details></form>' +
        (page
          .map((m, i) =>
            row(
              '<small>' +
                h(m.from) +
                ' · ' +
                time(m.ts) +
                '</small><p>' +
                h(m.text) +
                '</p>' +
                (m.matches ?? [])
                  .map(
                    (f) =>
                      '<p>' +
                      h(f.name) +
                      ' · ' +
                      h(f.digest?.slice(0, 12)) +
                      (f.line ? ' · 第 ' + f.line + ' 行' : '') +
                      '<br>' +
                      h(f.excerpt) +
                      '</p>',
                  )
                  .join('') +
                button('locate', '查看前后文', m.id) +
                button('reference', '引用', i) +
                button('collect', '加入知识库', i),
            ),
          )
          .join('') || '<p>没有找到匹配的内容。</p>') +
        (page.length === 50 ? button('older', '更早的结果') : '');
      el('#lookup').onsubmit = (e) => {
        e.preventDefault();
        filter = Object.fromEntries([...new FormData(e.target)].filter(([, value]) => value !== ''));
        before = undefined;
        if (filter.start) filter.start = Date.parse(filter.start + 'T00:00:00');
        if (filter.end) filter.end = Date.parse(filter.end + 'T23:59:59.999');
        render(tab).catch((e) => toast(e.message));
      };
    } else if (tab === 'summary') {
      const state = await read('summary.get', { offset });
      if (!state) return;
      notes = [];
      const entry = (x) => {
        notes.push(x);
        return row(
          h(x.text) +
            (x.owner ? ' · ' + h(x.owner) : '') +
            '<br>' +
            links(x.sourceIds) +
            button('candidate', '加入知识库', notes.length - 1),
        );
      };
      const current = state.current;
      view.innerHTML =
        '<p>覆盖到 ' +
        (current ? '记录 ' + current.end + ' · ' + time(current.at) : '暂无摘要') +
        ' · 待整理 ' +
        state.pending +
        ' 条' +
        (state.job?.state ? ' · ' + h(state.job.state) : '') +
        '</p>' +
        button('request', '立即整理') +
        button('tab', '刷新', 'summary') +
        (current
          ? [
              ['progress', '当前进展'],
              ['openQuestions', '未决问题'],
              ['actions', '待办'],
            ]
              .map(
                ([k, label]) =>
                  '<h3>' + label + '</h3>' + (current.currentSummary?.[k] ?? []).map(entry).join(''),
              )
              .join('')
          : '') +
        '<h3>历史纪要</h3>' +
        (state.revisions ?? [])
          .map(
            (r) =>
              '<details><summary>v' +
              r.version +
              ' · ' +
              time(r.at) +
              '</summary>' +
              (r.batchNotes ?? []).map(entry).join('') +
              '</details>',
          )
          .join('') +
        (offset ? button('newNotes', '上一页') : '') +
        (offset + 10 < state.version ? button('oldNotes', '下一页') : '');
    } else if (tab === 'knowledge') {
      const k = await read('knowledge.search', { history: true, source: source?.id });
      if (!k) return;
      items = k.items ?? [];
      view.innerHTML =
        (source ? row(h(source.text || source.files?.[0]?.name) + button('propose', '加入知识库')) : '') +
        '<div class="inline"><input id="findNote" placeholder="标题、正文或项目"><select id="kind"><option value="">全部状态</option>' +
        ['已生效', '待确认', '待核对', '已替代', '已废止', '来源待核对']
          .map((s) => '<option>' + s + '</option>')
          .join('') +
        '</select></div>' +
        (items
          .map((x, i) => {
            const pending = ['待确认', '待核对'].includes(x.status),
              old = items.find((y) => y.id === x.replaces);
            return (
              '<section class="resource-row" data-note="' +
              i +
              '"><b>' +
              h(x.title) +
              '</b> · ' +
              h(x.status) +
              (x.version ? ' v' + x.version : '') +
              ' · ' +
              h(x.projects || '全群通用') +
              '<p>' +
              h(x.text) +
              '</p><small>' +
              h(x.author) +
              (x.reviewer ? ' · ' + h(x.reviewer) + ' ' + time(x.reviewedAt) + ' ' + h(x.reason) : '') +
              '</small><br>' +
              links(x.sourceIds) +
              (old
                ? '<blockquote>上一版 v' +
                  old.version +
                  ' · ' +
                  h(old.text) +
                  links(old.sourceIds) +
                  '</blockquote>'
                : '') +
              (x.status === '已生效' ? button('revise', '提出修订', i) : '') +
              (k.canReview && (pending || x.status === '已生效')
                ? '<form data-review="' +
                  i +
                  '">' +
                  (pending
                    ? attr('标题', 'title', x.title) +
                      attr('适用项目', 'projects', x.projects) +
                      '<label>合并来源<select name="merge"><option value="">仅本条</option>' +
                      items
                        .filter((y) => y.id !== x.id && ['待确认', '待核对'].includes(y.status))
                        .map((y) => '<option value="' + h(y.id) + '">' + h(y.title) + '</option>')
                        .join('') +
                      '</select></label><textarea name="text" rows="3">' +
                      h(x.text) +
                      '</textarea>'
                    : '') +
                  attr('修订或废止原因', 'reason') +
                  (pending ? button('approve', '确认生效', i) : '') +
                  button('retire', '废止', i) +
                  '</form>'
                : '') +
              '</section>'
            );
          })
          .join('') || '<p>暂无关联条目。</p>');
      el('#findNote').oninput = el('#kind').onchange = () => {
        for (const n of view.querySelectorAll('[data-note]')) {
          const x = items[n.dataset.note];
          n.hidden =
            !!(el('#kind').value && el('#kind').value !== x.status) ||
            !(x.title + x.text + x.projects).toLowerCase().includes(el('#findNote').value.toLowerCase());
        }
      };
    } else {
      const k = await read('knowledge.search', {});
      if (!k) return;
      const maintainers = new Set(k.maintainers);
      view.innerHTML =
        '<p>群号 ' +
        h(room.roomId) +
        '</p>' +
        (local
          ? row(
              '<b>后台摘要 · <span id="worker-state" role="status">' +
                h(lobby.worker.detail) +
                '</span></b><p>启用后，本机为已加入的群轮流整理摘要，每次只处理一批。群资料可能发送到外部模型服务，消耗本机账号额度和设备资源。可随时暂停。</p>' +
                button('consent', lobby.worker.enabled ? '暂停接单' : '我同意并启用后台摘要'),
            ) +
            '<details><summary>本机群身份公钥</summary>' +
            h(room.publicKey) +
            '</details>'
          : '') +
        (room.owner
          ? '<h3>知识维护人</h3>' +
            room.members
              .filter((m) => m.role === 'human' && !m.owner)
              .map((m) =>
                row(
                  h(m.name) +
                    button(
                      maintainers.has(m.uid) ? 'revoke' : 'grant',
                      maintainers.has(m.uid) ? '取消维护人' : '设为维护人',
                      m.uid,
                    ),
                ),
              )
              .join('') +
            '<button data-do="end" class="danger">结束本群</button>'
          : '');
    }
  }
  modal.onclick = async (event) => {
    const b = event.target.closest('[data-action]');
    if (!b || !view.isConnected) return;
    const { action, id } = b.dataset;
    try {
      if (action === 'tab') {
        source = null;
        await render(id);
      }
      if (action === 'older') {
        before = page.at(-1).cursor;
        await render(tab);
      }
      if (action === 'locate') {
        const records = await call('history.locate', { id });
        modal.close();
        locate(records, id);
      }
      if (action === 'reference') {
        modal.close();
        reply(page[id]);
      }
      if (action === 'collect') {
        source = page[id];
        await render('knowledge');
      }
      if (action === 'request') {
        await call('summary.request');
        await render(tab);
      }
      if (action === 'newNotes' || action === 'oldNotes') {
        offset += action === 'oldNotes' ? 10 : -10;
        await render(tab);
      }
      if (action === 'propose')
        propose([source.id], source.files?.[0]?.name || source.text.slice(0, 40), source.text);
      if (action === 'candidate') propose(notes[id].sourceIds, notes[id].text.slice(0, 40), notes[id].text);
      if (action === 'revise') {
        const x = items[id];
        propose(x.sourceIds, x.title, x.text, x.id, x.projects);
      }
      if (action === 'approve' || action === 'retire') {
        await call('knowledge.review', {
          action,
          id: items[id].id,
          ...Object.fromEntries(new FormData(b.closest('form'))),
        });
        await render(tab);
      }
      if (action === 'consent') {
        b.disabled = true;
        try {
          lobby.worker = await call('summaryConsent', { enabled: !lobby.worker.enabled });
          if (modal.open && view.isConnected) await render(tab);
        } finally {
          b.disabled = false;
        }
      }
      if (action === 'grant' || action === 'revoke') {
        await call('knowledge.review', { action: 'maintain', uid: id, enabled: action === 'grant' });
        await render(tab);
      }
    } catch (e) {
      toast(e.message);
    }
  };
  await render(tab || (openHistory ? 'summary' : 'history'));
}
