// Use the release CLI to call an isolated, real Wails process and a loopback
// group server. The only simulated program is the ACP adapter, used to create assistant sessions.
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { readFile, rm, stat, truncate, writeFile } from 'node:fs/promises';
import { dirname, join, resolve } from 'node:path';
import { promisify } from 'node:util';
import { bind, bot, history, holdQuestion, mock, rename, waitFor } from './fixtures/assistant.mjs';
import * as d from './fixtures/desktop.mjs';

const run = promisify(execFile);
const desktop = resolve(process.env.TONGPIN_GO_DESKTOP || 'out/tp-go/tongpin-smoke.exe');
const cli = resolve(process.env.TONGPIN_COMMAND || join(dirname(desktop), 'tongpin-desktop.exe'));
const posts = async (group) => (await history(group.client)).filter((m) => m.role === 'bot');

await d.desktopTest('desktop-share', async (fixture) => {
  const [a, b] = await mock(fixture);
  const home = fixture.env.TONGPIN_HOME;
  const skill = join(home, '.agents/skills/tongpin-send/SKILL.md');
  const info = await d.start();
  await d.launch({ requireFocus: false });
  await d.click('silent');
  const invoke = async (s, ...args) => {
    const env = {
      ...fixture.env,
      CODEX_THREAD_ID: s.branch,
      TONGPIN_HOME: '',
      LOCALAPPDATA: join(fixture.root, '重定向'),
    };
    try {
      const { stdout } = await run(cli, ['--data', home, ...args], {
        env,
        cwd: s.cwd,
        windowsHide: true,
        timeout: 180000,
      });
      assert.ok(!stdout.includes(s.branch) && !stdout.includes(fixture.root));
      return JSON.parse(stdout);
    } catch (e) {
      if (!e.stderr) throw e;
      assert.ok(!e.stderr.includes(s.branch) && !e.stderr.includes(fixture.root));
      throw Error(e.stderr.trim());
    }
  };
  const list = (s) => invoke(s, '--tongpin-list');
  await assert.rejects(list(a), /未绑定/);
  for (const s of [a, b]) {
    if (s === b) await d.click('addRoom');
    s.id = await d.submit(info.address, s.bot + '项目');
    s.client = (await d.joinPeer(s.id)).client;
    await bind(s);
    const result = await list(s);
    assert.equal(result.self, s.bot);
    assert.equal(result.room, s.bot + '项目');
    assert.ok(result.assistants.some((t) => t.name === s.bot));
    s.scope = result.scope;
    if (s === a) s.task = (await invoke(a, '--tongpin-plan', '--scope', a.scope)).task;
  }
  assert.ok(
    (await waitFor('per-profile instructions', () => readFile(skill, 'utf8').catch(() => null))).includes(
      '--tongpin-plan',
    ),
  );
  await assert.rejects(list({ ...a, branch: a.source }), /未绑定/);
  await assert.rejects(list({ ...a, cwd: b.cwd }), /原工作目录/);
  const send = (s, ...args) => invoke(s, '--tongpin-send', '--scope', s.scope, ...args);
  const plan = async (s) => (await invoke(s, '--tongpin-plan', '--scope', s.scope)).task;
  const finish = (s, id, ...args) => invoke(s, '--tongpin-send', '--task', id, ...args);
  await assert.rejects(finish(b, a.task, '--text', '禁止转发'), /已结束|变更/);
  const file = join(fixture.root, '项目外 报告.pdf');
  const data = Buffer.alloc(262145, 60);
  await writeFile(file, data);
  await writeFile(join(a.cwd, '说明.txt'), '纯附件');
  assert.ok((await finish(a, a.task, '--file', file, '--file', '说明.txt')).sent);
  await assert.rejects(finish(a, a.task, '--text', '禁止重复'), /已结束/);
  const [report] = await posts(a);
  assert.equal(report.text, '');
  assert.equal(report.from, a.bot);
  assert.equal(report.replyTo, '');
  assert.deepEqual(
    report.files.map((f) => f.name),
    ['项目外 报告.pdf', '说明.txt'],
  );
  assert.deepEqual(
    Buffer.concat(
      await Promise.all(
        [0, 1].map(async (index) =>
          Buffer.from((await a.client.call('fileGet', { id: report.files[0].id, index })).data, 'base64url'),
        ),
      ),
    ),
    data,
  );
  assert.deepEqual(await readFile(file), data);
  assert.equal((await posts(b)).length, 0);
  console.log(
    'PASS current sidebar B, original A receives exactly one two-file post, no paths or cross-room retargeting',
  );

  const failed = await plan(b);
  await assert.rejects(finish(b, failed, '--failure', '错误', '--file', file), /简短原因/);
  await finish(b, failed, '--failure', '模拟构建失败');
  const cancelled = await plan(b);
  assert.ok((await invoke(b, '--tongpin-cancel', '--task', cancelled)).cancelled);
  await assert.rejects(finish(b, cancelled, '--text', '已撤销'), /已结束/);
  const missing = await plan(b);
  await assert.rejects(finish(b, missing, '--file', '不存在.txt'), /附件不存在/);
  await assert.rejects(finish(b, missing, '--failure', '不能补发'), /已结束/);
  await assert.rejects(send(b, '--file', join(home, 'assistant-instance.dat')), /用户数据/);
  await assert.rejects(send(b, '--file', file, '--text', '不能单发', '--to', '不存在'), /没有匹配/);
  const old = await plan(b);
  await rename(b, '改名助手');
  await assert.rejects(send(b, '--text', '旧绑定'), /已变更/);
  await assert.rejects(finish(b, old, '--text', '重绑后'), /已结束/);
  b.scope = (await list(b)).scope;
  await send(b, '--text', '当前助手独立进展');
  const task = await plan(b);
  await holdQuestion(b, 1);
  await assert.rejects(finish(b, task, '--text', '不可与自动回答重复发帖'), /正在处理/);
  await rm(join(b.dir, 'hold'));
  await waitFor('automatic answer', async () => (await posts(b)).length === 3);
  await assert.rejects(finish(b, task, '--text', '空闲后也不补发'), /已结束/);
  assert.deepEqual(
    (await posts(b)).map((x) => x.text),
    ['任务失败：模拟构建失败', '当前助手独立进展', b.reply + ' #1'],
  );
  await d.screenshot('tasks');
  console.log(
    'PASS failure sends only reason; cancel, invalid attachment, rebind and busy consume the plan, 1 automatic reply',
  );
  if (process.argv.includes('--limits')) {
    const names = [];
    for (let i = 0; i < 6; i++) {
      names.push('测试-' + i + '.bin');
      await writeFile(join(a.cwd, names[i]), 'a');
    }
    await truncate(join(a.cwd, names[0]), 50 * 1024 * 1024 - 5);
    const args = names.flatMap((name) => ['--file', name]);
    await assert.rejects(send(a, ...args, '--file', '说明.txt'), /6 个/);
    await send(a, ...args);
    const last = (await posts(a)).at(-1);
    assert.equal(last.files.length, 6);
    assert.equal(
      last.files.reduce((sum, file) => sum + file.size, 0),
      50 * 1024 * 1024,
    );
    await truncate(join(a.cwd, names[0]), 50 * 1024 * 1024 - 4);
    await assert.rejects(send(a, ...args), /50 MiB/);
    assert.equal((await posts(a)).length, 2);
    console.log('PASS six files / 50 MiB accepted; seventh file and limit + 1 byte rejected atomically');
  }
  // Keep the local turn active across both attachment uploads.
  const { studio } = await d.assistantWindow();
  await studio.locator('.studio-choice').filter({ hasText: b.bot }).click();
  await rm(join(b.dir, 'waiting'), { force: true });
  await writeFile(join(b.dir, 'hold'), '');
  await studio.fill('#local-input', '本机私有输入');
  await studio.locator('#local-input').press('Enter');
  await waitFor('local turn held', () => stat(join(b.dir, 'waiting')).catch(() => false));
  const before = (await posts(a)).length;
  try {
    assert.equal((await list(b)).assistants.find((m) => m.name === b.bot).busy, false);
    await writeFile(join(b.cwd, '更新说明.md'), '测试说明');
    const result = await send(b, '--text', '本机任务进展', '--file', file, '--file', '更新说明.md');
    assert.equal(result.sent, true);
    const messages = await posts(b);
    assert.equal(messages.length, 4);
    const item = messages.at(-1);
    assert.equal(item.id, result.id);
    assert.equal(item.text, '本机任务进展');
    assert.equal(item.replyTo, '');
    assert.deepEqual(item.files.map((f) => f.name), ['项目外 报告.pdf', '更新说明.md']);
    for (const [i, bytes] of [data, Buffer.from('测试说明')].entries()) {
      const blocks = [];
      for (let index = 0; index * 262144 < bytes.length; index++) {
        const block = await b.client.call('fileGet', { id: item.files[i].id, index });
        blocks.push(Buffer.from(block.data, 'base64url'));
      }
      assert.deepEqual(Buffer.concat(blocks), bytes);
    }
  } finally {
    await rm(join(b.dir, 'hold'));
  }
  await studio.locator('.assistant-line').filter({ hasText: b.reply + ' #2' }).waitFor();
  assert.equal((await posts(b)).length, 4);
  assert.equal((await posts(a)).length, before);
  console.log('PASS local turn shared exactly one post, both files downloaded, private result stayed local');
  const prior = await plan(a);
  await d.quit();
  await assert.rejects(stat(skill), { code: 'ENOENT' });
  await assert.rejects(list(a), /未找到本机/);
  await d.launch({ requireFocus: false });
  await bot(a, true);
  await bot(b, true);
  await assert.rejects(finish(a, prior, '--text', '重启后不得补发'), /已结束/);
  await assert.rejects(send(a, '--text', '旧范围'), /变更/);
  assert.notEqual((await list(a)).scope, a.scope);
  await d.quit();
  console.log(
    'PASS shutdown removed command record and generated instructions; old scope and task rejected after restart',
  );
});
