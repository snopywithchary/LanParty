// Optional desktop smoke test. See docs/开发与测试.md for build flags.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { setTimeout as delay } from 'node:timers/promises';
import { connect } from '../app/go-wire.mjs';
import {
  desktopTest,
  start,
  stopServer,
  launch,
  secondInstance,
  foreground,
  click,
  screenshot,
  link,
  net,
  selected,
  quit,
  open,
  submit,
  joinPeer,
  post,
  rows,
  expectRows,
  send,
  unread,
  page,
  origin,
  app,
  running,
} from './fixtures/desktop.mjs';

// Keep the normal foreground assertions intact. The independent background
// run checks native visibility and unread delivery without demanding focus.
const background = process.argv.includes('--background');
function hasWindow(visible) {
  const handle = execFileSync(
    'pwsh.exe',
    [
      '-NoLogo',
      '-NoProfile',
      '-Command',
      `(Get-Process -Id ${app.pid} -ErrorAction Stop).MainWindowHandle.ToInt64()`,
    ],
    { windowsHide: true, encoding: 'utf8', timeout: 20000 },
  ).trim();
  assert.match(handle, /^-?\d+$/);
  assert.equal(handle !== '0', visible, 'unexpected Wails window visibility');
}

async function hideWindow() {
  await page.evaluate(async () => (await import('/wails/runtime.js')).Window.Hide());
  hasWindow(false);
  assert.equal(
    await page.evaluate(async () => (await import('/wails/runtime.js')).Window.IsFocused()),
    false,
  );
}

async function startDesktop() {
  await launch({ requireFocus: !background });
  if (background) await secondInstance();
}

async function blockedNavigation() {
  const before = page.url();
  const blocked = await page.evaluate(() => {
    const a = document.createElement('a');
    a.href = 'data:text/plain,unexpected-navigation';
    let prevented = false;
    a.onclick = (event) => {
      prevented = event.defaultPrevented;
    };
    document.body.append(a);
    a.click();
    a.remove();
    return prevented;
  });
  assert.ok(blocked, 'navigation guard did not handle the link');
  assert.equal(page.url(), before);
  await page.locator('#connect').waitFor();
}

async function alerts() {
  await click('settings');
  await page.check('#alerts [name=enabled]');
  const preview = page.locator('#alerts [name=preview]');
  const next = !(await preview.isChecked());
  await preview.setChecked(next);
  await click('saveAlerts');
  await page.locator('#alerts').waitFor({ state: 'hidden' });
  await click('settings');
  assert.equal(await preview.isChecked(), next);
  await click('close');
  await click('silent');
  await page.locator('[data-do=silent][aria-pressed=true]').waitFor();
}

async function mute(id) {
  await page.click('.chathead [data-do=members]');
  await page.click('#rail [data-do=mute]');
  await page.locator('#switcher [data-room="' + id + '"].muted').waitFor();
  await page.click('#rail [data-do=members]');
}

async function archive(id) {
  await click('resources');
  await page.click('.resource-tabs [data-id=history]');
  await page.fill('#history-query', '采样率 100 MHz');
  await page.press('#history-query', 'Enter');
  const result = page.locator('#history-results .history-hit').filter({ hasText: '采样率 100 MHz' });
  await result.waitFor();
  assert.match(await result.innerText(), /接口说明\.md[^]*第 3 行/);
  assert.equal(await result.getAttribute('data-key'), id);
  await screenshot('archive');
  await result.locator('[data-history=locate]').click();
  await page.locator('#chat-history').waitFor({ state: 'hidden' });
}

const draftA = '接口联调尚未发送的草稿';
const draftB = '交付清单尚未发送的草稿';
const expectDraft = async (text) => assert.equal(await page.inputValue('#draft'), text);

await desktopTest(background ? 'desktop-background' : 'desktop', async () => {
  const first = await start();
  const creator = await connect('', undefined, origin);
  const { roomId: b } = await creator.call('create', { name: '测试同事', title: '交付清单' });
  let { client: peerB } = await joinPeer(b, creator.secret);

  await startDesktop();
  await screenshot('home');
  await blockedNavigation();
  await alerts();
  const a = await submit(first.address, '接口联调');
  assert.notEqual(a, b);
  const joined = await joinPeer(a);
  let peerA = joined.client;
  const owner = joined.state.members.find((m) => m.owner);
  assert.equal(owner?.name, '测试桌面');
  const idsA = [await send('来自桌面的消息', peerA)];
  if (background) await hideWindow();
  const reply = await post(peerA, '请核对接口说明');
  idsA.push(reply.id);
  if (background) {
    await unread(a, 1);
    await secondInstance();
    hasWindow(true);
    await click('addRoom');
    await page.locator('#connect').waitFor();
    await open(a);
    await unread(a, 0);
    console.log(
      'PASS current room received an unread message while hidden, explicit selection marked it read',
    );
  }
  await expectRows(idsA);
  const item = rows().filter({ hasText: reply.text });
  await item.hover();
  await item.locator('[data-do=reply]').click();
  const file = Buffer.from('# 接口说明\n\n采样率 100 MHz');
  await page.setInputFiles('#fileInput', { name: '接口说明.md', mimeType: 'text/markdown', buffer: file });
  await page.fill('#draft', draftA);
  await click('addRoom');
  await submit(first.address, '', b);
  await expectDraft('');
  const idsB = [await send('交付前核对', peerB)];
  await page.fill('#draft', draftB);
  await delay(210);
  idsA.push((await post(peerA, '@测试桌面 请确认采样率')).id);
  await delay(210);
  idsA.push((await post(peerA, '另请核对版本号')).id);
  await unread(a, 2);
  await link(a).locator('em.mention').waitFor();
  await expectRows(idsB);
  await expectDraft(draftB);
  await screenshot('unread');
  await page.fill('#sessionSearch', a);
  assert.equal(await link(b).count(), 0);
  await expectRows(idsB);
  await page.press('#sessionSearch', 'Escape');
  await selected(b);
  await open(a);
  await unread(a, 0);
  await expectRows(idsA);
  await expectDraft(draftA);
  await page.locator('#replyto').filter({ hasText: reply.text }).waitFor();
  await page.locator('#fileTray').filter({ hasText: '接口说明.md' }).waitFor();
  idsA.push(await send('采样率已确认，请查看附件', peerA));
  const published = (await peerA.call('poll', { since: '0' })).messages.at(-1);
  assert.equal(published.replyTo, reply.id);
  assert.equal(published.files[0].name, '接口说明.md');
  const part = await peerA.call('fileGet', { id: published.files[0].id, index: 0 });
  assert.ok(file.equals(Buffer.from(part.data, 'base64url')));
  await page.fill('#draft', draftA);
  await open(b);
  await expectRows(idsB);
  await expectDraft(draftB);
  await mute(b);
  await open(a);
  await expectDraft(draftA);
  await screenshot('chat');
  await archive(published.id);
  await expectDraft(draftA);
  console.log(
    'PASS create, join, inactive room messages, unread, per-room drafts, quote and attachment bytes',
  );

  await page.reload();
  await open(a);
  await expectRows(idsA);
  await expectDraft(draftA);
  await open(b);
  await expectRows(idsB);
  await expectDraft(draftB);
  await open(a);
  if (background) hasWindow(true);
  await page.evaluate(async () => (await import('/wails/runtime.js')).Window.Close());
  if (background) hasWindow(false);
  idsB.push((await post(peerB, '窗口关闭期间的消息')).id);
  await secondInstance();
  assert.ok(running(app));
  if (background) hasWindow(true);
  else await foreground();
  await unread(b, 1);
  await link(b).locator('.unread-dot').waitFor();
  await open(b);
  await expectRows(idsB);
  await expectDraft(draftB);
  await open(a);
  console.log('PASS WebView close, background delivery and second-instance activation');
  await stopServer();
  await net(false);
  const again = await start(new URL(origin).port);
  assert.deepEqual(again, first);
  peerA = (await joinPeer(a, peerA.secret)).client;
  peerB = (await joinPeer(b, peerB.secret)).client;
  idsB.push((await post(peerB, '服务恢复后的未读消息')).id);
  idsA.push((await post(peerA, '服务恢复后重新同步')).id);
  await net(true);
  await expectRows(idsA);
  await unread(b, 1);
  await expectDraft(draftA);
  console.log('PASS WebView reload, service restart, catchup and per-room drafts');

  await quit();
  await delay(210);
  idsB.push((await post(peerB, '桌面退出期间收到的第二条未读消息')).id);
  idsA.push((await post(peerA, '桌面退出期间收到的消息')).id);
  await startDesktop();
  await open(a);
  await page.locator('[data-do=silent][aria-pressed=true]').waitFor();
  await unread(b, 2);
  await expectRows(idsA);
  if (background) {
    await open(b);
    await open(a);
  } else await foreground();
  await unread(a, 0);
  await expectDraft(draftA);
  const rejoined = await peerA.call('join', { name: '测试同事' });
  assert.equal(rejoined.members.find((m) => m.owner)?.uid, owner.uid);
  await screenshot('restored');
  await open(b);
  await expectRows(idsB);
  await expectDraft(draftB);
  await unread(b, 0);
  if (process.argv.includes('--pages')) {
    await open(a);
    const total = 105;
    for (let i = 1; i <= total; i++) {
      await delay(210);
      idsB.push((await post(peerB, '后台连续消息 ' + i)).id);
    }
    await unread(b, total);
    await expectRows(idsA);
    await expectDraft(draftA);
    await open(b);
    await unread(b, 0);
    await expectRows(idsB);
    await expectDraft(draftB);
    console.log('PASS 105 consecutive background messages, contiguous IDs and unread reset');
  }
  await page.click('.chathead [data-do=members]');
  await click('leave');
  await click('yesLeave');
  await link(b).waitFor({ state: 'hidden' });
  await open(a);
  await expectRows(idsA);
  await expectDraft(draftA);
  await quit();
  await startDesktop();
  await open(a);
  assert.equal(await link(b).count(), 0);
  await expectRows(idsA);
  await expectDraft(draftA);
  idsA.push(await send('退出另一群后仍能正常发言', peerA));
  await expectRows(idsA);
  await quit();
  console.log('PASS desktop restarts, stable identity, unread recovery, permanent leave and clean exit');
});
