// Opt-in integration test. The test driver plays a second App Server client.
// Only the Wails build binds the project, processes mentions and posts replies.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { mkdir, realpath } from 'node:fs/promises';
import { isAbsolute, join } from 'node:path';
import { createInterface } from 'node:readline';
import { setTimeout as delay } from 'node:timers/promises';

const exe = process.env.TONGPIN_LIVE_CODEX;
if (!exe || !isAbsolute(exe)) throw Error('Only run with TONGPIN_LIVE_CODEX set to a trusted Codex CLI');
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

async function withWriter(cwd, fn) {
  const child = spawn(exe, ['app-server', '--stdio'], {
    cwd,
    windowsHide: true,
    stdio: ['pipe', 'pipe', 'ignore'],
  });
  const closed = once(child, 'close');
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
  let id = 0;
  const send = (data) => child.stdin.write(JSON.stringify(data) + '\n');
  async function call(method, params) {
    const timer = setTimeout(() => child.kill(), 60000);
    try {
      send({ id: ++id, method, params });
      for (;;) {
        const { value, done } = await lines.next();
        assert.ok(!done, 'closed during ' + method);
        const frame = JSON.parse(value);
        if (frame.method) {
          if (frame.id != null)
            send({ id: frame.id, error: { code: -32601, message: 'No interactive approvals' } });
          continue;
        }
        assert.equal(frame.id, id);
        if (frame.error) {
          const error = Error(method + ' failed (' + frame.error.code + ')');
          error.externalWriter =
            frame.error.code === -32600 &&
            frame.error.message === 'thread ' + params.threadId + ' already has an active writer';
          throw error;
        }
        return frame.result;
      }
    } finally {
      clearTimeout(timer);
    }
  }
  try {
    await call('initialize', {
      clientInfo: { name: 'tongpin_test', title: '同频联调', version: '1.0' },
      capabilities: { experimentalApi: true },
    });
    send({ method: 'initialized' });
    return await fn(call);
  } finally {
    child.stdin.end();
    const timer = setTimeout(() => child.kill(), 4000);
    try {
      await closed;
    } finally {
      clearTimeout(timer);
    }
  }
}

const input = (text) => [{ type: 'text', text, text_elements: [] }];
const history = async (call, threadId) =>
  (
    await call('thread/turns/list', {
      threadId,
      limit: 32,
      sortDirection: 'desc',
      itemsView: 'full',
      deferImages: true,
    })
  ).data;
const entries = (turn) => turn.items.filter((i) => i.type === 'userMessage');
const body = (turn) =>
  entries(turn)
    .flatMap((i) => i.content.map((c) => c.text))
    .join('\n');
const isGroupTurn = (turn) => body(turn).startsWith('[群聊]');
const done = (turn) => turn?.status === 'completed';
async function privateTurn(call, threadId, text, expected) {
  const { turn } = await call('turn/start', {
    threadId,
    input: input(text),
    clientUserMessageId: randomUUID(),
  });
  await waitFor('private turn', async () => {
    const current = (await history(call, threadId)).find((t) => t.id === turn.id);
    if (!done(current)) return false;
    assert.ok(
      current.items.some((i) => i.phase === 'final_answer' && i.text.trim() === expected),
      'private turn response',
    );
    return true;
  });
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
  const created = new Set();
  const name = '联调助手';
  const marker = 'LAN' + randomUUID().slice(0, 6).toUpperCase();
  try {
    await withWriter(cwd, async (call) => {
      const { thread } = await call('thread/start', { cwd, ephemeral: false });
      const source = thread.id;
      assert.equal(await realpath(thread.cwd), cwd);
      created.add(source);
      await call('thread/name/set', { threadId: source, name: '同频联调 · 合成原会话' });
      await privateTurn(
        call,
        source,
        '隔离测试项目。只回复 SEEDOK，禁止调用工具。',
        'SEEDOK',
      );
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
      assert.ok(branch && branch !== source);
      const check = await call('thread/read', { threadId: branch, includeTurns: false });
      assert.equal(check.thread.id, branch);
      assert.equal(await realpath(check.thread.cwd), cwd);
      created.add(branch);
      console.log('PASS Wails created a separate group tool session');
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
      if (process.argv.includes('--desktop')) {
        console.log('OPEN_TEST_BRANCH ' + branch);
        const ready = await waitFor(
          'Desktop test writer',
          async () => {
            await messages();
            return (await history(call, branch)).some((t) => done(t) && body(t).includes('DESK6OK'));
          },
          300000,
        ).catch(() => false);
        if (ready) {
          const sent = await ask('请只回复 DESKQUEUEOK');
          await waitFor('Desktop writer route', async () => (await assistant()).mode === 'queue');
          await replied(sent, 'DESKQUEUEOK');
          assert.equal((await messages()).filter((m) => m.role === 'bot').length, 1);
          const userTurns = await history(call, branch);
          const groupTasks = userTurns.filter(isGroupTurn);
          assert.equal(groupTasks.length, 1);
          assert.ok(done(groupTasks[0]) && groupTasks[0].id);
          assert.equal(entries(groupTasks[0]).length, 1);
          assert.ok(entries(groupTasks[0])[0].clientId);
          console.log('PASS desktop writer and one queued reply');
          await quit();
          return;
        }
        await quit();
        throw Error('Desktop writer was not confirmed within the test window');
      }
      const one = await ask('请只回复 ' + marker);
      await delay(300);
      const two = await ask('请只回复 SECONDOK');
      await privateTurn(call, source, '只回复 PRIVATEOK，禁止调用工具。', 'PRIVATEOK');
      await replied(one, marker);
      await replied(two, 'SECONDOK');
      assert.equal((await history(call, source)).filter(isGroupTurn).length, 0);
      console.log('PASS two consecutive mentions and a simultaneous private turn on source');
      await waitFor('idle branch', async () => (await assistant()).state === 'idle');
      const before = await history(call, branch);
      const groupTurns = (turns) => turns.filter(isGroupTurn);
      assert.equal(groupTurns(before).length, 2);
      await call('thread/resume', { threadId: branch, excludeTurns: true });
      const third = await ask('请只回复 QUEUEOK');
      await waitFor('external writer route', async () => (await assistant()).mode === 'queue');
      await replied(third, 'QUEUEOK');
      await delay(300);
      const interjected = await ask('请简要续写一段约三百字的小故事，用于中途校验');
      const active = await waitFor('queued turn accepted', async () =>
        groupTurns(await history(call, branch)).find(
          (t) => t.status === 'inProgress' && body(t).includes('中途校验'),
        ),
      );
      await call('turn/steer', {
        threadId: branch,
        expectedTurnId: active.id,
        input: input('只回复 STEERPRIVATE，不调用工具。'),
      });
      await waitFor('interjection intercepted', async () => (await assistant()).state === 'error');
      await waitFor('interjected turn finished', async () =>
        done((await history(call, branch)).find((t) => t.id === active.id)),
      );
      assert.equal((await messages()).filter((m) => m.replyTo === interjected.id).length, 0);
      console.log('PASS queueing and zero posts for an interjected turn');
      await quit();
      await post(client, '@' + name + ' 离线时的点名不应补答');
      await launch({ requireFocus });
      await open(room);
      await waitFor('restored', async () => (await assistant()).enabled);
      assert.equal((await binding()).thread, branch);
      const fourth = await ask('请只回复 RESTARTOK');
      await replied(fourth, 'RESTARTOK');
      const all = await messages();
      const turns = groupTurns(await history(call, branch));
      assert.equal(turns.length, 5);
      assert.equal(new Set(turns.map((t) => entries(t)[0].clientId)).size, 5);
      assert.equal(all.filter((m) => m.role === 'bot').length, 4);
      assert.ok(!all.some((m) => m.text.includes('PRIVATE')));
      assert.equal((await history(call, source)).length, 2);
      await quit();
      console.log('PASS Wails restart on same branch, 5 inputs, 4 replies, 0 duplicates or private posts');
    });
  } finally {
    if (created.size)
      await withWriter(cwd, async (call) => {
        for (const threadId of created) {
          let warned = false;
          await waitFor(
            'test thread release',
            async () => {
              const { thread } = await call('thread/read', { threadId, includeTurns: false });
              assert.equal(thread.id, threadId);
              assert.equal(await realpath(thread.cwd), cwd);
              if (/(?:^|[\\/])archived_sessions[\\/]/i.test(thread.path || '')) return true;
              try {
                await call('thread/archive', { threadId });
                return true;
              } catch (error) {
                if (!error.externalWriter || !process.argv.includes('--desktop')) throw error;
                if (!warned) console.log('请在 Codex Desktop 归档联调测试分支，等待窗口释放。');
                warned = true;
                await delay(4500);
                return false;
              }
            },
            300000,
          );
        }
        console.log('Archived synthetic test threads', created.size);
      });
  }
});
