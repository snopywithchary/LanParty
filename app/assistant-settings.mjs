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
  const sessionTip = cfg?.groupTools
    ? '此助手已启用群历史查询和附件工具。更换项目目录会新建独立会话。'
    : '同频会在项目目录新建独立会话，启用群历史查询和附件工具。原会话不会被修改，也不会带入原对话。';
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
 <small id="source-tip">${locked ? '有未完成的任务，暂时不能更换项目目录。' : sessionTip} 同一目录中运行多个助手时，可能同时修改相同文件。</small>
 <div id="cli-status" role="status" data-state="checking">正在检测本机 Codex CLI…</div>
 <details id="cli-config"><summary>指定 Codex CLI</summary><div class="inline"><input name="exe" aria-label="CLI 路径" placeholder="留空自动查找" value="${h(cfg?.exe)}">${button('check', '重新检测', '', 'secondary')}</div></details>
 </div>
 <div class="config-options">${selectors(cfg || {}, models)}</div>
 <small>审批与工作区权限独立设置。模型和权限变更从下一轮生效。</small>
 <small>本人单独点名时沿用以上审批与工作区权限。其他成员申请项目操作时，在群聊或项目助手中逐次确认。</small>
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
  const data = () => ({
    ...Object.fromEntries(new FormData(form)),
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
      const info = await call('check', { exe: el.exe.value.trim(), root: el.root.value.trim() });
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
        await call(cfg ? 'enable' : 'create', values);
        dialog.close();
        await onSave(false);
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
