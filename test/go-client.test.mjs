import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate as flush } from 'node:timers/promises';
import { joinGuest } from '../app/go-client.mjs';
import { library, searchHistory } from '../app/library.mjs';

const id = '1234567890';
const message = (n) => ({ id: 'message-' + n, cursor: String(n), text: '正文' });
function fakePeer(cursor = 0) {
  const peer = {
    secret: 'test-key',
    serverId: 'server-A',
    requests: [],
    async call(action, data) {
      peer.requests.push([action, data]);
      if (action === 'join') return { cursor: String(cursor), messages: cursor ? [message(cursor)] : [] };
      if (action === 'poll')
        return { messages: Array.from({ length: 100 }, (_, i) => message(Number(data.since) + i + 1)) };
      if (action === 'send') return message(12);
      assert.fail('unexpected ' + action);
    },
    subscribe(push, disconnect, signal) {
      Object.assign(peer, { push, disconnect, signal });
    },
  };
  return peer;
}

test('推送先后顺序和回执相互独立，确认第 12 条后仍先补第 11 条', async () => {
  const peer = fakePeer(10);
  const c = await joinGuest(async () => peer, id, '甲');
  const patches = [];
  const ctrl = new AbortController();
  const done = c.follow((p) => patches.push(p), ctrl.signal);
  peer.push({ type: 'ready', cursor: '10', members: [] });
  assert.equal((await c.call('send', { text: '正文' })).cursor, '12');
  peer.push({ type: 'message', message: message(12) });
  peer.push({ type: 'message', message: message(12) });
  await flush();
  assert.deepEqual(
    patches.flatMap((p) => p.messages ?? []),
    [message(11), message(12)],
  );
  assert.deepEqual(peer.requests.at(-1), ['poll', { since: '10' }]);
  ctrl.abort();
  await done;
  assert.ok(peer.signal.aborted);
});

test('掉线重建时忽略最近一页，按原连续游标翻页，合并排队推送且不重发', async (t) => {
  const first = fakePeer(10);
  const next = fakePeer(213);
  const ready = Promise.withResolvers();
  const c = await joinGuest(
    async (group, secret) => {
      assert.equal(group, id);
      if (!secret) return first;
      assert.equal(secret, first.secret);
      ready.resolve();
      return next;
    },
    id,
    '甲',
  );
  const patches = [];
  const done = c.follow((p) => patches.push(p), t.signal);
  first.push({ type: 'ready', cursor: '10', members: [] });
  await flush();
  first.disconnect(Error('lost'));
  await ready.promise;
  await flush();
  assert.equal(patches.at(-1).online, false);
  next.push({ type: 'ready', cursor: '213', members: [] });
  next.push({ type: 'message', message: message(214) });
  next.push({ type: 'message', message: message(215) });
  await flush();
  assert.deepEqual(
    next.requests.filter(([k]) => k === 'poll').map(([, d]) => d.since),
    ['10', '110', '210'],
  );
  assert.deepEqual(
    patches.flatMap((p) => p.messages ?? []),
    Array.from({ length: 205 }, (_, i) => message(i + 11)),
  );
  assert.equal(patches.findLast((p) => p.online != null).online, true);
  next.push({ type: 'ended' });
  await done;
  assert.equal(patches.at(-1).online, false);
  assert.match(patches.at(-1).problem, /已结束/);
});

test('另一窗口接管后停止重连，忽略迟到的补齐结果和断线通知', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const peer = fakePeer(10);
  let connections = 0;
  const c = await joinGuest(
    async () => {
      connections++;
      return peer;
    },
    id,
    '甲',
  );
  const poll = Promise.withResolvers();
  peer.call = () => poll.promise;
  const patches = [];
  const done = c.follow((patch) => patches.push(patch), t.signal);
  peer.push({ type: 'ready', cursor: '11', members: [] });
  await flush();
  peer.push({ type: 'replaced' });
  peer.disconnect(Error('closed'));
  poll.resolve({ messages: [message(11)] });
  await flush();
  t.mock.timers.tick(5000);
  await flush();
  assert.equal(connections, 1);
  assert.equal(peer.signal.aborted, true);
  assert.equal(patches.length, 1);
  assert.equal(patches[0].online, false);
  assert.match(patches[0].problem, /另一窗口/);
  await done;
  await assert.rejects(c.call('leave'), { code: 'offline' });
});

test('服务器身份变化时不重放加入，发送应答丢失时只查原回执', async () => {
  const peer = fakePeer();
  await assert.rejects(
    joinGuest(async () => peer, id, '甲', { serverId: 'old', secret: 'x' }),
    { code: 'forbidden' },
  );
  assert.equal(peer.requests.length, 0);
  const c = await joinGuest(async () => peer, id, '甲');
  const calls = [];
  peer.call = async (action, d) => {
    calls.push([action, d.requestId]);
    if (action === 'receipt') return message(1);
    throw Object.assign(Error('lost'), { code: 'unknown' });
  };
  assert.deepEqual(await c.call('send', { requestId: 'test' }), message(1));
  assert.deepEqual(calls, [
    ['send', 'test'],
    ['receipt', 'test'],
  ]);
});

test('在补齐过程中主动离开，即使历史查询迟到也不再修改页面', async () => {
  const peer = fakePeer(10);
  const c = await joinGuest(async () => peer, id, '甲');
  const poll = Promise.withResolvers();
  peer.call = () => poll.promise;
  const patches = [];
  const ctrl = new AbortController();
  const done = c.follow((p) => patches.push(p), ctrl.signal);
  peer.push({ type: 'ready', cursor: '11', members: [] });
  peer.push({ type: 'message', message: message(12) });
  await flush();
  ctrl.abort();
  poll.resolve({ messages: [message(11)] });
  await done;
  await flush();
  assert.deepEqual(patches, []);
});

test('历史检索只在慢请求期间拉取索引进度，切页同时取消检索和进度', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const requests = [];
  const lookup = Promise.withResolvers();
  let progressSignal;
  const call = async (action, data, signal) => {
    requests.push(action);
    if (action === 'history.progress') {
      progressSignal = signal;
      return { indexed: 3, total: 7 };
    }
    if (data.q === '快') return [];
    signal.addEventListener('abort', () => lookup.reject(signal.reason), { once: true });
    return lookup.promise;
  };
  const reported = [];
  const controller = new AbortController();
  const search = (q) =>
    searchHistory(call, { q }, controller.signal, (indexed, total) => reported.push([indexed, total]));
  await search('快');
  t.mock.timers.tick(600);
  assert.deepEqual(requests, ['history.search']);
  const pending = search('慢');
  t.mock.timers.tick(499);
  assert.deepEqual(requests, ['history.search', 'history.search']);
  t.mock.timers.tick(1);
  await flush();
  assert.deepEqual(reported, [[3, 7]]);
  controller.abort();
  await assert.rejects(pending, { name: 'AbortError' });
  assert.ok(progressSignal.aborted);
  t.mock.timers.tick(2000);
  assert.deepEqual(requests, ['history.search', 'history.search', 'history.progress']);
});

test('上传和下载沿用同一连接，附件发帖确认丢失时复用请求号查回执', async () => {
  const peer = fakePeer();
  const c = await joinGuest(async () => peer, id, '甲');
  const actions = [];
  const file = { id: 'upload-001', name: '接口.md', size: 5 };
  const params = { requestId: 'attachment-message', files: [file.id], text: '' };
  peer.call = async (action, data) => {
    actions.push([action, data]);
    if (action === 'fileStart') return { id: file.id };
    if (action === 'send') throw Object.assign(Error('lost'), { code: 'unknown' });
    if (action === 'receipt') return { ...message(1), files: [file] };
    return { data: 'aGVsbG8' };
  };
  const upload = await c.call('fileStart', { name: file.name, size: file.size });
  await c.call('filePut', { id: upload.id, index: 0, data: 'aGVsbG8' });
  const sent = await c.call('send', params);
  assert.deepEqual(sent.files, [file]);
  assert.deepEqual(await c.call('fileGet', { id: sent.files[0].id, index: 0 }), { data: 'aGVsbG8' });
  assert.deepEqual(
    actions.map(([op]) => op),
    ['fileStart', 'filePut', 'send', 'receipt', 'fileGet'],
  );
  assert.deepEqual(actions[3][1], { requestId: params.requestId });
});

// HTMLDialogElement.close() queues the close event. It may reach a reused
// dialog after another group's settings have already started loading.
test('切群后上一个弹窗的关闭事件不会取消新群设置，真正关闭时仍会取消请求', async () => {
  const modal = new EventTarget();
  const requests = [];
  let view;
  modal.querySelector = () => view;
  modal.querySelectorAll = () => [];
  const open = (roomId) =>
    library({
      modal,
      room: { title: roomId, roomId },
      lobby: { worker: { detail: '已暂停' } },
      tab: 'settings',
      local: true,
      h: String,
      show() {
        if (view) view.isConnected = false;
        view = { isConnected: true, innerHTML: '' };
        modal.open = true;
      },
      async call(action, params, signal) {
        assert.equal(action, 'knowledge.search');
        requests.push(signal);
        await flush();
        return { maintainers: [] };
      },
    });
  const first = open('甲群');
  const previous = view;
  modal.open = false;
  const second = open('乙群');
  modal.dispatchEvent(new Event('close'));
  await Promise.all([first, second]);
  assert.equal(requests[0].aborted, true);
  assert.equal(previous.innerHTML, '');
  assert.equal(requests[1].aborted, false);
  assert.match(view.innerHTML, /群号 乙群/);
  assert.match(view.innerHTML, /我同意并启用后台摘要/);
  modal.open = false;
  modal.dispatchEvent(new Event('close'));
  assert.equal(requests[1].aborted, true);
});
