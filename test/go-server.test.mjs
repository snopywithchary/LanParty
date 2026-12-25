import test from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { mkdtemp, rm } from 'node:fs/promises';
import { get } from 'node:http';
import { tmpdir } from 'node:os';
import { isAbsolute, join } from 'node:path';
import { createInterface } from 'node:readline';
import { connect } from '../app/go-wire.mjs';

const exe = process.env.TONGPIN_GO_SERVER;
const options = {
  skip: !exe || !isAbsolute(exe) ? '请将 TONGPIN_GO_SERVER 设为服务端可执行文件的绝对路径' : false,
  timeout: 60000,
};

async function fixture(t) {
  const dir = await mkdtemp(join(tmpdir(), 'tongpin-go-'));
  let stop;
  t.after(async () => {
    try {
      await stop?.();
    } finally {
      await rm(dir, { recursive: true, force: true, maxRetries: 3 });
    }
  });

  async function start() {
    await stop?.();
    const child = spawn(exe, ['--data', dir, '--port', '0', '--stdin-control'], {
      windowsHide: true,
      stdio: ['pipe', 'pipe', 'inherit'],
    });
    const lines = createInterface({ input: child.stdout });
    const closed = once(child, 'close');
    stop = async () => {
      stop = undefined;
      child.stdin.end('quit\n');
      const timer = setTimeout(() => child.kill(), 5000);
      try {
        const [code] = await closed;
        assert.equal(code, 0, '服务端未正常退出');
      } finally {
        clearTimeout(timer);
      }
    };
    const [line] = await Promise.race([
      once(lines, 'line', { signal: AbortSignal.timeout(15000) }),
      closed.then(() => assert.fail('服务端未报告监听地址就退出了')),
    ]);
    const { address, serverId } = JSON.parse(line);
    assert.match(address, /^127\.0\.0\.1:\d+$/);
    assert.ok(serverId);
    const origin = 'http://' + address;
    async function client(roomId = '', secret) {
      const c = await connect(roomId, secret, origin);
      assert.equal(c.serverId, serverId);
      return c;
    }
    async function create(secret) {
      const owner = await client('', secret);
      const { roomId } = await owner.call('create', { title: '测试工作群', name: '小甲' });
      assert.match(roomId, /^\d{10}$/);
      return { owner: await client(roomId, owner.secret), roomId };
    }
    return { origin, serverId, client, create, restart: start };
  }
  return start();
}

test('Go 服务端校验 Host 和 Origin', options, async (t) => {
  const { origin } = await fixture(t);
  function status(headers) {
    return new Promise((resolve, reject) => {
      get(origin + '/v1/info', { headers, signal: t.signal }, (res) => {
        res.resume();
        resolve(res.statusCode);
      }).on('error', reject);
    });
  }
  assert.equal(await status({ Origin: origin }), 200);
  assert.equal(await status({ Host: 'example.invalid' }), 403);
  assert.equal(await status({ Origin: 'https://example.invalid' }), 403);
});

test('Go 群聊隔离成员、消息和回执，校验角色与结束权限', options, async (t) => {
  const { client, create } = await fixture(t);
  const { owner, roomId } = await create();
  const other = await create(owner.secret);
  assert.notEqual(other.roomId, roomId);
  const guest = await client(roomId);
  await assert.rejects(guest.call('poll', { since: '0' }), { code: 'offline' });
  await assert.rejects(guest.call('join', { name: '小甲' }), { code: 'taken' });
  const joined = await guest.call('join', { name: '小乙' });
  assert.equal(joined.owner, false);
  assert.deepEqual(joined.members.map((m) => m.name).sort(), ['小乙', '小甲']);
  await assert.rejects(guest.call('endRoom'), { code: 'forbidden' });
  await assert.rejects(guest.call('send', { text: '无效请求号', requestId: 'x' }), { code: 'invalid' });
  const requestId = randomUUID();
  const data = { text: '第一条消息', requestId };
  for (const spoof of [{ asBot: true }, { role: 'bot' }]) {
    await assert.rejects(guest.call('send', { ...data, ...spoof }), { code: 'forbidden' });
  }
  const [first, duplicate] = await Promise.all([owner.call('send', data), owner.call('send', data)]);
  assert.ok(first.id);
  assert.equal(first.role, 'human');
  assert.equal(first.from, '小甲');
  assert.match(first.cursor, /^\d+$/);
  assert.equal(duplicate.id, first.id);
  await assert.rejects(owner.call('send', { ...data, text: '不同内容' }), { code: 'conflict' });
  assert.equal(await guest.call('receipt', { requestId }), null);
  const reply = await guest.call('send', { text: '回复', requestId, replyTo: first.id });
  assert.equal(reply.uid, joined.uid);
  assert.equal(reply.replyTo, first.id);
  assert.notEqual(reply.id, first.id);
  assert.ok(BigInt(reply.cursor) > BigInt(first.cursor));
  assert.equal((await guest.call('receipt', { requestId })).id, reply.id);
  assert.equal((await owner.call('receipt', { requestId })).id, first.id);
  const page = await owner.call('poll', { before: reply.cursor, limit: 30, quote: first.id });
  assert.deepEqual(
    page.messages.map((m) => m.id),
    [first.id],
  );
  assert.equal(page.quote.id, first.id);
  const later = await owner.call('poll', { since: first.cursor });
  assert.deepEqual(
    later.messages.map((m) => m.id),
    [reply.id],
  );

  const isolated = await other.owner.call('poll', { since: '0' });
  assert.deepEqual(
    isolated.members.map((m) => m.name),
    ['小甲'],
  );
  assert.deepEqual(isolated.messages, []);
  await assert.rejects(other.owner.call('poll', { before: '1', quote: first.id }), { code: 'missing' });
  await assert.rejects(other.owner.call('send', { ...data, replyTo: first.id }), { code: 'missing' });
  assert.equal(await other.owner.call('receipt', { requestId }), null);
  const separate = await other.owner.call('send', data);
  assert.notEqual(separate.id, first.id);
  await guest.call('leave');
  await assert.rejects(guest.call('receipt', { requestId }), { code: 'offline' });
  await owner.call('endRoom');
  await assert.rejects(guest.call('join', { name: '小乙' }), { code: 'ended' });
  assert.equal((await other.owner.call('receipt', { requestId })).id, separate.id);
});

test('Go 服务端重启后原身份仍可核对回执，重复发送不新增消息', options, async (t) => {
  const server = await fixture(t);
  const { owner, roomId } = await server.create();
  const data = { text: '重启前已送达', requestId: randomUUID() };
  const first = await owner.call('send', data);
  const restarted = await server.restart();
  assert.equal(restarted.serverId, server.serverId);
  await assert.rejects(owner.call('receipt', { requestId: data.requestId }), { code: 'offline' });
  const restored = await restarted.client(roomId, owner.secret);
  const joined = await restored.call('join', { name: '小甲' });
  assert.equal(joined.owner, true);
  assert.equal(joined.uid, first.uid);
  const receipt = await restored.call('receipt', { requestId: data.requestId });
  assert.equal(receipt.id, first.id);
  assert.equal(receipt.cursor, first.cursor);
  assert.equal((await restored.call('send', data)).id, first.id);
  const page = await restored.call('poll', { since: '0' });
  assert.deepEqual(
    page.messages.map((m) => m.id),
    [first.id],
  );
});

test('Go 上传未完成时整帖不可见，已发附件只能在本群取回，重试仍指向原版', options, async (t) => {
  const host = await fixture(t);
  const { owner, roomId } = await host.create();
  const other = await host.create(owner.secret);
  const guest = await host.client(roomId);
  await guest.call('join', { name: '小乙' });
  const content = Buffer.from('第一行\n早期方案甲');
  const { id } = await owner.call('fileStart', { name: '设计.md', size: content.length });
  const empty = await owner.call('fileStart', { name: '空白.txt', size: 0 });
  const requestId = randomUUID();
  const send = { requestId, text: '项目文件', files: [empty.id, id] };
  await assert.rejects(owner.call('send', send), { code: 'invalid' });
  assert.equal(await owner.call('receipt', { requestId }), null);
  assert.deepEqual((await guest.call('poll', { since: '0' })).messages, []);
  await assert.rejects(owner.call('fileGet', { id: empty.id, index: 0 }), { code: 'missing' });
  const part = { id, index: 0, data: content.toString('base64url') };
  await assert.rejects(guest.call('filePut', part), { code: 'missing' });
  await owner.call('filePut', part);
  await assert.rejects(guest.call('send', send), { code: 'missing' });
  const published = await owner.call('send', send);
  assert.equal(published.cursor, '1');
  assert.deepEqual(
    published.files.map((f) => f.id),
    send.files,
  );
  assert.equal((await guest.call('fileGet', { id, index: 0 })).data, part.data);
  await assert.rejects(other.owner.call('fileGet', { id, index: 0 }), { code: 'missing' });
  assert.deepEqual(await other.owner.call('history.search', { q: '早期方案' }), []);
  assert.equal((await owner.call('history.search', { q: '早期方案' }))[0].matches[0].line, 2);
  await assert.rejects(owner.call('send', { ...send, files: [id, empty.id] }), { code: 'conflict' });
  const restarted = await host.restart();
  const restored = await restarted.client(roomId, owner.secret);
  await restored.call('join', { name: '小甲' });
  assert.equal((await restored.call('send', send)).id, published.id);
  assert.equal((await restored.call('receipt', { requestId })).files[1].id, id);
  const duplicate = await restored.call('fileStart', { name: '设计.md', size: content.length });
  await restored.call('filePut', { ...part, id: duplicate.id });
  const receipt = await restored.call('send', { ...send, files: [empty.id, duplicate.id] });
  assert.equal(receipt.files[1].id, id);
  const again = { ...send, files: [empty.id, duplicate.id] };
  assert.equal((await restored.call('send', again)).id, published.id);
  await assert.rejects(restored.call('fileGet', { id: duplicate.id, index: 0 }), { code: 'missing' });
  assert.equal((await restored.call('poll', { since: '0' })).messages.length, 1);
  const next = await restarted.restart();
  const sender = await next.client(roomId, owner.secret);
  await sender.call('join', { name: '小甲' });
  assert.equal((await sender.call('send', again)).id, published.id);
  const peer = await next.client(roomId, guest.secret);
  await peer.call('join', { name: '小乙' });
  await assert.rejects(peer.call('send', { ...again, files: [duplicate.id] }), { code: 'missing' });
  assert.equal((await sender.call('poll', { since: '0' })).messages.length, 1);
});

test('Go 摘要跨设备改派，授权审核保留历史提问时点，重启后提交仍幂等', options, async (t) => {
  const host = await fixture(t);
  const { owner, roomId } = await host.create();
  const guest = await host.client(roomId);
  const { uid } = await guest.call('join', { name: '小乙' });
  for (const peer of [guest, owner]) {
    await assert.rejects(peer.call('owner.verifySource', { source: 'a'.repeat(64) }), { code: 'forbidden' });
  }
  const original = await owner.call('send', { text: '采用方案甲', requestId: randomUUID() });
  const queued = await owner.call('summary.request');
  assert.equal(queued.job.state, '排队中');
  const first = { device: randomUUID(), available: true };
  const second = { device: randomUUID(), available: true };
  const claim = async (client, person) => {
    await new Promise((resolve, reject) => {
      client.subscribe(
        (event) => {
          if (event.type === 'ready') resolve();
        },
        reject,
        t.signal,
      );
    });
    const { offer: id, lease } = await client.call('worker.heartbeat', person);
    assert.ok(id && lease);
    const token = { id, lease, device: person.device };
    const batch = await client.call('job.claim', token);
    assert.equal(batch.messages[0].id, original.id);
    return token;
  };
  const stale = await claim(guest, first);
  assert.equal(await guest.call('job.renew', stale), true);
  await guest.call('leave');
  const active = await claim(owner, second);
  assert.equal(active.id, stale.id);
  assert.notEqual(active.lease, stale.lease);
  await guest.call('join', { name: '小乙' });
  const question = await guest.call('send', { text: '采用哪个方案？', requestId: randomUUID() });
  const note = { text: '采用方案甲', sourceIds: [original.id] };
  const result = {
    batchNotes: [note],
    currentSummary: { progress: [note], actions: [], openQuestions: [] },
    knowledgeCandidates: [{ ...note, title: '项目方案' }],
    fileRefs: [],
  };
  await assert.rejects(guest.call('job.complete', { ...stale, result }), { code: 'conflict' });
  await assert.rejects(
    owner.call('job.complete', { ...active, result: { ...result, fileRefs: ['伪造的来源'] } }),
    { code: 'invalid' },
  );
  assert.equal((await owner.call('knowledge.search', { history: true })).items.length, 0);
  const finish = { ...active, result };
  const done = await Promise.all([owner.call('job.complete', finish), owner.call('job.complete', finish)]);
  assert.deepEqual(done, [{ version: 1 }, { version: 1 }]);
  const state = await guest.call('summary.get');
  assert.equal(state.through, 1);
  assert.equal(state.revisions.length, 1);
  assert.equal(state.current.lease, undefined);
  assert.deepEqual((await guest.call('knowledge.search')).items, []);
  const { items } = await guest.call('knowledge.search', { history: true });
  assert.equal(items.length, 1);
  assert.equal(items[0].status, '待确认');
  const approve = { action: 'approve', id: items[0].id };
  await assert.rejects(guest.call('knowledge.review', approve), { code: 'forbidden' });
  await owner.call('knowledge.review', { action: 'maintain', uid, enabled: true });
  await guest.call('knowledge.review', approve);
  const earlier = await guest.call('context.get', { id: question.id });
  assert.equal(earlier.reference.summary, undefined);
  assert.deepEqual(earlier.reference.knowledge, []);
  const host2 = await host.restart();
  const restored = await host2.client(roomId, owner.secret);
  await restored.call('join', { name: '小甲' });
  assert.deepEqual(await restored.call('job.complete', finish), { version: 1 });
  const later = await restored.call('send', { text: '项目方案是什么？', requestId: randomUUID() });
  await restored.call('knowledge.review', { action: 'retire', id: approve.id, reason: '换版' });
  const context = await restored.call('context.get', { id: later.id });
  assert.equal(context.reference.knowledge[0].text, note.text);
  assert.equal(context.reference.summary.progress[0].text, note.text);
  assert.equal((await restored.call('knowledge.search', { history: true })).items.length, 1);
  assert.deepEqual((await restored.call('knowledge.search')).items, []);
  assert.equal((await restored.call('poll', { since: '0' })).messages.length, 3);
});
