// Launch an isolated Wails application. Attach only via its own WebView2 profile.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { mkdir, mkdtemp, readFile, rm } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { setTimeout as delay } from 'node:timers/promises';
import { connect } from '../../app/go-wire.mjs';
import { cleanup, running, stopped as stopProcess } from './process.mjs';

const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_PATH || 'playwright');
const desktop = resolve(process.env.TONGPIN_GO_DESKTOP || 'out/tp-go/tongpin-smoke.exe');
const server = resolve(process.env.TONGPIN_GO_SERVER || 'out/tp-go/tongpin-server.exe');
const root = await mkdtemp(join(tmpdir(), '同频 Wails-'));
const home = join(root, '桌面');
const profile = join(home, 'WebView2');
const errors = [];
const desktopStartTimeout = 75000;
const env = { ...process.env, TONGPIN_HOME: home };
delete env.TONGPIN_TEST_CLI;
let shots;
let app, service, browser, page, origin;

async function start(port = '0') {
  service = spawn(server, ['--data', join(root, '服务端'), '--port', port, '--stdin-control'], {
    windowsHide: true,
    stdio: ['pipe', 'pipe', 'inherit'],
  });
  const lines = createInterface({ input: service.stdout });
  const [line] = await Promise.race([
    once(lines, 'line', { signal: AbortSignal.timeout(20000) }),
    once(service, 'close').then(() => assert.fail('server stopped before startup')),
  ]);
  const info = JSON.parse(line);
  assert.match(info.address, /^127\.0\.0\.1:\d+$/);
  origin = 'http://' + info.address;
  return info;
}

const stopped = (child, action) => stopProcess(child, action, child === app ? 'desktop' : 'server');
const stopServer = () => stopped(service, () => service.stdin.end('quit\n'));

async function secondInstance(...args) {
  const other = spawn(desktop, ['--data', home, ...args], {
    env,
    windowsHide: true,
    stdio: 'ignore',
    timeout: desktopStartTimeout,
  });
  const [code, signal] = await once(other, 'close');
  assert.equal(code, 0, `second instance did not exit cleanly, signal ${signal}`);
}

export async function activePort(directory = profile) {
  const file = join(directory, 'EBWebView', 'DevToolsActivePort');
  // Chromium briefly locks this file while replacing the previous endpoint.
  for (let attempt = 0; ; attempt++) {
    try {
      return await readFile(file, 'utf8');
    } catch (error) {
      if (error.code === 'ENOENT') return '';
      if (error.code !== 'EBUSY' || attempt >= 20) throw error;
      await delay(100);
    }
  }
}

async function launch({ requireFocus = true } = {}) {
  // Wails ignores environment overrides. Only the desktop_smoke build requests CDP on port 0.
  const previous = await activePort();
  app = spawn(desktop, ['--data', home], { env, windowsHide: true, stdio: ['ignore', 'inherit', 'inherit'] });
  await once(app, 'spawn');
  const deadline = Date.now() + desktopStartTimeout;
  while (Date.now() < deadline && running(app)) {
    const file = await activePort();
    if (file && file !== previous) {
      const [port, path] = file.trim().split(/\r?\n/);
      if (/^\d+$/.test(port) && /^\/devtools\/browser\/[a-zA-Z0-9-]+$/.test(path)) {
        browser = await chromium.connectOverCDP('ws://127.0.0.1:' + port + path, { timeout: 30000 });
        break;
      }
    }
    await delay(100);
  }
  assert.ok(browser, 'No new CDP endpoint in the test WebView2 profile');
  const [context] = browser.contexts();
  page = context.pages()[0] || (await context.waitForEvent('page', { timeout: 15000 }));
  page.setDefaultTimeout(18000);
  page.on('pageerror', (error) => errors.push(error.message));
  const checkTransport = (req) => {
    if (new URL(req.url()).host === new URL(origin).host)
      errors.push('WebView opened a direct connection to the group service');
  };
  page.on('request', checkTransport);
  page.on('websocket', checkTransport);
  await page.locator('#connect, #draft').first().waitFor();
  assert.equal(new URL(page.url()).origin, 'http://wails.localhost');
  // A process launched with windowsHide may own foreground focus before
  // the frame itself is visible. Always request a real window on launch.
  if (requireFocus) {
    await secondInstance();
    await foreground();
  }
  console.log('Wails WebView2', browser.version(), new URL(page.url()).origin);
}

async function foreground() {
  // A hidden process launcher can consume the first Windows show request.
  for (let i = 0; i < 3; i++) {
    if (await page.evaluate(async () => (await import('/wails/runtime.js')).Window.IsFocused())) return;
    await secondInstance();
    await delay(300);
  }
  assert.ok(
    await page.evaluate(async () => (await import('/wails/runtime.js')).Window.IsFocused()),
    'test window was not foregrounded',
  );
}

const click = (name) =>
  page
    .locator('[data-do="' + name + '"]:visible')
    .first()
    .click();
const screenshot = (name, target = page) =>
  target.screenshot({ path: join(shots, name + '.png'), timeout: 6000 });
const link = (id) => page.locator('[data-do=switch][data-room="' + id + '"]:visible').first();
const net = (online) => page.locator('#net[data-online="' + online + '"]').waitFor();
const selected = (id) => page.locator('#switcher .room-link.selected[data-room="' + id + '"]').waitFor();

export async function assistantWindow() {
  const key = await page.locator('#switcher .room-link.selected').getAttribute('data-group');
  await page.click('.chathead [data-do=wake]');
  for (let i = 0; i < 180; i++) {
    const studio = browser
      .contexts()
      .flatMap((c) => c.pages())
      .find((p) => p.url().endsWith('/assistant.html'));
    if (studio) {
      if (!studio.smoke) {
        studio.smoke = true;
        studio.setDefaultTimeout(20000);
        studio.on('pageerror', (error) => errors.push(error.message));
      }
      await studio.locator('.studio-head[data-active-group="' + key + '"]').waitFor();
      return { studio, key };
    }
    await delay(125);
  }
  throw Error('Missing independent assistant window');
}

async function quit() {
  await click('quit');
  await stopped(app, () => click('yesQuit'));
  await browser.close();
  app = browser = page = undefined;
}

async function open(id) {
  await link(id).waitFor();
  if (!(await link(id).evaluate((el) => el.classList.contains('selected')))) await link(id).click();
  await selected(id);
  await net(true);
}

async function submit(address, title, roomId, member = '测试桌面') {
  await click(roomId ? 'join' : 'host');
  await page.fill('#connect [name=address]', address);
  await page.fill('#connect [name=name]', member);
  if (roomId) await page.fill('#connect [name=roomId]', roomId);
  else await page.fill('#connect [name=title]', title);
  await page.click('#connect .go');
  await net(true);
  const current = page.locator('#switcher .room-link.selected');
  const id = await current.getAttribute('data-room');
  assert.match(id, /^\d{10}$/);
  if (roomId) assert.equal(id, roomId);
  return id;
}

async function joinPeer(id, secret) {
  const client = await connect(id, secret, origin);
  const state = await client.call('join', { name: '测试同事' });
  return { client, state };
}

const post = (client, text) => client.call('send', { requestId: randomUUID(), text });
const rows = () => page.locator('#log article.msg[data-key]');

async function expectRows(ids) {
  await page.locator('#log article.msg[data-key="' + ids.at(-1) + '"]').waitFor();
  // The newest page can render before the missing middle range has been fetched.
  await rows()
    .nth(ids.length - 1)
    .waitFor({ state: 'attached' });
  assert.deepEqual(
    await rows().evaluateAll((nodes) => nodes.map((n) => n.dataset.key)),
    ids,
    'missing, duplicated or mixed messages',
  );
}

async function send(text, client) {
  await page.fill('#draft', text);
  await click('send');
  const message = rows().filter({ hasText: text });
  await message.waitFor();
  await page.locator('#log .pending-message').waitFor({ state: 'detached' });
  const id = await message.getAttribute('data-key');
  const live = await client.call('poll', { since: '0' });
  assert.equal(live.messages.filter((m) => m.id === id && m.text === text).length, 1);
  return id;
}

async function unread(id, n) {
  await page.locator('#switcher [data-room="' + id + '"][data-unread="' + n + '"]').waitFor();
}

export {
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
};

export async function desktopTest(name, run) {
  let failure;
  shots = resolve(process.env.TONGPIN_SHOTS || 'out/tp-go', name);
  try {
    await mkdir(shots, { recursive: true });
    await run({ root, env });
    assert.deepEqual(errors, []);
    await rm(join(shots, 'failure.png'), { force: true });
    console.log('Screenshots:', shots);
  } catch (error) {
    failure = error;
    if (page && !page.isClosed()) {
      await screenshot('failure').catch(() => {});
      console.error(
        'UI:',
        (
          await page
            .locator('body')
            .innerText({ timeout: 2000 })
            .catch(() => '')
        ).slice(0, 750),
      );
    }
    const view = browser
      ?.contexts()
      .flatMap((c) => c.pages())
      .find((p) => p.url().endsWith('/assistant.html'));
    if (view) {
      console.error(
        'Assistant:',
        (
          await view
            .locator('body')
            .innerText({ timeout: 1500 })
            .catch(() => '')
        ).slice(0, 900),
      );
      await view.screenshot({ path: join(shots, 'assistant-failure.png'), timeout: 3000 }).catch(() => {});
    }
    console.error('WebView errors:', errors);
  } finally {
    await cleanup(failure, [
      () => stopped(app, () => secondInstance('--quit')),
      () => browser?.close(),
      stopServer,
      () => rm(root, { recursive: true, force: true, maxRetries: 8, retryDelay: 200 }),
    ]);
  }
}
