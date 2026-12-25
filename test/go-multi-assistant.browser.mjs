// Two independent assistants owned by one real Wails instance, two group
// identities, a local SQLite database and disposable interactive App Servers.
import assert from 'node:assert/strict';
import { readFile, writeFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import * as desktop from './fixtures/desktop.mjs';
import { bind, bot, history, mock, turns, waitFor } from './fixtures/assistant.mjs';
const { desktopTest, launch, submit, start, joinPeer, click, post, assistantWindow, quit } = desktop;
await desktopTest('multi-assistant', async (fixture) => {
  const [a, b] = await mock(fixture);
  const info = await start();
  await launch({ requireFocus: false });
  await click('silent');
  const room = await submit(info.address, '联合测试');
  const { client } = await joinPeer(room);
  for (const s of [a, b]) {
    s.id = room;
    s.client = client;
    await bind(s);
    if (s === a) {
      const rejected = await desktop.page.evaluate(async () => {
        const { Call } = await import('/wails/runtime.js');
        const invoke = (op, key, data) =>
          Call.ByName('tongpin.local/lan/internal/desktop.Bridge.Execute', op, key, JSON.stringify(data));
        const { active } = (await invoke('state', '', {})).value;
        const results = [];
        for (const [op, data] of [
          ['binding', {}],
          ['assistant.binding', {}],
          ['assistant.delete', { assistantId: null }],
        ]) {
          results.push((await invoke(op, active.key, data)).code);
        }
        return results;
      });
      assert.ok(rejected.every(Boolean), 'an omitted assistant ID must never select the only binding');
    }
  }
  const people = (await client.call('poll', { since: '0' })).members.filter((m) => m.role === 'bot');
  assert.equal(people.length, 2);
  assert.equal(new Set(people.map((m) => m.uid)).size, 2);
  const { studio } = await assistantWindow();
  const choose = async (s) => {
    await studio.locator('.studio-choice').filter({ hasText: s.bot }).click();
    await studio.locator('.identity strong').filter({ hasText: s.bot }).waitFor();
  };
  // Only the second binding is paused by a local account error.
  await choose(b);
  await writeFile(join(b.dir, 'quota'), '');
  await studio.fill('#local-input', '第二助手单独出现异常');
  await studio.locator('#local-input').press('Enter');
  await studio.locator('[data-do=resume]').waitFor();
  const notice = desktop.page.locator('#notice');
  await notice.filter({ hasText: b.bot }).waitFor();
  assert.ok(!(await notice.innerText()).includes(a.bot));
  assert.doesNotMatch(await notice.innerText(), /synthetic-private-account/);
  await desktop.page.locator('#wake small').filter({ hasText: '1 个异常' }).waitFor();
  const deferred = studio.locator('[data-item]').filter({ hasText: '第二助手单独出现异常' });
  await deferred.locator('[data-do=cancel]').click();
  await deferred.waitFor({ state: 'detached' });
  await rm(join(b.dir, 'quota'));
  await studio.click('[data-do=resume]');
  await studio.locator('[data-do=pause]').waitFor();
  console.log('PASS mandatory assistant ID and group notice for a fault on the second assistant');
  await choose(a);
  await writeFile(join(a.dir, 'interactive'), '');
  const q = await post(client, '@' + a.bot + ' @' + b.bot + ' 一起核对任务');
  const posted = async (s, msg) =>
    (await history(client)).filter((m) => m.from === s.bot && m.replyTo === msg.id);
  await waitFor('sibling completes during approval', async () => (await posted(b, q)).length === 1);
  const approval = studio.locator('[data-prompt]').filter({ hasText: '模拟读取项目文件' });
  await approval.waitFor();
  await studio.locator('.delta').filter({ hasText: '另一助手可继续' }).waitFor();
  assert.equal((await posted(a, q)).length, 0);
  await desktop.screenshot('approval', studio);
  const input = studio.locator('#local-input');
  await input.fill('补充要求，仅输出一行');
  await input.press('Control+Enter');
  await waitFor('steer written to same turn', async () => (await turns(a))[0].items.length === 3);
  await delay(230);
  const next = await post(client, '@' + a.bot + ' 另一个群问题');
  const extra = studio.locator('[data-item]').filter({ hasText: '另一个群问题' });
  await extra.locator('[data-do=insert]').click();
  await extra.waitFor({ state: 'detached' });
  await approval.locator('[data-choice=accept]').click();
  await studio.locator('[data-prompt] input[type=radio]').check();
  await studio.locator('[data-prompt] [data-do=respond]').click();
  await waitFor('primary answer', async () => (await posted(a, q)).length === 1);
  assert.equal((await posted(a, next)).length, 0);
  const log = await turns(a);
  assert.equal(log.length, 1);
  assert.equal(new Set(log[0].items.filter((i) => i.type === 'userMessage').map((i) => i.clientId)).size, 3);
  assert.equal(JSON.parse(await readFile(join(a.dir, 'response-1.json'))).decision, 'accept');
  assert.deepEqual(JSON.parse(await readFile(join(a.dir, 'response-2.json'))).answers.format.answers, [
    '表格',
  ]);
  const publicText = JSON.stringify(await history(client));
  assert.doesNotMatch(publicText, /补充要求|模拟读取项目文件|需要哪种格式|另一助手可继续/);
  console.log(
    'PASS sibling runs during pending approval, approve, answer and two steers with original public target',
  );
  await rm(join(a.dir, 'interactive'));
  await studio.locator('[data-do=pause]').click();
  await studio.locator('[data-do=resume]').waitFor();
  await input.fill('待修改');
  await input.press('Enter');
  const queued = studio.locator('[data-item]').filter({ hasText: '待修改' });
  await queued.locator('[data-do=edit]').click();
  await studio.fill('#confirm textarea', '离线保留的本机输入');
  await studio.click('#confirm button[type=submit]');
  await studio.locator('[data-item]').filter({ hasText: '离线保留' }).waitFor();
  await input.fill('临时输入');
  await input.press('Enter');
  const remove = studio.locator('[data-item]').filter({ hasText: '临时输入' });
  await remove.locator('[data-do=up]').click();
  await studio.locator('[data-item]').first().filter({ hasText: '临时输入' }).waitFor();
  await remove.locator('[data-do=cancel]').click();
  await remove.waitFor({ state: 'detached' });
  await input.evaluate((textarea) => {
    const data = new DataTransfer();
    data.items.add(new File(['快照内容'], '说明.txt', { type: 'text/plain' }));
    textarea.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true }));
  });
  await studio.locator('.file-list').filter({ hasText: '说明.txt' }).waitFor();
  await input.fill('读取本机快照');
  await input.press('Enter');
  await studio.locator('[data-item]').filter({ hasText: '说明.txt' }).waitFor();
  assert.equal((await turns(a)).length, 1);
  await desktop.screenshot('queue', studio);
  await quit();
  await launch({ requireFocus: false });
  for (const s of [a, b]) await bot(s, true);
  const { studio: reopened } = await assistantWindow();
  await reopened.locator('.studio-choice').filter({ hasText: a.bot }).click();
  await reopened.locator('[data-item]').filter({ hasText: '说明.txt' }).waitFor();
  assert.equal(await reopened.locator('[data-item]').count(), 2);
  await reopened.click('[data-do=resume]');
  await waitFor('restored local queue completed', async () => (await turns(a)).length === 3);
  await reopened
    .locator('.assistant-line')
    .filter({ hasText: a.reply + ' #3' })
    .waitFor();
  const all = await turns(a);
  assert.match(JSON.stringify(all[1]), /离线保留的本机输入/);
  assert.match(JSON.stringify(all[2]), /说明.txt/);
  assert.equal((await history(client)).filter((m) => m.role === 'bot').length, 2);
  console.log(
    'PASS paused queue, editing, ordering, removal, persisted attachment and private completion after restart',
  );
  await reopened.click('[data-do=history]');
  await reopened
    .locator('.history .assistant-line')
    .filter({ hasText: a.reply + ' #1' })
    .waitFor();
  assert.equal(await reopened.locator('[data-do=share]').count(), 0);
  await reopened.click('[data-do=history]');
  await reopened
    .locator('.assistant-line')
    .filter({ hasText: a.reply + ' #3' })
    .locator('[data-do=share]')
    .click();
  assert.equal(await reopened.locator('#confirm textarea').inputValue(), a.reply + ' #3');
  await reopened.fill('#confirm textarea', '已确认的本机结果');
  await reopened.click('#confirm button[type=submit]');
  await reopened.locator('dialog').waitFor({ state: 'hidden' });
  await waitFor(
    'confirmed share',
    async () =>
      (await history(client)).filter((m) => m.from === a.bot && m.text === '已确认的本机结果' && !m.replyTo)
        .length === 1,
  );
  assert.equal((await turns(a)).length, 3);
  await reopened.click('[data-do=models]');
  await reopened.locator('.quick option[value=fixture]').waitFor({ state: 'attached' });
  for (const [name, value] of Object.entries({
    model: 'fixture',
    effort: 'high',
    reviewer: 'auto_review',
    sandbox: 'workspaceWrite',
  })) {
    await reopened.selectOption('.quick [name=' + name + ']', value);
    await reopened
      .locator('.quick [name=' + name + '] option[value="' + value + '"][selected]')
      .waitFor({ state: 'attached' });
  }
  const local = reopened.locator('#local-input');
  await writeFile(join(a.dir, 'quota'), '');
  await local.fill('核对设置与额度');
  await local.press('Enter');
  await reopened.locator('[data-do=resume]').waitFor();
  await reopened.locator('[data-item]').filter({ hasText: '核对设置与额度' }).waitFor();
  assert.equal((await turns(a)).length, 3);
  assert.doesNotMatch(await reopened.locator('body').innerText(), /synthetic-private-account/);
  await rm(join(a.dir, 'quota'));
  await reopened.click('[data-do=resume]');
  await reopened
    .locator('.assistant-line')
    .filter({ hasText: a.reply + ' #4' })
    .waitFor();
  const fourth = (await turns(a)).at(-1);
  assert.equal(fourth.effort, 'high');
  assert.equal(fourth.model, 'fixture');
  assert.equal(fourth.sandbox, 'workspaceWrite');
  assert.equal(fourth.reviewer, 'auto_review');
  const review = reopened.locator('details.process').filter({ hasText: '自动审批已拒绝' });
  await review.locator('summary').click();
  await review.locator('pre').filter({ hasText: '模拟权限范围不符' }).waitFor();
  assert.equal(await reopened.locator('[data-prompt]').count(), 0);
  const messages = await history(client);
  assert.equal(messages.filter((m) => m.role === 'bot').length, 3);
  assert.ok(messages.every((m) => !m.text?.includes('模拟权限范围不符')));
  console.log(
    'PASS history read without extra turn, confirmed share, quota recovery, local-only auto-review denial',
  );
  await reopened.selectOption('.quick [name=reviewer]', 'user');
  await reopened
    .locator('.quick [name=reviewer] option[value="user"][selected]')
    .waitFor({ state: 'attached' });
  await writeFile(join(a.dir, 'interactive'), '');
  await local.fill('准备停止的输入');
  await local.press('Enter');
  await reopened.locator('[data-prompt]').waitFor();
  await reopened.click('[data-do=stop]');
  await reopened.check('#confirm [name=paused]');
  await reopened.click('#confirm button[type=submit]');
  await reopened.locator('[data-prompt]').waitFor({ state: 'detached' });
  await reopened.locator('[data-do=resume]').waitFor();
  assert.equal((await turns(a)).at(-1).status, 'interrupted');
  await reopened.click('[data-do=failures]');
  await reopened.locator('#confirm').filter({ hasText: '助手任务中断或失败' }).waitFor();
  await reopened.click('#confirm button[type=submit]');
  await reopened.locator('dialog').waitFor({ state: 'hidden' });
  await reopened.click('[data-do=resume]');
  const stopping = await post(client, '@' + a.bot + ' 请求停用前的任务');
  await reopened.locator('[data-prompt]').waitFor();
  await reopened.click('[data-do=settings]');
  await reopened.click('[data-do=disable]');
  await reopened.click('[data-do=confirmDisable]');
  await bot(a, false);
  await reopened.locator('[data-prompt]').waitFor({ state: 'detached' });
  assert.equal((await turns(a)).at(-1).status, 'interrupted');
  assert.equal((await posted(a, stopping)).length, 0);
  await bot(b, true);
  console.log(
    'PASS acknowledged interruption, pause, clear failure log, disable during pending approval and prompt invalidation',
  );
  await quit();
});
