// Build the isolated fixture with go test -p 1 -c -o <temp>/codex.exe
// ./internal/desktop/summary, then set TONGPIN_SUMMARY_FIXTURE to that file.
import assert from 'node:assert/strict';
import { unlink, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import * as d from './fixtures/desktop.mjs';
import { pinMock, question, status, summaryUI } from './fixtures/summary.mjs';

const { close, settings, changeConsent, until, request, verifyOriginal, summaryView } = summaryUI(d);

async function room(address, title) {
  const id = await d.submit(address, title);
  await d.open(id);
  const { client } = await d.joinPeer(id);
  const source = await d.post(client, question + title);
  await d.expectRows([source.id]);
  return { id, client, source };
}

async function enable(fixture, groups) {
  const retry = process.argv.includes('--probe-timeout');
  const slow = process.argv.includes('--slow-probe');
  if (!retry && !slow) return changeConsent(true);
  const marker = join(fixture.root, retry ? 'hold-summary-login' : 'slow-summary-probe');
  await writeFile(marker, '', { flag: 'wx' });
  if (retry) {
    const release = async () => {
      await d.page.locator('#worker-state').filter({ hasText: '检测超时' }).waitFor({ timeout: 65000 });
      for (const g of groups) {
        const state = await status(g);
        assert.equal(state.devices, 0);
        assert.equal(state.job.state, '排队中');
        assert.equal(state.job.failures, 0);
        assert.equal(state.version, 0);
      }
      await unlink(marker);
    };
    await Promise.all([changeConsent(true), release()]);
    console.log('PASS timed-out capability check advertises no slot, then retries without a failed batch');
  } else {
    const start = performance.now();
    await changeConsent(true);
    await unlink(marker);
    assert.ok(performance.now() - start > 45000, 'the simulated cold probe must outlast the job check');
    console.log('PASS cold CLI detection uses its own deadline');
  }
}

async function restart(groups) {
  await d.quit();
  await d.launch({ requireFocus: false });
  for (const g of groups) {
    await d.open(g.id);
    await g.client.call('join', { name: '测试同事' });
  }
}

await d.desktopTest('desktop-summary', async (fixture) => {
  await pinMock(fixture);
  const { address } = await d.start();
  await d.launch({ requireFocus: false });
  await d.click('silent');
  await d.page.locator('[data-do=silent][aria-pressed=true]').waitFor();
  const a = await room(address, '采集进展');
  await d.click('addRoom');
  const b = await room(address, '联调计划');
  assert.notEqual(a.id, b.id);
  const groups = [a, b];
  for (const g of groups) await request(g);
  // A room activation closes its predecessor's dialog. Observe the worker
  // outside the dialog, then open and verify the target group before acting.
  await d.open(b.id);
  await delay(5600);
  for (const g of groups) {
    const state = await status(g);
    assert.equal(state.devices, 0);
    assert.equal(state.version, 0);
    assert.equal(state.job.state, '排队中');
  }
  console.log('PASS no desktop worker before explicit consent');

  await settings(a, false);
  await d.screenshot('01-consent');
  await enable(fixture, groups);
  await Promise.all(groups.map((g) => until(g, 'summary not published', (s) => s.version === 1)));
  await close();
  await summaryView(a, '02-first');
  await summaryView(b, '03-second');
  console.log('PASS two groups each have one revision, original references and no chat reply');

  await restart(groups);
  await settings(a, true);
  await close();
  // The simulated executable deliberately holds this second batch for 30s.
  // Pause it before its timeout while the other group waits for the device.
  a.second = await d.post(a.client, question + 'wait-test 停用检查');
  await request(a);
  await until(a, 'worker did not resume after restart', (s) => s.job?.state === '整理中');
  b.second = await d.post(b.client, question + '排队检查');
  await request(b);
  await d.open(a.id);
  await delay(5600);
  assert.equal((await status(a)).job.state, '整理中');
  assert.equal((await status(b)).job.state, '排队中');
  await settings(b, true);
  await d.page.locator('#worker-state').filter({ hasText: '正在整理群资料' }).waitFor();
  await d.screenshot('04-running');
  await changeConsent(false);
  await Promise.all(
    groups.map((g) =>
      until(
        g,
        'pause did not release reservation',
        (s) => s.job?.state === '排队中' && s.devices === 0 && s.job.failures === 0,
      ),
    ),
  );
  await d.screenshot('05-paused');
  await close();
  console.log('PASS enabled status restored, one slot, pause released lease without a failure');

  await restart(groups);
  await settings(b, false);
  await delay(5600);
  for (const g of groups) {
    await verifyOriginal(g);
    const state = await status(g);
    assert.equal(state.job.state, '排队中');
    assert.equal(state.job.failures, 0);
    assert.equal(state.devices, 0);
  }
  await d.screenshot('06-restored');
  await close();
  await d.quit();
  console.log('PASS paused state restored without another revision or any chat post');
});
