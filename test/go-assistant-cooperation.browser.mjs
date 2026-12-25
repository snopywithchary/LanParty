// The two Wails processes have different profile roots, identities and simulated CLIs.
// Only group messages and public names may cross that boundary.
import assert from 'node:assert/strict';
import { writeFile, rm, stat } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import * as a from './fixtures/desktop.mjs';
import * as b from './fixtures/desktop.mjs?cooperation=b';
import { bind, history, mock, turns, waitFor } from './fixtures/assistant.mjs';

async function inspect(d, message) {
  const row = d.page.locator('#log article[data-key="' + message.id + '"]');
  await row.hover();
  await row.locator('[data-do=discussion]').click();
  await d.page.locator('#discussion').waitFor();
  return d.page.locator('#discussion');
}
async function cooperate(left, right) {
  const [source, review] = await mock(left, ['@验收助手 请复核接口', '@显示助手 请给出显示结论']);
  const [display] = await mock(right, ['复核通过']);
  display.bot = '显示助手';
  display.slowCheck = process.argv.includes('--slow-connection');
  await a.start();
  await a.stopServer();
  const { address } = await b.start(new URL(a.origin).port);
  await a.launch({ requireFocus: false });
  await a.click('silent');
  const id = await a.submit(address, '多助手协作');
  await b.launch({ requireFocus: false });
  await b.click('silent');
  await b.submit(address, '', id, '测试桌面乙');
  assert.notEqual(a.app.pid, b.app.pid);
  const { client } = await a.joinPeer(id);
  const roster = (await client.call('poll', { since: '0' })).members;
  const members = Object.fromEntries(roster.map((m) => [m.name, m.uid]));
  assert.ok(members['测试桌面'] && members['测试桌面乙'] && members['测试同事']);
  for (const s of [source, review, display]) Object.assign(s, { id, client });
  await bind(source);
  await bind(review, members['测试同事']);
  await bind(display, members['测试桌面'], b.assistantWindow);
  const { studio: first } = await a.assistantWindow();
  const { studio: second } = await b.assistantWindow();
  assert.equal(await first.locator('.studio-choice').count(), 2);
  assert.equal(await second.locator('.studio-choice').count(), 1);
  const blocked = await a.post(client, '@显示助手 这个请求没有授权');
  await delay(250); // Two human sends from one guest must be 180ms apart.
  const queued = second.locator('[data-item]').filter({ hasText: '讨论暂停' });
  const set = (message, state) => client.call('discussion.set', { id: message.id, state });
  const get = (message) => client.call('discussion.get', { id: message.id });
  async function hold(n) {
    await rm(join(review.dir, 'waiting'), { force: true });
    await writeFile(join(review.dir, 'hold'), '');
    const message = await a.post(client, '@接口助手 请检查第 ' + n + ' 组');
    await waitFor('second assistant started before pause', () =>
      stat(join(review.dir, 'waiting')).catch(() => false),
    );
    assert.equal((await turns(review)).length, n);
    const paused = await set(message, 'paused');
    assert.equal(paused.state, 'paused');
    await rm(join(review.dir, 'hold'));
    await queued.waitFor();
    return message;
  }
  const firstRequest = await hold(1);
  await assert.rejects(stat(join(display.dir, 'turns.json')), { code: 'ENOENT' });
  const owner = await inspect(a, firstRequest);
  const other = await inspect(b, firstRequest);
  await owner.locator('[data-state-action=active]').waitFor();
  assert.equal(await other.locator('[data-state-action]').count(), 0);
  assert.equal((await get(firstRequest)).messages.length, 3);
  console.log(
    'PASS independent identities, same-owner relay, denied direct guest request and suspended cross-member task',
  );
  await owner.locator('[data-state-action=active]').click();
  await queued.waitFor({ state: 'detached' });
  const result = await waitFor('cross-member relay', async () => {
    const d = await get(firstRequest);
    return d.messages.length === 4 && d;
  });
  assert.deepEqual(
    result.messages.map((m) => m.from),
    ['测试同事', source.bot, review.bot, display.bot],
  );
  for (const [i, m] of result.messages.entries()) {
    assert.equal(m.discussionId, firstRequest.id);
    if (i) assert.equal(m.replyTo, result.messages[i - 1].id);
  }
  for (const d of [owner, other]) {
    await d.locator('[data-entry="' + result.messages.at(-1).id + '"]').waitFor();
    assert.equal(await d.getAttribute('data-state'), 'active');
    assert.equal(await d.locator('[data-entry]').count(), 4);
  }
  assert.equal((await get(blocked)).messages.length, 1);
  assert.equal((await turns(display)).length, 1);
  await a.screenshot('discussion');
  console.log(
    'PASS group owner resumes, both desktops receive the conversation, each relay quotes its sender',
  );
  const secondRequest = await hold(2);
  assert.equal((await set(secondRequest, 'ended')).state, 'ended');
  await queued.waitFor({ state: 'detached' });
  assert.equal((await get(secondRequest)).messages.length, 3);
  assert.equal((await turns(display)).length, 1);
  assert.equal((await history(client)).filter((m) => m.role === 'bot').length, 5);
  assert.equal((await get(firstRequest)).state, 'active');
  assert.equal(await owner.locator('[data-entry]').count(), 4);
  console.log(
    'PASS initiator ends one discussion, queued relay is removed and the other conversation stays active',
  );
  if (process.argv.includes('--long')) {
    // A later successful checkpoint must not hide a transient warning from the test.
    for (const d of [a, b]) {
      await d.page.evaluate(() => {
        const alert = document.querySelector('.session-warning');
        const check = () => {
          if (alert.textContent.includes('本机身份或草稿保存失败')) alert.dataset.saveFailed = 'true';
        };
        check();
        new MutationObserver(check).observe(alert, { childList: true, subtree: true, characterData: true });
      });
    }
    // Keep the dialog open while its whole conversation leaves the 100-message tail.
    for (let i = 0; i < 101; i++) {
      await a.post(client, '另一条普通消息 ' + i);
      await delay(220);
    }
    await set(firstRequest, 'paused');
    for (const d of [owner, other]) {
      await d.locator('.thread-status').filter({ hasText: '已暂停' }).waitFor();
      assert.equal(await d.locator('[data-entry]').count(), 4);
    }
    await set(firstRequest, 'active');
    for (const d of [owner, other]) {
      await d.locator('.thread-status').filter({ hasText: '进行中' }).waitFor();
    }
    assert.equal((await turns(display)).length, 1);
    for (const d of [a, b]) {
      const warning = d.page.locator('.session-warning');
      assert.doesNotMatch(await warning.textContent(), /本机身份或草稿保存失败/);
      assert.equal(await warning.getAttribute('data-save-failed'), null, 'save warning during conversation');
    }
    console.log('PASS both desktop views track discussion controls after 101 unrelated messages');
    for (const [d, name, assistants] of [
      [a, '测试桌面', [source, review]],
      [b, '测试桌面乙', [display]],
    ]) {
      const draft = name + '，长讨论后的未发送草稿';
      await d.page.locator('dialog[open] [data-do=close]').first().click();
      await d.page.fill('#draft', draft);
      await d.quit();
      await d.launch({ requireFocus: false });
      await d.open(id);
      assert.equal(await d.page.inputValue('#draft'), draft);
      assert.doesNotMatch(await d.page.locator('.session-warning').textContent(), /保存失败|无法读取/);
      const { members: restored } = await client.call('poll', { since: '0' });
      assert.equal(restored.find((m) => m.name === name)?.uid, members[name]);
      const { studio } = await d.assistantWindow();
      for (const s of assistants) await studio.locator('.studio-choice').filter({ hasText: s.bot }).waitFor();
      assert.equal(await studio.locator('.studio-choice').count(), assistants.length);
    }
    assert.equal((await turns(display)).length, 1);
    console.log('PASS both desktops restore their own identity, latest draft and assistant bindings');
  }
}
await a.desktopTest('cooperation-a', (left) =>
  b.desktopTest('cooperation-b', (right) => cooperate(left, right)),
);
