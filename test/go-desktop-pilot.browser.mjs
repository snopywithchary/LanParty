// Single-host Windows pilot. Only the isolated desktop_smoke build exposes CDP.
// No user profile, real LAN group, CLI, assistant, or foreground activation.
import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { once } from 'node:events';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { release } from 'node:os';
import { basename, join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';

const desktop = resolve(process.env.TONGPIN_GO_DESKTOP || 'out/tp-go/tongpin-smoke.exe');
const server = resolve(process.env.TONGPIN_GO_SERVER || 'out/tp-go/tongpin-server.exe');
process.env.TONGPIN_GO_DESKTOP = desktop;
process.env.TONGPIN_GO_SERVER = server;
const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_PATH || 'playwright');
const a = await import('./fixtures/desktop.mjs');
const errors = [];
const report = (label, data) => console.log(label, JSON.stringify(data));
const rows = (page) => page.locator('#log article.msg[data-key]');
const net = (page, status) => page.locator('#net[data-online="' + status + '"]').waitFor({ timeout: 45000 });
const action = (page, op) =>
  page
    .locator('[data-do="' + op + '"]')
    .first()
    .evaluate((button) => button.click());
const quiet = async (page) => {
  if ((await page.locator('[data-do=silent]').getAttribute('aria-pressed')) !== 'true')
    await action(page, 'silent');
  await page.locator('[data-do=silent][aria-pressed=true]').waitFor({ state: 'attached' });
};

// The shared fixture owns S and A. A second process needs its own data directory,
// DevToolsActivePort and shutdown signal. It never launches another service.
async function withSecond(root, env, fn) {
  const home = join(root, '桌面 B');
  const app = spawn(desktop, ['--data', home], {
    env: { ...env, TONGPIN_HOME: home },
    windowsHide: true,
    stdio: 'ignore',
  });
  const closed = once(app, 'close');
  let webview;
  try {
    const profile = join(home, 'WebView2');
    const end = Date.now() + 75000;
    while (Date.now() < end && a.running(app)) {
      const body = await a.activePort(profile);
      const [port, path] = body.trim().split(/\r?\n/);
      if (/^\d+$/.test(port) && /^\/devtools\/browser\/[a-zA-Z0-9-]+$/.test(path)) {
        webview = await chromium.connectOverCDP('ws://127.0.0.1:' + port + path, { timeout: 30000 });
        break;
      }
      await delay(100);
    }
    assert.ok(webview, 'second profile did not open WebView2');
    const [ctx] = webview.contexts();
    const page = ctx.pages()[0] || (await ctx.waitForEvent('page', { timeout: 20000 }));
    page.on('pageerror', (e) => errors.push(e.message));
    await page.locator('#connect').waitFor();
    assert.equal(new URL(page.url()).origin, 'http://wails.localhost');
    await fn(page, app.pid);
  } finally {
    const timer = setTimeout(() => app.kill(), 16000);
    try {
      if (a.running(app)) {
        const stop = spawn(desktop, ['--data', home, '--quit'], {
          env: { ...env, TONGPIN_HOME: home },
          windowsHide: true,
          stdio: 'ignore',
          timeout: 12000,
        });
        assert.equal((await once(stop, 'close'))[0], 0);
      }
      assert.equal((await closed)[0], 0, 'B did not close cleanly');
    } finally {
      clearTimeout(timer);
      await webview?.close().catch(() => {});
    }
  }
}

// Select only this driver's direct children. Deliberately exclude renderer trees,
// which share memory with each other, from these host working-set measurements.
async function resources(pidB) {
  const command = [
    '$ErrorActionPreference="Stop"',
    '$children=Get-CimInstance Win32_Process -Filter "ParentProcessId = ' +
      process.pid +
      '" -Property ProcessId,Name',
    '$s=@($children | Where-Object Name -EQ $env:TP_SERVER_NAME)',
    'if ($s.Count -ne 1) { throw "Expected exactly one pilot server" }',
    '$roles=@{S=$s[0].ProcessId;A=' + a.app.pid + ';B=' + pidB + '}',
    '$data=foreach($role in $roles.Keys) { $p=Get-Process -Id $roles[$role]; [pscustomobject]@{role=$role;workingMiB=[math]::Round($p.WorkingSet64/1MB,1);privateMiB=[math]::Round($p.PrivateMemorySize64/1MB,1);cpuSeconds=[math]::Round($p.TotalProcessorTime.TotalSeconds,3)} }',
    '$data | ConvertTo-Json -Compress',
  ].join(';');
  const { stdout } = await promisify(execFile)('pwsh.exe', ['-NoLogo', '-NoProfile', '-Command', command], {
    windowsHide: true,
    timeout: 45000,
    env: { ...process.env, TP_SERVER_NAME: basename(server) },
  });
  report('host-processes', JSON.parse(stdout));
}

async function converged(pages, texts, previous = []) {
  const ids = await Promise.all(
    pages.map(async (page) => {
      await rows(page)
        .nth(texts.length - 1)
        .waitFor({ state: 'attached' });
      await page.locator('#log .pending-message').waitFor({ state: 'detached' });
      const list = await rows(page).evaluateAll((items) =>
        items.map((item) => ({
          id: item.dataset.key,
          text: item.querySelector('.text')?.innerText.trim().split('\n')[0],
        })),
      );
      assert.deepEqual(list.map((m) => m.text).sort(), [...texts].sort(), 'missing or repeated text');
      const keys = list.map((m) => m.id);
      assert.equal(new Set(keys).size, texts.length);
      assert.deepEqual(keys.slice(0, previous.length), previous, 'history changed');
      return keys;
    }),
  );
  for (const seq of ids) assert.deepEqual(seq, ids[0], 'visible order differs across clients');
  return ids[0];
}

async function post(page, text) {
  await page.fill('#draft', text);
  await page.locator('[data-do=send]:enabled').waitFor({ state: 'attached' });
  await action(page, 'send');
}

async function pilot(b, pidB, edge) {
  const address = new URL(a.origin).host;
  const group = await a.submit(address, '回环拓扑联调');
  await action(b, 'join');
  for (const [key, value] of Object.entries({ address, name: '同事乙', roomId: group }))
    await b.fill('#connect [name=' + key + ']', value);
  await b.click('#connect .go');
  await b.locator('#net[data-online=true],#login-error:not([hidden])').waitFor();
  assert.equal(
    await b.locator('#login-error:not([hidden])').count(),
    0,
    (await b.locator('body').innerText()).slice(0, 300),
  );
  const guest = await edge.newPage();
  guest.on('pageerror', (e) => errors.push(e.message));
  const url = a.origin + '/#room=' + group;
  await guest.goto(url);
  await guest.fill('#connect [name=name]', '访客丙');
  await guest.click('#connect .go');
  await guest.locator('#net[data-online=true],#login-error:not([hidden])').waitFor();
  assert.equal(
    await guest.locator('#login-error:not([hidden])').count(),
    0,
    (await guest.locator('body').innerText()).slice(0, 300),
  );
  console.log('PASS both desktops and Edge online');
  const all = [a.page, b, guest];
  const texts = [];
  let ids = [];
  const times = [];
  // Both WebViews use the same host clock. Capture the timestamps inside each
  // renderer so CDP polling and the test runner do not dominate the latency.
  async function timed(from, to, text) {
    await from.fill('#draft', text);
    await from.locator('[data-do=send]:enabled').waitFor({ state: 'attached' });
    await to.evaluate((label) => {
      window.pilotReceived = 0;
      const observer = new MutationObserver(() => {
        if (
          [...document.querySelectorAll('#log article.msg[data-key] .text')].some(
            (node) => node.textContent === label,
          )
        ) {
          window.pilotReceived = Date.now();
          observer.disconnect();
        }
      });
      observer.observe(document.querySelector('#log'), { childList: true, subtree: true });
    }, text);
    const start = await from.locator('[data-do=send]').evaluate((button) => {
      const now = Date.now();
      button.click();
      return now;
    });
    await rows(to).filter({ hasText: text }).waitFor({ state: 'attached' });
    const end = await to.evaluate(() => window.pilotReceived);
    assert.ok(end >= start, 'missing receive measurement');
    times.push({ text, ms: end - start });
    await from.locator('#log .pending-message').waitFor({ state: 'detached' });
  }
  for (let n = 1; n <= 5; n++) {
    await delay(260);
    const pair = ['A 发言 ' + n, 'B 发言 ' + n];
    texts.push(...pair);
    await Promise.all([timed(a.page, b, pair[0]), timed(b, a.page, pair[1])]);
    ids = await converged(all, texts, ids);
  }
  report('ui-receipt-ms', times);
  const files = [Buffer.from('# A 版\n\n' + 'A'.repeat(256 * 1024)), Buffer.from('# B 版\n\n不同的内容')];
  for (const [i, page] of [a.page, b].entries()) {
    await delay(260);
    await page.setInputFiles('#fileInput', {
      name: '同名接口.md',
      mimeType: 'text/markdown',
      buffer: files[i],
    });
    await page.locator('#fileTray').filter({ hasText: '同名接口.md' }).waitFor({ state: 'attached' });
    texts.push('附件版本 ' + (i + 1));
    await post(page, texts.at(-1));
    ids = await converged(all, texts, ids);
  }
  const versionIds = ids.slice(-2);
  async function downloads() {
    const fileIds = [];
    for (const [i, id] of versionIds.entries()) {
      const button = guest.locator('#log article[data-key="' + id + '"] [data-download]');
      fileIds.push(await button.getAttribute('data-download'));
      const [download] = await Promise.all([guest.waitForEvent('download'), button.click()]);
      assert.equal(download.suggestedFilename(), '同名接口.md');
      assert.ok((await readFile(await download.path())).equals(files[i]), 'wrong version bytes');
    }
    assert.notEqual(fileIds[0], fileIds[1]);
    return fileIds;
  }
  const versions = await downloads();
  await resources(pidB);
  console.log('PASS concurrent delivery and distinct same-name attachments');
  await guest.context().setOffline(true);
  // Navigating away drops even an already-open WebSocket. The same tab keeps
  // the browser identity in sessionStorage while the service stays online.
  await guest.goto('about:blank');
  texts.push('访客离线期间');
  await post(b, texts.at(-1));
  ids = await converged([a.page, b], texts, ids);
  await guest.context().setOffline(false);
  await guest.goto(url);
  await net(guest, true);
  ids = await converged(all, texts, ids);
  texts.push('访客恢复后确认');
  await post(guest, texts.at(-1));
  ids = await converged(all, texts, ids);
  await a.quit();
  await delay(260);
  texts.push('群主退出后仍可发言');
  await post(b, texts.at(-1));
  ids = await converged([b, guest], texts, ids);
  console.log('PASS guest rejoin and B continues after A exits');
  return { b, guest, texts, ids, downloads, versions };
}

await a.desktopTest('desktop-pilot', async ({ root, env }) => {
  const first = await a.start();
  await a.launch({ requireFocus: false });
  await quiet(a.page);
  await withSecond(root, env, async (b, pidB) => {
    await quiet(b);
    const edge = await chromium.launch({
      headless: true,
      ...(process.env.CHROMIUM_PATH ? { executablePath: process.env.CHROMIUM_PATH } : { channel: 'msedge' }),
      args: ['--no-proxy-server', '--disable-background-networking'],
    });
    try {
      report('runtime', { os: release(), edge: edge.version(), node: process.version });
      const { guest, texts, ids, downloads, versions } = await pilot(b, pidB, edge);
      const port = new URL(a.origin).port;
      await a.stopServer();
      await Promise.all([net(b, false), net(guest, false)]);
      const start = performance.now();
      assert.deepEqual(await a.start(port), first, 'service identity changed');
      await Promise.all([net(b, true), net(guest, true)]);
      await converged([b, guest], texts, ids);
      report('restart-to-convergence-ms', Math.round(performance.now() - start));
      assert.deepEqual(await downloads(), versions);
      texts.push('服务端恢复后发送');
      await post(guest, texts.at(-1));
      const finalIds = await converged([b, guest], texts, ids);
      await a.launch({ requireFocus: false });
      await a.net(true);
      await converged([a.page, b, guest], texts, finalIds);
      await a.quit();
      assert.deepEqual(errors, []);
      report('PASS service restart, attachment bytes, owner recovery', { messages: finalIds.length });
    } finally {
      await edge.close();
    }
  });
});
