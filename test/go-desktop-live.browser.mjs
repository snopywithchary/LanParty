// Opt-in real account smoke test. Creates a new test session and consumes model quota.
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { mkdir, realpath } from 'node:fs/promises';
import { isAbsolute, join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';

const exe = process.env.TONGPIN_LIVE_ACP;
if (!exe || !isAbsolute(exe)) throw Error('Only run with TONGPIN_LIVE_ACP set to a trusted ACP adapter');
const desktop = await import('./fixtures/desktop.mjs');
const { desktopTest, start, launch, quit, open, submit, click, joinPeer, post } = desktop;
const requireFocus = !process.argv.includes('--background');

async function waitFor(label, test, ms = 150000) {
  const end = Date.now() + ms;
  do {
    const value = await test();
    if (value) return value;
    await delay(400);
  } while (Date.now() < end);
  throw Error('Timed out: ' + label);
}

async function command(op, key = '', data = {}) {
  return desktop.page.evaluate(
    async ([op, key, data]) => {
      const { Call } = await import('/wails/runtime.js');
      const response = await Call.ByName(
        'tongpin.local/lan/internal/desktop.Bridge.Execute',
        op,
        key,
        JSON.stringify(data),
      );
      if (response.code) throw Error(response.message);
      return response.value;
    },
    [op, key, data],
  );
}

await desktopTest('desktop-live', async ({ root, env }) => {
  const dir = join(root, '临时联调项目');
  await mkdir(dir);
  const cwd = await realpath(dir);
  env.TONGPIN_TEST_CLI = exe;
  const name = '联调助手';
  const marker = 'LAN' + randomUUID().slice(0, 6).toUpperCase();
  try {
    const info = await start();
    await launch({ requireFocus });
    await click('silent');
    const room = await submit(info.address, '隔离联调');
    const { client } = await joinPeer(room);
    const status = async () => (await command('state')).active;
    const page = desktop.page;
    page.setDefaultTimeout(80000);
    const { studio, key } = await desktop.assistantWindow();
    await studio.locator('[data-group="' + key + '"] .group-title [data-do=new]').click();
    const form = studio.locator('#binding');
    await studio.locator('#cli-status[data-state=ready]').waitFor({ timeout: 80000 });
    await form.locator('[name=name]').fill(name);
    assert.equal(await form.locator('[name=sessionMode]').inputValue(), 'new');
    assert.equal(await form.locator('#copy-session').isVisible(), false);
    await form.locator('[name=root]').fill(cwd);
    assert.equal(await form.locator('[name=enabled]').isChecked(), true);
    await form.locator('button.primary').click();
    await form.waitFor({ state: 'hidden' });
    const assistantId = (await status()).assistants.find((item) => item.name === name)?.assistantId;
    assert.ok(assistantId);
    const assistant = async () =>
      (await status()).assistants.find((item) => item.assistantId === assistantId);
    const binding = async () => command('assistant.binding', key, { assistantId });
    const config = await binding();
    assert.equal(config.groupTools, true);
    assert.equal(config.sessionMode, 'managed');
    const branch = config.thread;
    assert.ok(branch);
    const messages = async () => (await client.call('poll', { since: '0' })).messages;
    const ask = (question) => post(client, '@' + name + ' ' + question + '。不要调用工具，结果只写一行。');
    const replied = async (sent, answer) => {
      const msg = await waitFor('reply ' + answer, async () => {
        const result = (await messages()).find((m) => m.role === 'bot' && m.replyTo === sent.id);
        if (result) return result;
        const s = await assistant();
        if (s.state === 'error') throw Error(s.detail);
      });
      assert.equal(msg.requestId, 'wake-' + config.assistantId + '-' + sent.id);
      assert.equal(msg.from, name);
      assert.ok(msg.text.trim() === answer, 'unexpected model answer for ' + answer);
    };
    const one = await ask('请只回复 ' + marker);
    await delay(300);
    const two = await ask('请只回复 SECONDOK');
    await replied(one, marker);
    await replied(two, 'SECONDOK');
    await quit();
    await post(client, '@' + name + ' 离线时的点名不应补答');
    await launch({ requireFocus });
    await open(room);
    await waitFor('restored', async () => (await assistant()).enabled);
    assert.equal((await binding()).thread, branch);
    const fourth = await ask('请只回复 RESTARTOK');
    await replied(fourth, 'RESTARTOK');

    const posts = (await messages()).filter((m) => m.role === 'bot');
    assert.equal(posts.length, 3);
    console.log('PASS ACP delivery, original reply targets, restart and no offline replay');
  } finally {
    await quit();
  }
});
