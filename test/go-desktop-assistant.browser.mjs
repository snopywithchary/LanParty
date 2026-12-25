// Wails and the group server are real. Only the isolated App Server executable is simulated.
import assert from 'node:assert/strict';
import { rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { connect } from '../app/go-wire.mjs';
import {
  desktopTest,
  assistantWindow,
  start,
  stopServer,
  launch,
  quit,
  open,
  submit,
  click,
  joinPeer,
  net,
  send,
  post,
  page,
  origin,
  screenshot,
} from './fixtures/desktop.mjs';

import {
  mock,
  waitFor,
  history,
  turns,
  bot,
  bind,
  rename,
  question,
  holdQuestion,
} from './fixtures/assistant.mjs';

async function ask(s, n, method) {
  await expectAnswer(s, n, await question(s, n), method);
}

async function expectPost(s, sent, text) {
  const answer = await waitFor(s.bot + ' reply ' + sent.id, async () =>
    (await history(s.client)).find((m) => m.role === 'bot' && m.replyTo === sent.id),
  );
  assert.equal(answer.from, s.bot);
  assert.equal(answer.by, '测试桌面');
  assert.match(answer.uid, /-bot-[a-z2-7]{26}$/);
  assert.equal(answer.requestId, 'wake-' + answer.uid.split('-bot-').at(-1) + '-' + sent.id);
  assert.equal(answer.text, text);
  s.answers.push(answer.id);
}

async function expectAnswer(s, n, sent, method = 'turn/start') {
  await expectPost(s, sent, s.reply + ' #' + n);
  const records = await turns(s);
  assert.equal(records.length, n);
  assert.equal(records[n - 1].method, method);
  assert.ok(JSON.stringify(records[n - 1].items[0].content).includes('核对本次联调 ' + n));
}

async function check(s, n) {
  const publicPosts = (await history(s.client)).filter((m) => m.role === 'bot');
  assert.deepEqual(
    publicPosts.map((m) => m.id),
    s.answers,
    'duplicate or unexpected post in ' + s.bot,
  );
  const records = await turns(s);
  assert.equal(records.length, n);
  assert.equal(new Set(records.map((t) => t.items[0].clientId)).size, n);
}

async function backlog(s) {
  await delay(220);
  const initial = await holdQuestion(s, 5);
  await delay(220);
  const first = await post(s.client, '@' + s.bot + ' 采样时钟的频率是多少？');
  await delay(220);
  const second = await post(s.client, '@' + s.bot + ' 这个采样时钟的周期是多少？');
  await page.locator('#log article[data-key="' + second.id + '"]').waitFor();
  await check(s, 5);
  await writeFile(join(s.dir, 'hold-group'), '');
  await rm(join(s.dir, 'hold'));
  await expectPost(s, initial, s.reply + ' #5');
  await waitFor('classification checkpoint', async () => (await turns(s)).length === 6);
  await quit();
  await bot(s, false);
  await rm(join(s.dir, 'hold-group'));
  await launch({ requireFocus: false });
  await open(s.id);
  await bot(s, true);
  const combined = '合并答复：采样率为 100 MHz，周期为 10 ns。';
  await expectPost(s, first, combined);
  await page.locator('#wake[data-state=idle][data-pending="0"]').waitFor();
  const row = page.locator('#log .msg.assistant').filter({ hasText: combined });
  await row.locator('.quoted').filter({ hasText: '采样时钟的频率' }).waitFor();
  await check(s, 7);
  const records = await turns(s);
  const plans = records.filter((t) => t.items[0].content[0].text.startsWith('【同频分组】'));
  assert.equal(plans.length, 1);
  const input = JSON.parse(plans[0].items[0].content[0].text.split('\n').at(-1));
  assert.deepEqual(
    input.map((q) => q.question),
    [first.text, second.text],
  );
  assert.equal(plans[0].items.at(-1).text, '[[1,2]]');
  const prompt = records.at(-1).items[0].content[0].text;
  assert.match(prompt, /\[问题1 source=\d+\]\n采样时钟的频率是多少？/);
  assert.match(prompt, /\[问题2 source=\d+\]\n这个采样时钟的周期是多少？/);
  assert.equal(records.at(-1).items.at(-1).text, combined);
  if (await page.locator('#newMessages').isVisible()) await click('bottom');
  await row.scrollIntoViewIfNeeded();
  await screenshot('backlog');
  console.log(
    'PASS held first turn, restart during grouping, one grouping decision, one merged reply quoting the first queued question',
  );
}

async function archiveRecovery(s) {
  const flag = join(s.dir, 'archived');
  await writeFile(flag, '');
  const sent = await question(s, 8);
  await page.locator('#wake[data-state=error]').waitFor();
  const { studio, key } = await assistantWindow();
  await studio.locator('[data-group="' + key + '"] .studio-choice').filter({ hasText: s.bot }).click();
  const feed = studio.locator('.turn-feed');
  const retry = feed.locator('[data-do=retry]');
  await retry.waitFor();
  const detail = await feed.innerText();
  assert.equal(detail.split('助手绑定的会话已归档').length, 2);
  assert.match(detail, /取消归档.*恢复队列.*无需重发/);
  assert.doesNotMatch(detail, /检查会话与登录|等待重新投递/);
  await check(s, 7);
  await rm(flag);
  await retry.click();
  await expectAnswer(s, 8, sent);
  await retry.waitFor({ state: 'hidden' });
  await check(s, 8);
  assert.doesNotMatch(JSON.stringify(await history(s.client)), /取消归档|恢复队列/);
  console.log('PASS archived thread paused before submission and resumed once without a public error');
}

await desktopTest('desktop-assistant', async (fixture) => {
  const [a, b] = await mock(fixture);
  const first = await start();
  await launch({ requireFocus: false });
  await click('silent');
  await page.locator('[data-do=silent][aria-pressed=true]').waitFor();

  a.id = await submit(first.address, '接口项目');
  const peer = await joinPeer(a.id);
  a.client = peer.client;
  a.answers = [];
  const ordinary = await send('尚未设置助手也可以聊天', a.client);
  assert.equal((await history(a.client))[0].id, ordinary);
  const visitor = await connect(a.id, undefined, origin);
  await visitor.call('join', { name: '旁听者' });
  a.copy = true;
  await bind(a, peer.state.uid);
  await post(visitor, '@' + a.bot + ' 未获授权的点名');
  await post(a.client, '无点名消息');
  await delay(220);
  await ask(a, 1);
  assert.doesNotMatch(JSON.stringify(await turns(a)), /无点名消息|未获授权的点名|尚未设置助手也可以聊天/);
  assert.doesNotMatch(JSON.stringify(await history(a.client)), /复制 <示例>|第一条答复|第二个问题|第二条答复/);
  await page
    .locator('#log .msg.assistant')
    .filter({ hasText: a.reply + ' #1' })
    .waitFor();
  await screenshot('reply');
  console.log('PASS ordinary chat, new tool session, authorization and request replay');

  await click('addRoom');
  b.id = await submit(first.address, '验收项目');
  b.client = (await joinPeer(b.id)).client;
  b.answers = [];
  await bind(b);
  await writeFile(join(a.dir, 'external'), '');
  await Promise.all([ask(a, 2, 'thread/queue/add'), ask(b, 1)]);
  await rm(join(a.dir, 'external'));
  await check(a, 2);
  await check(b, 1);
  assert.ok(!JSON.stringify(await turns(a)).includes(b.reply));
  assert.ok(!JSON.stringify(await turns(b)).includes(a.reply));
  console.log('PASS isolated sessions, concurrent background delivery and external-writer queue');

  await rename(a, '联调助手');
  await check(a, 2);
  await stopServer();
  await net(false);
  const again = await start(new URL(origin).port);
  assert.deepEqual(again, first);
  for (const s of [a, b]) {
    s.client = (await joinPeer(s.id, s.client.secret)).client;
    await bot(s, true);
  }
  await net(true);
  const waiting = await holdQuestion(a, 3);
  await check(a, 3);
  await quit();
  await bot(a, false);
  await bot(b, false);
  await check(a, 3);
  await rm(join(a.dir, 'hold'));
  await post(b.client, '@' + b.bot + ' 离线时的历史消息');
  await launch({ requireFocus: false });
  await open(b.id);
  await bot(a, true);
  await bot(b, true);
  await expectAnswer(a, 3, waiting);
  await ask(b, 2);
  await check(a, 3);
  await check(b, 2);
  console.log(
    'PASS rename kept the session, server reconnect, desktop recovered a held answer once and skipped historical mentions',
  );

  await writeFile(join(b.dir, 'interject'), '');
  await delay(220);
  await post(b.client, '@' + b.bot + ' 模拟私人插话');
  await page.locator('#wake[data-state=error]').waitFor({ timeout: 35000 });
  await check(b, 3);
  const { studio, key } = await assistantWindow();
  await studio
    .locator('[data-group="' + key + '"] .studio-choice')
    .filter({ hasText: b.bot })
    .click();
  await studio.locator('.studio-head').filter({ hasText: b.bot }).locator('[data-do=settings]').click();
  await studio.locator('#binding [data-do=disable]').click();
  await studio.locator('#binding [data-do=confirmDisable]').click();
  await bot(b, false);
  await studio.locator('#binding').waitFor({ state: 'hidden' });
  await post(b.client, '@' + b.bot + ' 停用后不得触发');
  await ask(a, 4);
  await open(a.id);
  await page
    .locator('#log .msg.assistant')
    .filter({ hasText: a.reply + ' #4' })
    .waitFor();
  await check(b, 3);
  await check(a, 4);
  await screenshot('restored');
  await backlog(a);
  await archiveRecovery(a);
  await check(b, 3);
  await quit();
  console.log('PASS interjection blocked, disable removes registration, other room still answers');
});
