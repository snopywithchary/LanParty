// Use the same isolated Go test binary as go-desktop-summary.browser.mjs.
// Separate module instances keep profiles, process handles and CDP sessions independent.
import assert from 'node:assert/strict';
import { readdir } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import * as a from './fixtures/desktop.mjs?transfer=a';
import * as b from './fixtures/desktop.mjs?transfer=b';
import { pinMock, question, status, summaryUI } from './fixtures/summary.mjs';

const first = summaryUI(a);
const second = summaryUI(b);
const output = resolve('out/summary-transfer');

async function joinSecond(address, id) {
  await b.launch({ requireFocus: false });
  await b.click('silent');
  await b.click('join');
  await b.page.fill('#connect [name=address]', address);
  await b.page.fill('#connect [name=name]', '测试桌面乙');
  await b.page.fill('#connect [name=roomId]', id);
  await b.page.click('#connect .go');
  await b.open(id);
}

async function identities(client) {
  const { members } = await client.call('poll', { since: '0' });
  const users = Object.fromEntries(members.map(({ name, uid }) => [name, uid]));
  assert.equal(members.length, 3);
  assert.ok(users['测试桌面'] && users['测试桌面乙'] && users['测试同事']);
  assert.equal(new Set(Object.values(users)).size, 3);
  return users;
}

const worker = (d, text) => d.page.locator('#worker-state').filter({ hasText: text }).waitFor();

async function transfer(left, right) {
  assert.notEqual(left.root, right.root);
  // Only B's simulated CLI can produce an answer. A waits 30s and would fail.
  await pinMock(left, { hold: true });
  await pinMock(right);
  // Register the same loopback origin in both WebView transport guards.
  await a.start();
  await a.stopServer();
  const { address } = await b.start(new URL(a.origin).port);
  assert.equal(a.origin, b.origin);
  await a.launch({ requireFocus: false });
  await a.click('silent');
  const id = await a.submit(address, '摘要改派联调');
  await joinSecond(address, id);
  assert.notEqual(a.app.pid, b.app.pid);

  const { client } = await a.joinPeer(id);
  const members = await identities(client);
  const source = await a.post(client, question + '桌面退出后继续整理');
  const group = { id, client, source };
  await a.expectRows([source.id]);
  await b.expectRows([source.id]);
  await first.request(group);
  await first.settings(group, false);
  await first.changeConsent(true);
  await first.until(group, 'A did not claim the batch', (s) => s.job?.state === '整理中');
  const claimed = performance.now();
  await worker(a, '正在整理群资料');
  await second.settings(group, false);
  await second.changeConsent(true);
  await worker(b, '后台摘要可用');
  await a.screenshot('01-running');
  await b.screenshot('02-ready');
  const before = await status(group);
  assert.equal(before.job.state, '整理中');
  assert.equal(before.job.failures, 0);
  assert.equal(before.version, 0);
  const tmp = join(left.env.TONGPIN_HOME, 'summary-tmp');
  assert.ok((await readdir(tmp)).some((name) => name.startsWith('batch-')));
  console.log('PASS A holds the only active batch while B is ready');

  await first.close();
  const previous = a.app;
  const start = performance.now();
  await a.quit();
  assert.equal(previous.exitCode, 0);
  assert.deepEqual(await readdir(tmp), []);
  const done = await second.until(group, 'B did not take over', (s) => s.version === 1, 15000);
  const elapsed = Math.round(performance.now() - start);
  assert.ok(elapsed < 15000, 'expected completion within three worker polls');
  assert.ok(performance.now() - claimed < 30000, 'transfer waited for the previous worker timeout');
  assert.equal(done.job, null);
  assert.equal(done.pending, 0);
  await second.close();
  await second.summaryView(group, '03-finished');
  console.log('PASS B completed once after A quit (' + elapsed + ' ms)');

  await a.launch({ requireFocus: false });
  await a.open(id);
  await first.settings(group, true);
  await worker(a, '后台摘要可用');
  await first.close();
  // Observe at least one more worker poll and pass A's original simulated timeout.
  await delay(Math.max(5600, claimed + 31000 - performance.now()));
  assert.deepEqual(await identities(client), members);
  assert.equal((await status(group)).job, null);
  await first.summaryView(group, '04-restored');
  await a.expectRows([source.id]);
  await b.expectRows([source.id]);
  await a.quit();
  await b.quit();
  console.log('PASS restarting A preserved the sole revision and the original human message');
}

await a.desktopTest(join(output, 'desktop-a'), (left) =>
  b.desktopTest(join(output, 'desktop-b'), (right) => transfer(left, right)),
);
