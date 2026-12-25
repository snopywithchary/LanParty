// A disposable, offline App Server process. This fixture never reads the user's Codex profile.
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { mkdir, readFile, rm, stat, writeFile } from 'node:fs/promises';
import { dirname, join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { assistantWindow, open } from './desktop.mjs';

async function mock({ root, env }, replies = []) {
  const app = resolve(process.env.TONGPIN_GO_DESKTOP || 'out/tp-go/tongpin-smoke.exe');
  assert.ok((await readFile(app)).includes('TONGPIN_TEST_CLI'), 'desktop_smoke must pin TONGPIN_TEST_CLI');
  const binary = await readFile(join(dirname(app), 'fakecli', 'codex.exe'));
  const tag = 'TongpinSmokeFixture-v1';
  assert.ok(binary.includes(tag), 'build ./test/fixtures/fakecli first');
  const dir = join(root, '模拟 CLI');
  env.CODEX_HOME = join(root, '临时 Codex');
  env.TONGPIN_TEST_CLI = join(dir, 'codex.exe');
  await mkdir(env.CODEX_HOME);
  await mkdir(dir);
  await writeFile(env.TONGPIN_TEST_CLI, binary);
  const sessions = ['联调', '验收'].map((name, i) => ({
    source: randomUUID(), // Unbound ID for the private-share rejection test.
    branch: randomUUID(),
    cwd: join(root, name + '项目'),
    reply: replies[i] || name + '模拟答复',
  }));
  for (const { cwd } of sessions) await mkdir(cwd);
  await writeFile(join(dir, 'fixture.json'), JSON.stringify({ tag, sessions }));
  return sessions.map((s, i) => ({
    ...s,
    exe: env.TONGPIN_TEST_CLI,
    dir: join(dir, 'branch-' + i),
    bot: ['接口助手', '验收助手'][i],
  }));
}

async function waitFor(label, check) {
  const end = Date.now() + 40000;
  do {
    const result = await check();
    if (result) return result;
    await delay(250);
  } while (Date.now() < end);
  assert.fail('timed out: ' + label);
}

const history = async (peer) => (await peer.call('poll', { since: '0' })).messages;
const turns = async (s) => JSON.parse(await readFile(join(s.dir, 'turns.json'), 'utf8'));
const bot = (s, enabled) =>
  waitFor(s.bot + ' registration ' + enabled, async () => {
    const { members } = await s.client.call('poll', { since: '0' });
    return members.some((m) => m.name === s.bot && m.role === 'bot') === enabled;
  });

// Detect, list and check have a 60 s controller deadline. Activation gets 90 s.
// Allow the WebView to report a terminal result, including explicit failures.
const inspectTimeout = 65000;

async function detectedCLI(form, exe) {
  const status = form.locator('#cli-status[data-state=ready], #cli-status[data-state=error]');
  const result = await status.innerText({ timeout: inspectTimeout });
  assert.equal(await status.getAttribute('data-state'), 'ready', result);
  assert.ok(result.toLowerCase().includes(exe.toLowerCase()), 'CLI not pinned to test executable: ' + result);
}

async function bindingAction(form, selector, timeout = inspectTimeout) {
  await form.locator(selector).click();
  await form.page().locator('#binding[data-busy]').waitFor({ state: 'hidden', timeout });
  if (await form.isVisible()) {
    const error = await form.locator('#bind-error').textContent();
    assert.equal(error, '', selector + ' ' + error);
  }
}

async function bind(s, allowed, show = assistantWindow) {
  const { studio: page, key } = await show();
  await page.locator('[data-group="' + key + '"] .group-title [data-do=new]').click();
  const form = page.locator('#binding');
  await form.waitFor();
  await detectedCLI(form, s.exe);
  await form.locator('[name=name]').fill(s.bot);
  await form.locator('[name=project]').fill(s.bot + '项目');
  await form.locator('[name=responsibility]').fill('核对群里提交的测试请求');
  assert.equal(await form.locator('[name=sessionMode]').inputValue(), 'new');
  assert.equal(await form.locator('#copy-session').isVisible(), false);
  assert.match(await form.locator('#source-tip').innerText(), /新建独立会话.*附件工具/);
  await form.locator('[name=root]').fill(s.cwd);
  assert.equal(await form.locator('[name=remember]').count(), 0);
  assert.equal(await form.locator('[name=enabled]').isChecked(), true);
  if (allowed) {
    await form.locator('[name=allMembers]').uncheck();
    const choices = await form.locator('[name=allowed]').all();
    assert.ok(choices.length >= 2);
    for (const choice of choices) await choice.setChecked((await choice.inputValue()) === allowed);
  }
  const slow = join(dirname(s.exe), 'slow-session-check');
  if (s.slowCheck) await writeFile(slow, '', { flag: 'wx' });
  const started = performance.now();
  await bindingAction(form, '[data-do=probe]');
  assert(await form.locator('#bind-good').isVisible(), 'missing connection result');
  assert.equal(await form.locator('#bind-good').innerText(), '已连通 App Server，项目目录可用。未投递消息。');
  if (s.slowCheck) {
    const elapsed = performance.now() - started;
    await rm(slow);
    assert(elapsed > 20000, 'both mock CLI commands must complete after the normal click deadline');
    console.log('PASS connection probe returned without a turn after ' + Math.round(elapsed) + ' ms');
  }
  if (s.copy) {
    await form.locator('[name=sessionMode]').selectOption('copy');
    await bindingAction(form, '[data-do=threads]');
    const list = form.locator('#source-list');
    assert.equal(await list.locator('option').count(), 2);
    assert.doesNotMatch(await list.innerText(), /不应展示/);
    await list.selectOption(s.source);
    await bindingAction(form, '[data-do=preview]');
    const preview = form.locator('#copy-pairs');
    assert.match(await preview.innerText(), /复制 <示例>/);
    assert.doesNotMatch(await preview.innerText(), /隐藏命令/);
    await form.locator('#copy-confirm').check();
    await preview.locator('input').last().uncheck();
    assert.equal(await form.locator('#copy-confirm').isChecked(), false);
    await form.locator('button.primary').click();
    await form.locator('#bind-error').filter({ hasText: '确认' }).waitFor();
    await form.locator('#copy-confirm').check();
  }
  await assert.rejects(stat(s.dir), { code: 'ENOENT' });
  await bindingAction(form, 'button.primary', 95000);
  await form.waitFor({ state: 'hidden' });
  await bot(s, true);
  assert.ok((await stat(s.dir)).isDirectory());
  if (s.copy) {
    assert.deepEqual(JSON.parse(await readFile(join(s.dir, 'import.json'), 'utf8')), [
      {
        type: 'message',
        role: 'user',
        content: [{ type: 'input_text', text: '复制 <示例>' }],
      },
      {
        type: 'message',
        role: 'assistant',
        content: [{ type: 'output_text', text: '已确认的答复' }],
      },
    ]);
    console.log('PASS copied only the reviewed pair into an independent seven-tool session');
  }
  await assert.rejects(stat(join(s.dir, 'turns.json')), { code: 'ENOENT' });
}

async function rename(s, name) {
  await open(s.id);
  const { studio: page, key } = await assistantWindow();
  await page
    .locator('[data-group="' + key + '"] .studio-choice')
    .filter({ hasText: s.bot })
    .click();
  await page.locator('.studio-head').filter({ hasText: s.bot }).locator('[data-do=settings]').click();
  const form = page.locator('#binding');
  await form.waitFor();
  await detectedCLI(form, s.exe);
  assert.equal(await form.locator('[name=sessionMode]').inputValue(), '');
  assert.equal(await form.locator('[name=thread]').inputValue(), '');
  assert.equal(await form.locator('[name=root]').inputValue(), s.cwd);
  assert.match(await form.locator('#source-tip').innerText(), /已启用群历史查询和附件工具/);
  await form.locator('[name=name]').fill(name);
  await bindingAction(form, 'button.primary', 25000);
  await form.waitFor({ state: 'hidden' });
  await bot(s, false);
  s.bot = name;
  await bot(s, true);
}

async function question(s, n) {
  const question = {
    text: '@' + s.bot + ' 核对本次联调 ' + n,
    requestId: randomUUID(),
  };
  const sent = await s.client.call('send', question);
  assert.equal((await s.client.call('send', question)).id, sent.id);
  return sent;
}

async function holdQuestion(s, n) {
  await rm(join(s.dir, 'waiting'), { force: true });
  await writeFile(join(s.dir, 'hold'), '');
  const sent = await question(s, n);
  await waitFor('completed turn held before publishing', () =>
    stat(join(s.dir, 'waiting')).catch(() => false),
  );
  assert.equal((await turns(s)).at(-1).status, 'completed');
  return sent;
}

export { mock, waitFor, history, turns, bot, bind, rename, question, holdQuestion };
