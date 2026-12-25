// End-to-end search in an isolated Wails profile and a narrow Edge guest window.
import assert from 'node:assert/strict';
import { readFile, rm } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { createRequire } from 'node:module';
import { resolve, join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { connect } from '../app/go-wire.mjs';

const d = await import('./fixtures/desktop.mjs');
const shots = resolve('out/history-check/screenshots');
const draftA = '本群草稿：待补充采样细节';
const draftB = '发版群草稿：请确认时间';
const sourceText = '# 测试说明\n\n触发电平设为 1 V。';
const query = '#history-query';
const results = '#history-results .history-hit[data-key]';
const action = (name) => '#chat-history [data-history="' + name + '"]';

async function makeRoom(title) {
  const name = '林悦';
  const creator = await connect('', undefined, d.origin);
  const { roomId } = await creator.call('create', { name, title });
  const owner = await connect(roomId, creator.secret, d.origin);
  await owner.call('join', { name });
  return { owner, roomId, name };
}

async function upload(client, name, data) {
  const file = await client.call('fileStart', { name, size: data.length });
  await client.call('filePut', { id: file.id, index: 0, data: data.toString('base64url') });
  return file.id;
}

async function seed(room) {
  const { owner } = room;
  const peer = await connect(room.roomId, undefined, d.origin);
  await peer.call('join', { name: '周明' });
  const key = randomUUID();
  await owner.call('bot', { name: '联调助手', version: key, allMembers: true });
  const log = [];
  async function append(client, text, params = {}) {
    // Use the public send route, including the normal sender cooldown.
    await delay(108);
    const row = await client.call('send', { text, requestId: randomUUID(), ...params });
    log.push(row);
    return row;
  }
  await append(owner, '开始检查采集链路');
  const prior = await append(peer, '设备已连接，请核对基准值。');
  const anchor = await append(owner, '基准配置：外部时钟锁定后再开始采样。');
  const next = await append(peer, '收到，已按上述要求完成配置。', { replyTo: anchor.id });
  const batches = [];
  for (let i = 1; i <= 105; i++) {
    batches.push(
      await append(
        i % 2 ? owner : peer,
        '采集回归 ' + String(i).padStart(3, '0') + ' · 已核对 ' + (i % 2 ? '输入波形' : '采样时钟'),
      ),
    );
  }
  const fileId = await upload(peer, '接口规范.md', Buffer.from(sourceText));
  const file = await append(peer, '请查看最新版接口说明', { files: [fileId] });
  const bytes = Buffer.from(
    'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/aTIAAAAASUVORK5CYII=',
    'base64',
  );
  const imageId = await upload(owner, '标定点.png', bytes);
  const image = await append(owner, '标定颜色样本', { files: [imageId] });
  const link = await append(peer, '测试入口 ' + d.origin + '/#room=' + room.roomId);
  const question = await append(owner, '@联调助手 复核接口的时钟选项');
  const bot = await append(owner, '接口复核完成，外部时钟已锁定。', {
    asBot: true,
    version: key,
    replyTo: question.id,
    requestId: 'wake-' + question.id,
  });
  const review = await append(peer, '基准配置已复核，记录保存在联调文档。');
  const final = await append(owner, '本轮基准配置维持不变。');
  return { log, prior, anchor, next, batches: batches.reverse(), file, image, link, bot, review, final };
}

const hit = (page, row) => page.locator(results + '[data-key="' + row.id + '"]');
const ids = (rows) => rows.map((m) => m.id);

async function expectHits(page, rows) {
  const expected = ids(rows);
  await page.waitForFunction(
    ({ selector, expected }) => {
      const nodes = document.querySelectorAll(selector);
      return (
        nodes.length === expected.length && Array.from(nodes).every((n, i) => n.dataset.key === expected[i])
      );
    },
    { selector: results, expected },
  );
  assert.deepEqual(
    await page.locator(results).evaluateAll((nodes) => nodes.map((n) => n.dataset.key)),
    expected,
  );
}

async function search(page, value, rows) {
  await page.fill(query, value);
  await page.press(query, 'Enter');
  if (rows) await expectHits(page, rows);
}

async function show(page, shortcut = false) {
  if (shortcut) await page.keyboard.press('Control+f');
  else await page.click('.chathead [data-do=history]');
  await page.locator(query).waitFor();
}

async function category(page, type, rows) {
  const button = page.locator('#chat-history [data-kind="' + type + '"]');
  await button.click();
  await expectHits(page, rows);
  assert.equal(await button.getAttribute('aria-pressed'), 'true');
}

async function filterByMemberAndDate(page, data) {
  const { final, review, anchor } = data;
  await search(page, '基准配置', [final, review, anchor]);
  assert.equal(await hit(page, review).locator('mark').first().innerText(), '基准配置');
  await d.screenshot('results');
  await page.click(action('sender'));
  await page.fill('#history-person', review.from);
  await page.click('#chat-history [data-sender="' + review.uid + '"]');
  await expectHits(page, [review]);
  const time = new Date(review.ts);
  const date = [
    time.getFullYear(),
    String(time.getMonth() + 1).padStart(2, '0'),
    String(time.getDate()).padStart(2, '0'),
  ].join('-');
  await page.click(action('date'));
  const marked = '#chat-history [data-day="' + date + '"].has-records';
  await page.locator(marked).waitFor();
  await d.screenshot('calendar');
  await page.fill('#history-range [name=start]', '2024-02-02');
  await page.fill('#history-range [name=end]', '2024-01-31');
  await page.click('#history-range .primary');
  await page.locator('#history-range .history-validation').filter({ hasText: '起始日期' }).waitFor();
  const absent = date.slice(0, 8) + (time.getDate() === 1 ? '02' : '01');
  await page.click('#chat-history [data-day="' + absent + '"]:not(.has-records)');
  await page.locator('#history-empty').waitFor();
  await page.click(action('date'));
  await page.click(marked);
  await page.locator('#history-filters [data-remove=sender]').waitFor();
  await page.locator('#history-filters [data-remove=date]').waitFor();
  await expectHits(page, [review]);
  await d.screenshot('filters');
  await page.click('#history-filters [data-remove=date]');
  await expectHits(page, [review]);
  await page.click('#history-filters [data-remove=sender]');
  await expectHits(page, [final, review, anchor]);
  await page.click(action('clear'));
  await expectHits(page, data.log.slice(-50).reverse());
  assert.equal(await page.inputValue(query), '');
}

async function contextAndLocate(page, { anchor, prior, next, review, final, log }) {
  await search(page, '基准配置', [final, review, anchor]);
  const control = (op) => hit(page, anchor).locator('[data-history="' + op + '"]');
  await hit(page, anchor).hover();
  await control('context').click();
  const context = page.locator('#history-context');
  for (const row of [prior, anchor, next]) {
    await context.locator('.history-hit[data-key="' + row.id + '"]').waitFor();
  }
  assert.equal(await context.locator('.history-hit.target').getAttribute('data-key'), anchor.id);
  await d.screenshot('context');
  await page.click(action('back'));
  await expectHits(page, [final, review, anchor]);
  await hit(page, anchor).hover();
  await control('locate').click();
  await page.locator('#chat-history').waitFor({ state: 'hidden' });
  await page.waitForFunction((id) => {
    const node = document.querySelector('#log article[data-key="' + id + '"]');
    if (!node) return false;
    const rect = node.getBoundingClientRect(),
      bounds = document.querySelector('#log').getBoundingClientRect();
    return rect.bottom > bounds.top && rect.top < bounds.bottom;
  }, anchor.id);
  await page
    .locator('#log [data-key="' + next.id + '"] .quoted')
    .filter({ hasText: anchor.text })
    .waitFor();
  // Jumping to message 3 loads its ten successors. Message 14 is outside both that
  // window and the latest 100 rows, so it should arrive only after requesting the gap.
  const missing = page.locator('#log article[data-key="' + log[13].id + '"]');
  assert.equal(await missing.count(), 0);
  const between = page.locator('#log [data-do=between]');
  await between.waitFor();
  await d.screenshot('locate');
  await between.click();
  await missing.waitFor();
  await between.waitFor({ state: 'detached' });
  assert.deepEqual(
    await page
      .locator('#log article[data-key]')
      .evaluateAll((nodes) => nodes.map((node) => node.dataset.key)),
    ids(log),
  );
  assert.equal(await page.inputValue('#draft'), draftA);
}

async function desktopHistory(a, b, data, address) {
  // Selecting the room in the UI must clear its unread count even in a background WebView.
  await d.launch({ requireFocus: false });
  const { page } = d;
  await d.click('silent');
  await page.locator('[data-do=silent][aria-pressed=true]').waitFor();
  await d.submit(address, '', a.roomId);
  await page.fill('#draft', draftA);
  await d.click('addRoom');
  await d.submit(address, '', b.roomId);
  await page.fill('#draft', draftB);
  await d.open(a.roomId);
  await d.unread(b.roomId, 0);
  assert.equal(await page.locator('#log [data-key="' + data.anchor.id + '"]').count(), 0);
  await page.click('.chathead [aria-label="查找聊天记录 (Ctrl+F)"]');
  await search(page, '基准配置', [data.final, data.review, data.anchor]);
  await page.click(action('advanced'));
  await page.click(action('page'));
  assert.equal(await page.inputValue('#query'), '基准配置');
  await page.locator('#log [data-key="' + data.final.id + '"]').waitFor();
  assert.equal(await page.locator('#log [data-key="' + data.anchor.id + '"]').count(), 0);
  await page.click('#search [data-do=search]');
  await page.keyboard.press('Control+Shift+f');
  await page.locator('#query').waitFor();
  await page.click('#search [data-do=search]');
  const recent = data.log.slice(-50).reverse();
  await show(page, true);
  await expectHits(page, recent);
  await b.owner.call('join', { name: b.name });
  const other = await d.post(b.owner, '基准配置仅供发版群参考');
  await d.unread(b.roomId, 1);
  await category(page, 'image', [data.image]);
  const preview = hit(page, data.image).locator('[data-view] img');
  await preview.waitFor();
  await page.waitForFunction(
    () => document.querySelector('#history-results [data-view] img')?.naturalWidth > 0,
  );
  await preview.click();
  await page.locator('dialog[open] img.large-image[alt="标定点.png"]').waitFor();
  await page.locator('dialog[open] [data-do=close]').click();
  await expectHits(page, [data.image]);
  for (const type of ['link', 'bot', 'file']) await category(page, type, [data[type]]);
  await search(page, '触发电平', [data.file]);
  await hit(page, data.file).locator('mark').filter({ hasText: '触发电平' }).first().waitFor();
  await page.click(action('advanced'));
  await page.fill('#history-extra [name=filename]', '接口规范.md');
  await page.click('#history-extra .primary');
  await page.locator('#history-filters [data-remove=filename]').waitFor();
  await hit(page, data.file).locator('mark').filter({ hasText: '触发电平' }).first().waitFor();
  await d.screenshot('attachment');
  await page.click(action('reset'));
  await expectHits(page, recent);
  await filterByMemberAndDate(page, data);
  console.log('PASS desktop history categories, file contents, keywords, sender and local date');

  await search(page, '采集回归', data.batches.slice(0, 50));
  await page.click(action('more'));
  await expectHits(page, data.batches.slice(0, 100));
  await page.click(action('more'));
  await expectHits(page, data.batches);
  await page.locator(action('more')).waitFor({ state: 'hidden' });
  await search(page, '不存在的记录');
  await page.locator('#history-empty').waitFor();
  assert.equal(await page.locator(results).count(), 0);
  await contextAndLocate(page, data);
  await d.unread(b.roomId, 1);
  console.log(
    'PASS 105 matches across three pages, empty result, context, source jump and 116 rows in order',
  );

  await show(page);
  await search(page, '采集回归', data.batches.slice(0, 50));
  await d.open(b.roomId);
  await page.locator('#chat-history').waitFor({ state: 'hidden' });
  await d.unread(b.roomId, 0);
  assert.equal(await page.inputValue('#draft'), draftB);
  await show(page);
  assert.equal(await page.inputValue(query), '');
  await expectHits(page, [other]);
  await search(page, '基准配置', [other]);
  await a.owner.call('join', { name: a.name });
  await assert.rejects(a.owner.call('history.locate', { id: other.id }), { code: 'missing' });
  const fresh = await d.post(a.owner, '后台追加，等待用户阅读');
  await d.unread(a.roomId, 1);
  await expectHits(page, [other]);
  await d.open(a.roomId);
  await d.unread(a.roomId, 0);
  await page.locator('#log [data-key="' + fresh.id + '"]').waitFor();
  assert.equal(await page.inputValue('#draft'), draftA);
  await d.quit();
  console.log('PASS room switch with history open, independent drafts and unread counts');
}

async function narrowHistory(room, data) {
  const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_PATH || 'playwright');
  const browser = await chromium.launch({
    headless: true,
    executablePath: process.env.CHROMIUM_PATH || undefined,
    args: ['--disable-background-networking', '--no-proxy-server'],
  });
  const errors = [];
  const page = await browser.newPage({ viewport: { width: 375, height: 812 } });
  page.setDefaultTimeout(15000);
  page.on('pageerror', (e) => errors.push(e.message));
  try {
    await page.goto(d.origin + '/#room=' + room.roomId);
    await page.fill('#connect [name=name]', '浏览器访客');
    await page.click('#connect .go');
    await page.locator('#net[data-online=true]').waitFor();
    await page.fill('#draft', '窄屏草稿，保持不变');
    await show(page);
    const abort = (route) => route.abort('failed');
    await page.route(d.origin + '/v1/rpc', abort);
    await search(page, '基准配置');
    await page.locator('#history-error').waitFor();
    await page.unroute(d.origin + '/v1/rpc', abort);
    await page.click(action('retry'));
    await expectHits(page, [data.final, data.review, data.anchor]);
    await page.locator('#history-error').waitFor({ state: 'hidden' });
    await page.locator('#history-results mark').first().waitFor();
    await page.screenshot({ path: join(shots, 'narrow.png') });
    const overflow = await page.locator('#chat-history').evaluate((el) => el.scrollWidth - el.clientWidth);
    assert.ok(overflow <= 1, 'history panel overflows at 375px');
    await page.click(action('date'));
    await page.locator('#history-range').waitFor();
    await page.screenshot({ path: join(shots, 'narrow-calendar.png') });
    const menu = await page.locator('#history-menu').boundingBox();
    assert.ok(menu.x >= 0 && menu.x + menu.width <= 375, 'calendar clipped at 375px');
    await page.keyboard.press('Escape');
    await page.click(action('clear'));
    await category(page, 'file', [data.file]);
    const [download] = await Promise.all([
      page.waitForEvent('download'),
      hit(page, data.file).locator('[data-download]').click(),
    ]);
    assert.equal(download.suggestedFilename(), '接口规范.md');
    assert.equal(await readFile(await download.path(), 'utf8'), sourceText);
    await category(page, 'link', [data.link]);
    await hit(page, data.link).locator('[data-history=context]').click();
    await page.locator('#history-context .history-hit.target').waitFor();
    await page.keyboard.press('Escape');
    await expectHits(page, [data.link]);
    await page.keyboard.press('Escape');
    await page.locator('#chat-history').waitFor({ state: 'hidden' });
    await show(page);
    await category(page, 'bot', [data.bot]);
    await hit(page, data.bot).locator('[data-history=reply]').click();
    await page.locator('#replyto').filter({ hasText: data.bot.text }).waitFor();
    assert.equal(await page.inputValue('#draft'), '窄屏草稿，保持不变');
    assert.deepEqual(errors, []);
    console.log('PASS 375px guest, RPC retry, calendar, download, context, reply and draft');
  } catch (error) {
    await page.screenshot({ path: join(shots, 'narrow-failure.png') }).catch(() => {});
    throw error;
  } finally {
    await browser.close();
  }
}

await d.desktopTest(shots, async () => {
  const { address } = await d.start();
  const a = await makeRoom('采集链路联调');
  const data = await seed(a);
  const b = await makeRoom('版本发布清单');
  await desktopHistory(a, b, data, address);
  await narrowHistory(a, data);
  await rm(join(shots, 'narrow-failure.png'), { force: true });
});
