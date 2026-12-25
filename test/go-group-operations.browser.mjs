// Disposable room and mock CLI. Never execute a real project script.
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import * as d from './fixtures/desktop.mjs';
import { bind, mock, turns, waitFor, history } from './fixtures/assistant.mjs';

// A separate profile uses the published server's own web client. The guest
// should see only the chat message and answer, even while another bot is waiting.
async function verifyMember(a, board) {
  const { chromium } = createRequire(import.meta.url)(process.env.PLAYWRIGHT_PATH || 'playwright');
  const browser = await chromium.launch({
    headless: true,
    ...(process.env.CHROMIUM_PATH ? { executablePath: process.env.CHROMIUM_PATH } : { channel: 'msedge' }),
    args: ['--no-proxy-server', '--disable-background-networking'],
  });
  try {
    const guest = await browser.newPage({ viewport: { width: 390, height: 760 } });
    guest.setDefaultTimeout(14000);
    await guest.goto(d.origin + '/#room=' + a.id);
    await guest.fill('#connect [name=name]', '网页成员');
    await guest.click('#connect .go');
    await guest.locator('#net[data-online=true]').waitFor();
    await guest.fill('#draft', '@' + a.bot + ' 请核对返回值');
    await guest.locator('[data-do=send]').click();
    const row = guest.locator('article.mine').filter({ hasText: '请核对返回值' });
    await row.waitFor();
    const entry = board.locator('li').filter({ hasText: '请核对返回值' });
    await entry.waitFor();
    const checkPrivacy = async () => {
      assert.equal(await guest.locator('#assistantQueues').isVisible(), false);
      assert.equal(
        await guest
          .locator('.task-private, [data-task], .task-states, [data-do=operationStatus], #withdrawTask')
          .count(),
        0,
      );
      assert.doesNotMatch(
        await guest.locator('body').innerText(),
        /模拟读取项目文件|检查联调记录|只给一行结果|需要哪种格式|等待所有者确认|待投递|查看我的申请|撤回申请/,
      );
      assert.equal(await row.count(), 1);
    };
    await checkPrivacy();
    await d.screenshot('member-waiting', guest);
    await board.locator('[data-task=resume]').click();
    await entry.waitFor({ state: 'detached' });
    await guest.locator('article.assistant').filter({ hasText: a.reply }).waitFor();
    await checkPrivacy();
    await d.screenshot('member-reply', guest);
    assert.equal((await turns(a)).length, 1);
    await board.locator('[data-task=pause]').click();
    await board.locator('[data-task=resume]').waitFor();
    console.log('PASS member sees own question and final reply, no private approvals or queue controls');
  } finally {
    await browser.close();
  }
}

await d.desktopTest('group-operations', async (fixture) => {
  const [a, b] = await mock(fixture);
  const info = await d.start();
  await d.launch({ requireFocus: false });
  await d.click('silent');
  a.id = await d.submit(info.address, '操作测试');
  const { client } = await d.joinPeer(a.id);
  a.client = client;
  await bind(a);
  const { studio } = await d.assistantWindow();
  const page = d.page,
    board = page.locator('#assistantQueues');
  const tile = (s) => board.locator('.task-queue').filter({ hasText: s.bot });
  const request = (id) => page.locator('.task-private[data-input="' + id + '"]');
  const queue = (s) => tile(s).locator('ol li');
  await board.locator('[data-task=toggle]').click();
  await tile(a).waitFor();
  const apply = async (text) => {
    await delay(240);
    const msg = await d.post(client, '@' + a.bot + ' ' + text);
    await request(msg.id).locator('[data-task=approve]').waitFor();
    const item = studio.locator('[data-item="' + msg.id + '"]');
    await item.locator('[data-do=approveOperation]').waitFor();
    return { msg, item };
  };
  const first = await apply('生成脚本');
  await request(first.msg.id).locator('[data-task=approve]').click();
  await first.item.waitFor({ state: 'detached' });
  await waitFor('operation answer', async () =>
    (await history(client)).some((m) => m.replyTo === first.msg.id && m.role === 'bot'),
  );
  assert.match(JSON.stringify(await turns(a)), /本机所有者已授权本次项目操作/);
  const second = await apply('生成脚本');
  await second.item.getByText('拒绝', { exact: true }).click();
  await second.item.waitFor({ state: 'detached' });
  await request(second.msg.id).waitFor({ state: 'detached' });
  await tile(a).locator('[data-task=pause]').click();
  await studio.locator('[data-do=resume]').waitFor();
  const third = await apply('帮我编写统计行数的脚本');
  await third.item.locator('[data-do=approveOperation]').click();
  await request(third.msg.id).waitFor({ state: 'detached' });
  const approved = queue(a).filter({ hasText: '统计行数' });
  await approved.locator('[data-task=cancel]').click();
  await approved.waitFor({ state: 'detached' });
  await third.item.waitFor({ state: 'detached' });
  await tile(a).locator('[data-task=resume]').click();
  await tile(a).locator('[data-task=pause]').waitFor();
  const messages = await history(client);
  assert.ok(
    messages.some((m) => m.id === third.msg.id),
    'owner cancel removed the original group message',
  );
  assert.deepEqual(
    messages.filter((m) => m.role === 'bot').map((m) => m.replyTo),
    [first.msg.id],
  );
  assert.doesNotMatch(JSON.stringify(messages), /撤回申请|已撤回|待投递|已拒绝/);
  assert.equal((await turns(a)).length, 1);
  console.log(
    'PASS owner approval, rejection and local cancellation of a member request with original chat intact',
  );
  await studio.locator('.studio-head [data-do=settings]').click();
  const form = studio.locator('#binding');
  await form.locator('#cli-status[data-state=ready]').waitFor();
  assert.equal(await form.locator('[name=ownerActions]').count(), 0);
  await form.locator('button[type=submit]').click();
  await form.waitFor({ state: 'hidden' });
  await tile(a).locator('[data-task=pause]').click();
  await studio.locator('[data-do=resume]').waitFor();
  await d.page.bringToFront();
  await page.fill('#draft', '@' + a.bot + ' 问题，@另一个助手 请核对');
  await page.locator('#draft').press('Alt+Enter');
  await page.locator('#draft').press('Control+Enter');
  assert.match(await page.inputValue('#draft'), /另一个助手/);
  assert.equal(await page.locator('#taskActions [data-do=priority]').count(), 0);
  await d.send('@' + a.bot + ' 生成脚本但不要运行', client);
  await delay(260);
  await d.page.fill('#draft', '@' + a.bot + ' 统计三行文本');
  await d.page.click('[data-do=priority]');
  await studio.locator('[data-item]').first().filter({ hasText: '统计三行文本' }).waitFor();
  assert.equal((await turns(a)).length, 1);
  await queue(a).first().filter({ hasText: '统计三行文本' }).waitFor();
  await queue(a).first().locator('[data-task=down]').click();
  await studio.locator('[data-item]').first().filter({ hasText: '生成脚本' }).waitFor();
  await queue(a).last().filter({ hasText: '统计三行文本' }).locator('[data-task=top]').click();
  await studio.locator('[data-item]').first().filter({ hasText: '统计三行文本' }).waitFor();
  await d.screenshot('paused-queue');
  await studio.bringToFront();
  await studio.locator('[data-do=resume]').click();
  await waitFor('owner operations', async () => (await turns(a)).length === 3);
  const log = await turns(a);
  assert.match(JSON.stringify(log[1]), /本机所有者已授权本次项目操作/);
  assert.match(JSON.stringify(log[1]), /统计三行文本/);
  console.log('PASS owner controls, guarded shortcuts, pause, priority, order synced across both windows');
  b.id = a.id;
  b.client = client;
  await bind(b);
  await studio.locator('.studio-choice').filter({ hasText: a.bot }).click();
  await tile(b).waitFor();
  assert.equal(await board.locator('.task-queue').count(), 2);
  await writeFile(join(a.dir, 'interactive'), '');
  await d.page.bringToFront();
  const active = await d.send('@' + a.bot + ' 核对输入', client);
  await studio.locator('[data-prompt]').first().waitFor();
  await d.page.fill('#draft', '@' + a.bot + ' 只给一行结果');
  await d.page.locator('[data-do=insertTurn]').click();
  await waitFor('same turn', async () => JSON.stringify((await turns(a))[3]).includes('只给一行结果'));
  const privateCard = request(active);
  await privateCard.locator('[data-choice=accept]').waitFor();
  assert.equal(await privateCard.locator('[data-choice=acceptForSession]').count(), 0);
  await tile(b).locator('[data-task=pause]').click();
  await tile(b).locator('[data-task=resume]').waitFor();
  await verifyMember(b, tile(b));
  await d.send('@' + b.bot + ' 这条暂不投递', client);
  await queue(b)
    .getByText(/暂不投递/)
    .waitFor();
  await page.locator('#groupRequests [data-task=review]').click();
  await page.waitForTimeout(250);
  await d.screenshot('inline-approval');
  await queue(b).locator('[data-task=cancel]').click();
  await queue(b).waitFor({ state: 'detached' });
  await tile(b).locator('[data-task=resume]').click();
  await privateCard.locator('[data-choice=accept]').click();
  await studio.locator('[data-prompt] input[type=radio]').waitFor();
  await privateCard.locator('input[type=radio]').check();
  await privateCard.locator('[data-do=respond]').click();
  await studio.locator('[data-prompt]').waitFor({ state: 'detached' });
  await privateCard.waitFor({ state: 'detached' });
  await waitFor(
    'four answers from the first assistant',
    async () => (await history(client)).filter((m) => m.role === 'bot' && m.from === a.bot).length === 4,
  );
  assert.equal((await turns(a)).length, 4);
  assert.doesNotMatch(
    JSON.stringify(await history(client)),
    /只给一行结果|检查联调记录|模拟读取项目文件|需要哪种格式/,
  );
  console.log('PASS owner group steer, same turn and original public target');
  await d.page.bringToFront();
  await writeFile(join(b.dir, 'interactive'), '');
  const last = await d.send('@' + b.bot + ' 验证停止', client);
  await request(last).locator('[data-choice=accept]').waitFor();
  await d.send('@' + b.bot + ' 追加核对', client);
  await queue(b).locator('[data-task=merge]').click();
  await waitFor('queued input inserted', async () =>
    JSON.stringify((await turns(b)).at(-1)).includes('追加核对'),
  );
  await queue(b).waitFor({ state: 'detached' });
  await tile(b).locator('[data-task=insert]').click();
  await page.locator('#draft').fill('@' + b.bot + ' 保留这份插话');
  await tile(b).locator('[data-task=pause]').click();
  await tile(b).locator('[data-task=resume]').waitFor();
  await tile(b).locator('[data-task=stop]').click();
  await page.locator('#confirmGroupStop').click();
  await waitFor('interrupted only B', async () => (await turns(b)).at(-1).status === 'interrupted');
  await request(last).waitFor({ state: 'detached' });
  await tile(b).locator('[data-task=resume]').waitFor();
  await page.locator('#draft').press('Enter');
  assert.match(await page.inputValue('#draft'), /保留这份插话/);
  assert.doesNotMatch(JSON.stringify(await history(client)), /保留这份插话/);
  assert.equal((await turns(b)).length, 2);
  await page.locator('[data-do=cancelInsert]').click();
  await page.fill('#draft', '');
  console.log('PASS independent queues, cancel, stop and stale draft preservation');
  await d.page.locator('.chathead [data-do=members]').click();
  await d.page.locator('[data-do=rename]').click();
  await d.page.fill('#renameForm input', '新群昵称');
  await d.page.click('#renameForm button');
  const renamed = async () => {
    const { members } = await client.call('poll', { since: '0' });
    return (
      members.some((m) => m.owner && m.name === '新群昵称') &&
      members.some((m) => m.name === a.bot && m.by === '新群昵称')
    );
  };
  await waitFor('new name and assistant', renamed);
  await d.page.locator('#rail [data-do=members]').click();
  await d.quit();
  await d.launch({ requireFocus: false });
  await waitFor('name and binding retained after restart', renamed);
  console.log('PASS desktop rename persisted with group ownership and assistant binding');
  await d.quit();
});
