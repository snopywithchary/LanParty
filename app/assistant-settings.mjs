import { h, button, selectors } from './assistant-view.mjs';

function reviewNote(review) {
  if (!review) return '';
  const lines = [
    '原会话 ' + review.thread,
    review.replyTo && '原问题 ID ' + review.replyTo,
    review.clientId && '任务 ID ' + review.clientId,
  ].filter(Boolean);
  const title = review.reviewed ? '旧任务已人工核对' : '旧任务待人工核对';
  return `<details class="legacy-review" ${review.reviewed ? '' : 'open'}><summary>${title}</summary>
    <p>请对照原会话和群历史检查回帖。同频不会自动重投。</p>
    ${lines.map((text) => '<div>' + h(text) + '</div>').join('')}
    ${review.reviewed ? '' : '<label class="tick"><input type="checkbox" name="reviewedLegacy">已核对，保存后标记为完成</label>'}
  </details>`;
}

export function values(cfg) {
  const { thread, sessionMode, ...settings } = cfg;
  return { ...settings, allowed: (cfg.people || []).map((p) => p.uid) };
}

export async function configure({ dialog, call, group, status, models, onSave }) {
  const cfg = await call('binding');
  const members = new Map((cfg?.people || []).map((m) => [m.uid, m.name]));
  for (const m of group.members || []) if (m.role === 'human') members.set(m.uid, m.name);
  const everyone = cfg?.allMembers ?? true;
  const locked = status && (status.queued || status.pending || status.state === 'busy');
  const canKeep = cfg?.groupTools && cfg.thread;
  const sessionTip = canKeep
    ? '已启用群历史查询和附件工具。更换目录或会话后，原会话仍保留在 Codex 中。'
    : '同频将新建独立会话，启用群历史查询和附件工具。';
  dialog.className = 'wide';
  dialog.innerHTML = `<header><h2>${cfg ? '助手设置' : '创建项目助手'}</h2>${button('close', '', 'X', 'tiny', '', '关闭')}</header>
 <form id="binding">
 <p class="studio-sub">${h(group.name)} · 归属 ${h(group.me)} · 本机保存</p>
 ${reviewNote(cfg?.legacyReview)}
 ${status?.blocked ? '<p class="turn-error">' + h(status.detail) + '</p>' : ''}
 <div class="pair"><label>助手名称<input name="name" required maxlength="20" placeholder="例如 采集助手" value="${h(cfg?.name)}"></label>
 <label>项目<input name="project" maxlength="32" value="${h(cfg?.project)}" placeholder="群成员可见"></label></div>
 <label>负责内容<textarea name="responsibility" maxlength="512" rows="2" placeholder="描述擅长的任务，让群内助手知道何时邀请它">${h(cfg?.responsibility)}</textarea></label>
 <div class="config-panel">
 <label for="root">项目目录</label>
 <input name="root" id="root" required value="${h(cfg?.root)}" placeholder="项目绝对路径" ${locked ? 'readonly' : ''}>
 <label for="session-mode">会话来源</label>
 <select id="session-mode" name="sessionMode" ${locked ? 'disabled' : ''}>
   ${canKeep ? '<option value="">沿用当前会话</option>' : ''}
   <option value="new">新建空白会话</option>
   <option value="copy">复制已有会话</option>
 </select>
 <small id="source-tip">${locked ? '有未完成的任务，暂时不能更换目录或会话。' : sessionTip} 同一目录的多个助手可能同时修改相同文件。</small>
 <section id="copy-session" hidden>
   <div class="inline"><select id="source-list" aria-label="本机已有会话"><option value="">选择本机已有会话</option></select>
   ${button('threads', '读取会话', '', 'secondary')}${button('moreThreads', '更多', '', 'secondary', 'hidden')}</div>
   <input name="thread" disabled aria-label="原会话 ID" placeholder="也可粘贴 Codex 会话 ID 或链接" autocomplete="off">
   <small>项目目录留空时自动带出。筛选近期完整问答，首次本机提问时作为背景提供给新会话。原会话保持不变。</small>
 </section>
 <div id="cli-status" role="status" data-state="checking">正在检测 ACP 适配器…</div>
 <details id="cli-config"><summary>Codex ACP 与 CLI 设置</summary><label>ACP 适配器<input name="adapter" placeholder="默认使用内置适配器，可指定其他程序" value="${h(cfg?.adapter)}"></label><div class="inline"><input name="exe" aria-label="CLI 路径" placeholder="自动检测本机 Codex，可指定 codex.exe" value="${h(cfg?.exe)}">${button('check', '重新检测', '', 'secondary')}</div></details>
 </div>
 <div class="config-options">${selectors(cfg || {}, models)}</div>
 <small>审批与工作区权限独立设置。模型和权限变更从下一轮生效。</small>
 <small>本人在消息任意位置点名自己的助手时，分别沿用各自的审批与工作区权限。其他成员或助手的项目操作申请仍需逐次确认。</small>
 <label class="tick"><input type="checkbox" name="allMembers" ${everyone ? 'checked' : ''}>允许本群所有成员及其助手点名</label>
 <div id="grants">${[...members].map(([uid, name]) => `<label class="tick"><input type="checkbox" name="allowed" value="${h(uid)}" ${cfg?.people?.some((p) => p.uid === uid) || (!cfg && uid === group.uid) ? 'checked' : ''}>${h(name)}</label>`).join('')}</div>
 ${!status?.enabled ? `<label class="tick"><input type="checkbox" name="enabled" ${!cfg || cfg.legacy ? 'checked' : ''}>保存后立即启用</label>` : ''}
 <p id="bind-good" role="status"></p><p id="bind-error" role="alert"></p>
 <div id="disable-confirmation" hidden></div>
 <div class="buttons">
 ${cfg && status?.enabled ? button('disable', '停用', '', 'danger') : ''}
 ${cfg || status?.blocked ? button('delete', '删除', '', 'danger') : ''}
 <span class="spacer"></span>${button('probe', '测试连接', '', 'secondary')}
 <button class="primary" type="submit">${cfg ? '保存设置' : '创建助手'}</button>
 </div></form>`;
  if (!dialog.open) dialog.showModal();
  const form = dialog.querySelector('form'),
    el = form.elements,
    $ = (s) => form.querySelector(s);
  const ok = $('#bind-good'),
    problem = $('#bind-error'),
    cli = $('#cli-status');
  el.allMembers.onchange = () => {
    $('#grants').hidden = el.allMembers.checked;
  };
  el.allMembers.onchange();
  $('.config-options').onchange = (e) => {
    if (e.target.name !== 'model') return;
    const options = Object.fromEntries(new FormData(form));
    $('.config-options').innerHTML = selectors({ ...options, effort: '' }, models);
  };
  const picker = $('#source-list'),
    more = $('[data-do=moreThreads]');
  let inferred = '',
    cursor = '',
    generation = 0;
  function resetSources() {
    generation++;
    cursor = '';
    more.hidden = true;
    picker.options.length = 1;
    picker.value = el.thread.value = '';
    const copying = el.sessionMode.value === 'copy';
    $('#copy-session').hidden = el.thread.disabled = !copying;
  }
  el.sessionMode.onchange = el.exe.oninput = resetSources;
  el.root.oninput = () => {
    inferred = '';
    if (canKeep) {
      const keep = el.sessionMode.options[0];
      keep.disabled = el.root.value.trim() !== cfg.root;
      if (keep.disabled && el.sessionMode.value === '') el.sessionMode.value = 'new';
    }
    resetSources();
  };
  function fillRoot(path) {
    if (!el.root.value.trim() || inferred) {
      el.root.value = inferred = path || '';
      if (canKeep) el.sessionMode.options[0].disabled = el.root.value !== cfg.root;
    }
  }
  picker.onchange = () => {
    fillRoot(picker.selectedOptions[0]?.dataset.cwd);
    el.thread.value = picker.value;
    generation++;
  };
  el.thread.oninput = async () => {
    picker.value = '';
    generation++;
    fillRoot('');
    const values = data();
    if (values.root.trim() || !/^[\da-f-]{36}$/i.test(values.thread)) return;
    const revision = generation;
    try {
      const page = await call('threads', {
        sessionMode: 'copy',
        thread: values.thread,
        adapter: values.adapter,
        exe: values.exe,
        root: '',
      });
      if (live() && generation === revision) fillRoot(page.data[0]?.cwd);
    } catch (e) {
      if (live() && generation === revision) problem.textContent = e.message;
    }
  };

  const data = () => ({
    ...Object.fromEntries(new FormData(form)),
    ...(el.sessionMode.value === 'copy' && !el.sessionMode.disabled
      ? { thread: el.thread.value.trim().replace(/^codex:\/\/threads\//i, '') }
      : {}),
    enabled: !!el.enabled?.checked,
    reviewedLegacy: !!el.reviewedLegacy?.checked,
    allowed: [...form.querySelectorAll('[name=allowed]:checked')].map((x) => x.value),
    allMembers: el.allMembers.checked,
    disabled: el.enabled ? !el.enabled.checked : false,
  });
  const live = () => form.isConnected && dialog.open;
  async function detect() {
    cli.dataset.state = 'checking';
    try {
      const info = await call('check', {
        adapter: el.adapter.value.trim(),
        exe: el.exe.value.trim(),
        root: el.root.value.trim(),
      });
      if (!live()) return;
      cli.dataset.state = 'ready';
      cli.textContent = [info.version, info.source, info.path].filter(Boolean).join(' · ');
    } catch (e) {
      cli.dataset.state = 'error';
      cli.textContent = e.message;
      $('#cli-config').open = true;
    }
  }
  void detect();
  async function action(op) {
    if (!live() || form.dataset.busy) return;
    const values = data();
    form.dataset.busy = 'true';
    for (const b of form.querySelectorAll('button')) b.disabled = true;
    ok.textContent = problem.textContent = '';
    try {
      if (op === 'check') return await detect();
      if (op === 'threads' || op === 'moreThreads') {
        const revision = generation;
        const page = await call('threads', {
          root: inferred ? '' : values.root,
          adapter: values.adapter,
          exe: values.exe,
          cursor: op === 'threads' ? '' : cursor,
        });
        if (!live() || generation !== revision) return;
        if (op === 'threads') resetSources();
        for (const { name, id, cwd } of page.data) {
          const option = new Option((name || '未命名会话') + ' · ' + id, id);
          option.dataset.cwd = cwd || '';
          picker.add(option);
        }
        cursor = page.nextCursor;
        more.hidden = !cursor;
        if (picker.options.length === 1) ok.textContent = '本页没有匹配的会话，可直接粘贴会话 ID。';
        return;
      }

      if (op === 'probe') {
        ok.textContent = await call('testSession', values);
        return;
      }
      const box = $('#disable-confirmation');
      if (op === 'disable' || op === 'delete') {
        const remove = op === 'delete';
        box.hidden = false;
        box.innerHTML = `<p>${remove ? '将删除本机绑定，不删除 Codex 会话。' : '设置和独立会话会保留。'}停止可控制的当前任务，清空未投递项，已提交到外部的任务无法撤回。已完成的文件修改会保留。</p>${button('cancelDisable', '取消')}${button(remove ? 'confirmDelete' : 'confirmDisable', remove ? '确认删除' : '确认停用', '', 'danger solid')}`;
        return;
      }
      if (op === 'cancelDisable') {
        box.hidden = true;
        return;
      }
      if (op === 'confirmDisable' || op === 'confirmDelete') {
        await call(op === 'confirmDelete' ? 'delete' : 'disable');
        dialog.close();
        return onSave(op === 'confirmDelete');
      }
      if (op === 'save') {
        if (!values.allMembers && !values.allowed.length) throw Error('请至少选择一位可以点名的成员。');
        const result = await call(cfg ? 'enable' : 'create', values);
        dialog.close();
        await onSave(false, result?.copiedTurns);
      }
    } catch (e) {
      problem.textContent = e.message;
      problem.scrollIntoView({ block: 'nearest' });
    } finally {
      delete form.dataset.busy;
      for (const b of form.querySelectorAll('button')) b.disabled = false;
    }
  }
  form.onclick = (e) => {
    const b = e.target.closest('[data-do]');
    if (b) {
      e.stopPropagation();
      void action(b.dataset.do);
    }
  };
  form.onsubmit = (e) => {
    e.preventDefault();
    void action('save');
  };
}
