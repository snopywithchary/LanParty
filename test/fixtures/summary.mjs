import assert from 'node:assert/strict';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
export const question = '同频摘要测试 ';
const answer = '测试摘要已完成';
const consent = '#resources [data-action=consent]';

export async function pinMock({ root, env }, { hold = false } = {}) {
  const desktop = resolve(process.env.TONGPIN_GO_DESKTOP || 'out/tp-go/tongpin-smoke.exe');
  const app = await readFile(desktop);
  assert.ok(
    app.includes('TONGPIN_TEST_CLI') && app.includes('--remote-debugging-port=0'),
    'expected desktop_smoke build',
  );
  assert.ok(process.env.TONGPIN_SUMMARY_FIXTURE, 'set TONGPIN_SUMMARY_FIXTURE to the Go summary test binary');
  const mock = await readFile(process.env.TONGPIN_SUMMARY_FIXTURE);
  for (const marker of [
    'internal/desktop/summary.simulate',
    '同频摘要测试',
    answer,
    'wait-test',
    'hold-summary',
    'slow-summary-probe',
    'hold-summary-login',
  ]) {
    assert.ok(mock.includes(marker), 'expected the local summary fixture');
  }
  env.CODEX_HOME = join(root, '临时 Codex');
  await mkdir(env.CODEX_HOME);
  env.TONGPIN_TEST_CLI = join(root, 'codex.exe');
  await writeFile(env.TONGPIN_TEST_CLI, mock, { flag: 'wx' });
  if (hold) await writeFile(join(root, 'hold-summary'), '', { flag: 'wx' });
  env.TONGPIN_PRIVATE_FIXTURE = 'synthetic-private-value';
  delete env.OPENAI_API_KEY;
  delete env.CODEX_API_KEY;
}

export const status = (g) => g.client.call('summary.get');

export function summaryUI(d) {
  async function show(group, tab) {
    await d.open(group.id);
    await d.click('resources');
    await d.page.click('.resource-tabs [data-id="' + tab + '"]');
    await d.page.locator(tab === 'settings' ? consent : '#resources [data-action=request]').waitFor();
  }

  async function close() {
    await d.click('close');
    await d.page.locator('#resources').waitFor({ state: 'hidden' });
  }

  // The worker checks the CLI for up to 60 s before accepting a batch.
  // If that probe times out, the worker backs off for 30 s and retries on
  // its next poll. Never treat an isolation or login failure as readiness.
  async function ready() {
    const status = d.page.locator('#worker-state');
    const usable = /后台摘要可用|正在整理群资料/;
    await status.filter({ hasText: /后台摘要可用|正在整理群资料|未接单/ }).waitFor({ timeout: 65000 });
    const detail = await status.innerText();
    if (detail.includes('检测超时')) {
      console.log('Waiting for the worker to retry its timed-out capability check');
      await status.filter({ hasText: usable }).waitFor({ timeout: 100000 });
    } else {
      assert.match(detail, usable);
    }
  }

  async function settings(group, enabled) {
    await show(group, 'settings');
    const content = await d.page.locator('#resources').innerText();
    assert.ok(content.includes('群号 ' + group.id), 'settings must belong to the selected group');
    assert.match(content, /群资料.*外部模型.*额度/);
    assert.equal(await d.page.locator(consent).innerText(), enabled ? '暂停接单' : '我同意并启用后台摘要');
    if (enabled) await ready();
  }

  async function changeConsent(enabled) {
    await d.page.click(consent);
    await d.page
      .locator(consent)
      .filter({ hasText: enabled ? '暂停接单' : '我同意并启用后台摘要' })
      .waitFor();
    if (enabled) await ready();
  }

  async function until(group, label, accept, wait = 45000) {
    const end = Date.now() + wait;
    let state;
    do {
      state = await status(group);
      if (accept(state)) return state;
      if (state.job?.failures) break;
      await delay(250);
    } while (Date.now() < end);
    const detail = await d.page
      .locator('#worker-state')
      .textContent({ timeout: 500 })
      .catch(() => '');
    assert.fail(
      label +
        ' ' +
        JSON.stringify({ version: state.version, job: state.job, devices: state.devices, detail }),
    );
  }

  async function request(group) {
    await show(group, 'summary');
    await d.page.click('#resources [data-action=request]');
    await until(group, 'summary request not queued', (s) => s.job !== null);
    await close();
  }

  async function verifyOriginal(group) {
    const state = await status(group);
    assert.equal(state.version, 1);
    assert.equal(state.through, 1);
    assert.equal(state.revisions.length, 1);
    for (const list of [state.current.currentSummary.progress, state.revisions[0].batchNotes]) {
      assert.equal(list.length, 1);
      assert.equal(list[0].text, answer);
      assert.deepEqual(list[0].sourceIds, [group.source.id]);
    }
    const { messages } = await group.client.call('poll', { since: '0' });
    assert.deepEqual(
      messages.map((m) => m.id),
      [group.source.id, ...(group.second ? [group.second.id] : [])],
    );
    assert.ok(messages.every((m) => m.role === 'human' && !m.text.includes(answer)));
  }

  async function summaryView(group, name) {
    await verifyOriginal(group);
    await show(group, 'summary');
    await d.page.locator('#resources .resource-row:visible').filter({ hasText: answer }).first().waitFor();
    await d.page.locator('#resources details summary').click();
    assert.equal(
      await d.page.locator('#resources .resource-row:visible').filter({ hasText: answer }).count(),
      2,
    );
    assert.equal(
      await d.page.locator('#resources [data-action=locate][data-id="' + group.source.id + '"]').count(),
      2,
    );
    await d.screenshot(name);
    await close();
  }

  return { close, settings, changeConsent, until, request, verifyOriginal, summaryView };
}
