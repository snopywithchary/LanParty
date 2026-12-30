// Two isolated browser contexts and one disposable Go server. No desktop or real LAN groups.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { setTimeout as delay } from 'node:timers/promises';
import { connect } from '../app/go-wire.mjs';

const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_PATH || 'playwright');
const binary = resolve(process.env.TONGPIN_GO_SERVER || 'out/tp-go/tongpin-server.exe');
const data = await mkdtemp(join(tmpdir(), 'tp-go-chat-'));
const extended = process.argv.includes('--pages');
const archive = process.argv.includes('--archive');
const errors = [];
let browser, child;

async function start(port = '0') {
  child = spawn(
    binary,
    [
      '--data',
      data,
      '--port',
      port,
      '--stdin-control',
      ...(process.env.TEST_WEB ? ['--web', process.env.TEST_WEB] : []),
    ],
    {
      windowsHide: true,
      stdio: ['pipe', 'pipe', 'inherit'],
    },
  );
  await once(child, 'spawn');
  const output = createInterface({ input: child.stdout });
  const [line] = await Promise.race([
    once(output, 'line', { signal: AbortSignal.timeout(20000) }),
    once(output, 'close').then(() => {
      throw Error('server closed before reporting address');
    }),
  ]);
  const info = JSON.parse(line);
  assert.match(info.address, /^127\.0\.0\.1:\d+$/);
  assert.ok(info.serverId);
  return { origin: 'http://' + info.address, serverId: info.serverId };
}

async function stop() {
  if (!child?.pid || child.exitCode !== null || child.signalCode !== null) return;
  const done = once(child, 'close');
  const timer = setTimeout(() => child.kill(), 12000);
  try {
    child.stdin.end('quit\n');
    const [code] = await done;
    assert.equal(code, 0, 'expected a clean server shutdown');
  } finally {
    clearTimeout(timer);
  }
}

const net = (page, online) => page.locator('#net[data-online="' + online + '"]').waitFor();
const rows = (page) => page.locator('#log article.msg[data-key]');
const row = (page, id) => page.locator('#log article.msg[data-key="' + id + '"]');
const member = (page, name) => page.locator('#members .person-id').getByText(name, { exact: true });

async function guest(url, name) {
  const page = await browser.newPage();
  page.setDefaultTimeout(20000);
  page.on('pageerror', (error) => errors.push(error.message));
  await page.goto(url);
  await page.fill('#connect [name=name]', name);
  await page.click('#connect .go');
  await net(page, true);
  return page;
}

async function send(page, text) {
  const before = await rows(page).count();
  await page.fill('#draft', text);
  await page.click('[data-do=send]');
  const posted = rows(page).nth(before);
  await posted.waitFor();
  assert.ok(await posted.evaluate((el) => el.classList.contains('mine')));
  assert.ok((await posted.locator('.text').innerText()).includes(text));
  await page.locator('#log .pending-message').waitFor({ state: 'detached' });
  return posted.getAttribute('data-key');
}

async function expectRows(page, ids) {
  await row(page, ids.at(-1)).waitFor();
  const actual = await rows(page).evaluateAll((items) => items.map((el) => el.dataset.key));
  assert.deepEqual(actual, ids, 'visible messages must be ordered, complete and unique');
  assert.equal(await page.locator('#log .pending-message').count(), 0);
}

async function uploadVersions(a, b, ids) {
  const versions = [];
  for (const [n, keyword] of ['停机前同步校准', '新版本同步校准'].entries()) {
    const buffer = Buffer.from('# 接口\n\n' + keyword + '\n' + (n ? '' : 'a'.repeat(256 * 1024)));
    await delay(210);
    await a.setInputFiles('#fileInput', { name: '接口.md', mimeType: 'text/markdown', buffer });
    const id = await send(a, '资料版本' + (n + 1));
    ids.push(id);
    const file = row(b, id).locator('[data-download]');
    await file.waitFor();
    versions.push({ id, keyword, buffer, fileId: await file.getAttribute('data-download') });
  }
  assert.notEqual(versions[0].fileId, versions[1].fileId);
  await expectRows(b, ids);
  console.log('PASS multipart upload and two versions of the same filename');
  return versions;
}

async function openResources(page, tab) {
  await page.click('[data-do=resources]');
  await page.click('.resource-tabs [data-action=tab][data-id=' + tab + ']');
}

async function searchVersion(page, version) {
  await openResources(page, 'history');
  await page.fill('#history-query', version.keyword);
  await page.press('#history-query', 'Enter');
  const result = page.locator('#history-results .history-hit').filter({ hasText: version.keyword });
  await result.waitFor();
  assert.equal(await page.locator('#history-results .history-hit').count(), 1);
  assert.match(await result.innerText(), /接口\.md[^]*第 3 行/);
  assert.equal(await result.getAttribute('data-key'), version.id);
  return result;
}

async function verifyArchive(a, b, owner, versions) {
  await b.reload();
  await net(b, true);
  if (extended) assert.equal(await row(b, versions[0].id).count(), 0);
  for (const v of versions) {
    const hit = await searchVersion(b, v);
    await hit.locator('[data-history=locate]').click();
    await b.locator('#chat-history').waitFor({ state: 'hidden' });
    const button = row(b, v.id).locator('[data-download]');
    assert.equal(await button.getAttribute('data-download'), v.fileId);
    const [download] = await Promise.all([b.waitForEvent('download'), button.click()]);
    assert.equal(download.suggestedFilename(), '接口.md');
    const received = await readFile(await download.path());
    assert.ok(received.equals(v.buffer), 'downloaded file version differs from uploaded bytes');
  }
  console.log('PASS post-restart attachment full-text search, source location and byte-for-byte downloads');

  const selected = await searchVersion(b, versions[0]);
  await selected.locator('[data-history=collect]').click();
  await b.click('[data-action=propose]');
  await b.fill('#proposal [name=title]', '版本核对');
  await b.fill('#proposal [name=text]', '原始版本已完成核对');
  await b.click('#proposal button.primary');
  await b.locator('#resources [data-note]').filter({ hasText: '待确认' }).waitFor();
  assert.equal(await b.locator('[data-action=approve]').count(), 0);
  await b.click('[data-do=close]');

  const reviewer = (await owner.call('join', { name: '群主' })).members.find((m) => m.name === '小林');
  assert.ok(reviewer);
  await owner.call('knowledge.review', { action: 'maintain', uid: reviewer.uid, enabled: true });
  await openResources(a, 'knowledge');
  await a.click('[data-action=approve]');
  await a.locator('#resources [data-note]').filter({ hasText: '已生效 v1' }).waitFor();
  await a.click('[data-do=close]');
  await openResources(b, 'knowledge');
  const note = b.locator('#resources [data-note]').filter({ hasText: '已生效 v1' });
  await note.waitFor();
  assert.equal(await note.locator('[data-action=locate]').getAttribute('data-id'), versions[0].id);
  await b.click('[data-action=tab][data-id=summary]');
  await b.click('[data-action=request]');
  await b
    .locator('#resources')
    .getByText(/排队中/)
    .waitFor();
  await b.click('[data-do=close]');
  console.log('PASS member proposal, maintainer approval, source and summary queue without a worker');
}

try {
  const { origin, serverId } = await start();
  const creator = await connect('', undefined, origin);
  const { roomId } = await creator.call('create', { name: '群主', title: '浏览器联调' });
  assert.match(roomId, /^\d{10}$/);
  browser = await chromium.launch({
    executablePath: process.env.CHROMIUM_PATH || undefined,
    headless: true,
    args: ['--no-proxy-server', '--disable-background-networking'],
  });
  const url = origin + '/#room=' + roomId;
  const a = await guest(url, '小林');
  const b = await guest(url, '小陈');
  await Promise.all([member(a, '小陈').waitFor(), member(b, '小林').waitFor()]);
  const question = await send(a, '@小陈 请确认同步');
  await row(b, question).hover();
  await row(b, question).locator('[data-do=reply]').click();
  const reply = await send(b, '已经收到\n明天确认');
  const ids = [question, reply];
  for (const page of [a, b]) {
    await expectRows(page, ids);
    assert.match(await row(page, reply).locator('.quoted').innerText(), /小林.*请确认同步/);
    const extraHeight = await row(page, question)
      .locator('.text')
      .evaluate((bubble) => {
        const style = getComputedStyle(bubble);
        const padding = parseFloat(style.paddingTop) + parseFloat(style.paddingBottom);
        return bubble.clientHeight - padding - bubble.querySelector('.markdown').offsetHeight;
      });
    assert.ok(Math.abs(extraHeight) <= 1, 'single-line bubble has ' + extraHeight + 'px of extra space');
    assert.equal(await row(page, reply).locator('.text > .markdown').innerText(), '已经收到\n明天确认');
  }
  console.log('PASS two guests, single-line bubble height, preserved line break and quoted reply');
  await row(b, reply).hover();
  await row(b, reply).locator('[data-do=discussion]').click({ timeout: 3000 });
  await b.locator('#discussion').waitFor();
  assert.equal(await b.locator('#discussion [data-entry]').count(), 2);
  assert.equal(await b.locator('#discussion [data-state-action]').count(), 0);
  await row(a, question).hover();
  await row(a, question).locator('[data-do=discussion]').click();
  await a.locator('#discussion [data-state-action=paused]').click();
  await b.locator('#discussion[data-state=paused]').waitFor();
  await a.locator('#discussion [data-state-action=active]').click();
  await b.locator('#discussion[data-state=active]').waitFor();
  await a.locator('#discussion [data-state-action=ended]').click();
  await a.locator('#discussion [data-confirm-end]').click();
  await b.locator('#discussion[data-state=ended]').waitFor();
  for (const view of [a, b]) await view.locator('#modal [data-do=close]').click();
  console.log('PASS isolated discussion, root controls and cross-window updates');
  await a.click('[data-do=rename]');
  await a.fill('#renameForm input', '小林改名');
  await a.click('#renameForm button');
  await member(b, '小林改名').waitFor();
  await a.reload();
  await net(a, true);
  assert.equal(await a.locator('#myNickname').innerText(), '小林改名');
  await a.click('[data-do=rename]');
  await a.fill('#renameForm input', '小林');
  await a.click('#renameForm button');
  await member(b, '小林').waitFor();
  await a.setInputFiles('#fileInput', {
    name: 'quote.txt',
    mimeType: 'text/plain',
    buffer: Buffer.from('ready'),
  });
  const fileId = await send(a, '附件原文');
  await row(b, fileId).hover();
  await row(b, fileId).locator('[data-do=reply]').click();
  const answerId = await send(b, '引用文件');
  ids.push(fileId, answerId);
  const download = row(a, answerId).locator('.quoted [data-download]');
  await download.waitFor();
  assert.equal(
    await download.getAttribute('data-download'),
    await row(a, fileId).locator('[data-download]').getAttribute('data-download'),
  );
  const received = a.waitForEvent('download');
  await download.click();
  assert.equal(await readFile(await (await received).path(), 'utf8'), 'ready');
  await a.click('[data-do=history]');
  await a.fill('#history-query', '引用文件');
  await a.press('#history-query', 'Enter');
  const quoted = a.locator(
    '#history-results .history-hit[data-key="' + answerId + '"] .quoted [data-download]',
  );
  await quoted.waitFor();
  assert.equal(await quoted.getAttribute('data-download'), await download.getAttribute('data-download'));
  await a.click('#chat-history [data-history=close]');
  console.log('PASS rename, reload, quoted original download and history attachment');
  const versions = archive ? await uploadVersions(a, b, ids) : null;
  const previous = ids.slice();

  // Restart with the same port while B stays offline. A reconnects first.
  // This closes the old sockets without mocking any RPC, WS frames or origins.
  await b.context().setOffline(true);
  await stop();
  await Promise.all([net(a, false), net(b, false)]);
  assert.deepEqual(await start(new URL(origin).port), { origin, serverId });
  await net(a, true);
  await expectRows(a, ids);
  ids.push(await send(a, '离线期间消息'));
  await delay(210);
  ids.push(await send(a, '离线期间消息'));
  assert.notEqual(ids.at(-1), ids.at(-2), 'distinct sends with identical text must not collapse');
  const owner = await connect(roomId, creator.secret, origin);
  await owner.call('join', { name: '群主' });
  await member(a, '群主').waitFor();
  const request = { text: '重试后仍应只有一条', requestId: randomUUID() };
  const sent = await owner.call('send', request);
  ids.push(sent.id);
  assert.equal((await owner.call('send', request)).id, sent.id);
  await assert.rejects(owner.call('send', { ...request, text: '错误覆盖' }), { code: 'conflict' });
  assert.equal((await owner.call('receipt', { requestId: request.requestId })).id, sent.id);
  console.log('PASS retried send, content conflict and original receipt');
  if (extended) {
    for (let i = 0; i < 101; i++) {
      await delay(210);
      const item = await owner.call('send', { text: '补齐第' + i + '条', requestId: randomUUID() });
      ids.push(item.id);
    }
  }
  await expectRows(a, ids);
  await expectRows(b, previous);
  await b.context().setOffline(false);
  await net(b, true);
  await expectRows(b, ids);
  await member(a, '小陈').waitFor();
  ids.push(await send(b, '重连后确认'));
  for (const page of [a, b]) await expectRows(page, ids);
  console.log('PASS server restart, same identity, offline catch-up and unique ordering');

  if (extended) {
    await b.reload();
    await net(b, true);
    await expectRows(b, ids.slice(-100));
    await b.click('[data-do=before]');
    await row(b, question).waitFor();
    await expectRows(b, ids);
    console.log('PASS reload and older history across the 100-message boundary');
  }
  if (archive) await verifyArchive(a, b, owner, versions);
  await owner.call('bot', { name: '测试助手', version: 'sample', allMembers: true });
  const prompt = await send(a, '@测试助手 状态测试');
  const indicator = row(b, prompt).locator('.agent-progress');
  await indicator.getByText('测试助手 · ⚪ 等待接收').waitFor();
  await owner.call('bot.progress', { version: 'sample', id: prompt, sequence: 1, state: 'read' });
  await indicator.getByText('测试助手 · 📖 正在读取').waitFor();
  const long = '合成数据🙂'.repeat(10000);
  const answer = await owner.call('send', {
    asBot: true,
    version: 'sample',
    replyTo: prompt,
    requestId: 'wake-' + prompt,
    text: long,
  });
  await indicator.locator('small').waitFor({ state: 'detached' });
  for (const page of [a, b]) {
    const article = row(page, answer.id);
    await article.locator('details summary').click();
    assert.equal(await article.locator('.markdown').innerText(), long);
  }
  console.log('PASS receipt, status, reply cleanup and long message');
  await b.click('[data-do=leave]');
  await b.click('[data-do=yesLeave]');
  await b.locator('#connect').waitFor();
  await member(a, '小陈').waitFor({ state: 'detached' });
  await owner.call('endRoom');
  await net(a, false);
  await a.locator('#notice').filter({ hasText: '结束' }).waitFor();
  assert.deepEqual(errors, []);
  console.log('PASS leave and owner termination');
} finally {
  try {
    await browser?.close();
  } finally {
    await stop();
    await rm(data, { recursive: true, force: true, maxRetries: 3 });
  }
}
