// Isolated V2 backup, recovery, ownership and summary administration.
import test from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID, createHash } from 'node:crypto';
import { execFile, spawn } from 'node:child_process';
import { once } from 'node:events';
import { cp, mkdtemp, readFile, readdir, rm, stat, writeFile } from 'node:fs/promises';
import { createInterface } from 'node:readline';
import { promisify } from 'node:util';
import { tmpdir } from 'node:os';
import { isAbsolute, join } from 'node:path';
import { b64, identity, restoreKey } from '../app/wire.mjs';
import { connect } from '../app/go-wire.mjs';

const { TONGPIN_ADMIN: admin, TONGPIN_GO_SERVER: server } = process.env;
const run = promisify(execFile);
// Administrative commands must work without a Node executable on PATH.
const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => k.toUpperCase() !== 'PATH'));
env.PATH = '';

async function command(action, source, options = {}, expected) {
  const args = [action, '--source', source];
  for (const [key, value] of Object.entries(options)) args.push('--' + key, value);
  const { stdout, code = 0 } = await run(admin, args, {
    windowsHide: true,
    timeout: 90000,
    env,
  }).catch((err) => {
    if (!Number.isInteger(err.code)) throw err;
    return err;
  });
  const result = JSON.parse(stdout);
  assert.equal(result.action, action);
  assert.equal(result.ok, !expected, action + ' ' + JSON.stringify(result.issues));
  assert.equal(code, expected ? 1 : 0);
  if (expected)
    assert.ok(
      result.issues.some((issue) => issue.code === expected),
      JSON.stringify(result.issues),
    );
  return result;
}

async function serve(dir, check) {
  const proc = spawn(server, ['--data', dir, '--ip', '127.0.0.1', '--port', '0', '--stdin-control'], {
    stdio: ['pipe', 'pipe', 'inherit'],
    windowsHide: true,
  });
  const lines = createInterface({ input: proc.stdout });
  const closed = once(proc, 'close');
  try {
    const [line] = await Promise.race([
      once(lines, 'line', { signal: AbortSignal.timeout(60000) }),
      closed.then(() => assert.fail('test server exited before listening')),
    ]);
    const { address } = JSON.parse(line);
    assert.match(address, /^127\.0\.0\.1:\d+$/);
    await check('http://' + address);
  } finally {
    if (proc.pid && proc.exitCode === null) {
      proc.stdin.end('quit\n');
      const timer = setTimeout(() => proc.kill(), 20000);
      try {
        assert.equal((await closed)[0], 0, 'test server did not stop cleanly');
      } finally {
        clearTimeout(timer);
      }
    }
  }
}

async function treeHash(dir) {
  const hash = createHash('sha256');
  for (const path of (await readdir(dir, { recursive: true })).sort()) {
    const file = join(dir, path);
    hash.update(path);
    try {
      hash.update(await readFile(file));
    } catch (err) {
      if (err.code !== 'EISDIR') throw err;
    }
  }
  return hash.digest('hex');
}

test(
  'V2 群主核验、停写备份、恢复和摘要重建',
  {
    skip:
      ![admin, server].every((p) => p && isAbsolute(p)) && '需提供 TONGPIN_ADMIN、TONGPIN_GO_SERVER 绝对路径',
    timeout: 900000,
  },
  async (t) => {
    const root = await mkdtemp(join(tmpdir(), '同频 切换演练-'));
    t.after(() => rm(root, { recursive: true, force: true, maxRetries: 4 }));
    const [fresh, checkpoint, cold, preserved, recovery, rebuild] = [
      '新端',
      '切换点',
      '无写入副本',
      '新增写入保全',
      '恢复演练',
      '重建前',
    ].map((name) => join(root, name));
    const account = (name) => {
      const secret = identity();
      return { name, secret, publicKey: b64(restoreKey(secret).publicKey) };
    };
    const owner = account('甲');
    const member = account('乙');
    let group, ended, original;
    await serve(fresh, async (origin) => {
      const create = async (title) => {
        const peer = await connect('', owner.secret, origin);
        const { roomId } = await peer.call('create', { title, name: owner.name });
        return { id: roomId, peer: await connect(roomId, owner.secret, origin) };
      };
      ended = await create('已结束的群');
      await ended.peer.call('endRoom');
      const room = await create('备份演练');
      group = room.id;
      const client = room.peer;
      const guest = await connect(group, member.secret, origin);
      const { uid } = await guest.call('join', { name: member.name });
      await client.call('knowledge.review', { action: 'maintain', uid, enabled: true });
      original = await client.call('send', { text: '原始记录', requestId: randomUUID() });
      await client.call('summary.request');
      const abort = new AbortController();
      try {
        await new Promise((resolve, reject) => {
          client.subscribe(
            (event) => {
              if (event.type === 'ready') resolve();
            },
            reject,
            AbortSignal.any([abort.signal, t.signal]),
          );
        });
        const device = randomUUID();
        const { offer: id, lease } = await client.call('worker.heartbeat', { device, available: true });
        const token = { id, lease, device };
        await client.call('job.claim', token);
        const note = { text: '原始记录', sourceIds: [original.id] };
        await client.call('job.complete', {
          ...token,
          result: {
            batchNotes: [note],
            currentSummary: { progress: [note], actions: [], openQuestions: [] },
            knowledgeCandidates: [{ ...note, title: '待保留的知识' }],
            fileRefs: [],
          },
        });
      } finally {
        abort.abort();
      }
    });
    const point = (result) => result.groups.find((item) => item.id === group);
    const initial = await command('audit', fresh);
    assert.equal(point(initial).lastId, original.id);
    assert.equal(point(initial).through, 1);
    assert.equal(point(initial).knowledge, 1);
    assert.equal(initial.groups.find((g) => g.id === ended.id).ended, true);
    await command('verify-owner', fresh, {
      group,
      'public-key': owner.publicKey,
    });
    await command('verify-owner', fresh, { group, 'public-key': member.publicKey }, 'owner_mismatch');
    await command('pause', fresh, { group });
    const frozen = await command('backup', fresh, { target: checkpoint });
    assert.deepEqual((await command('verify', checkpoint)).groups, frozen.groups);
    const checkpointHash = await treeHash(checkpoint);
    await command('restore', checkpoint, { target: cold });
    // No worker or assistant is connected at the cutover point.
    await serve(cold, async (origin) => {
      await command('pause', cold, { group }, 'in_use');
      await command('audit', cold, {}, 'in_use');
      await command('backup', cold, { target: join(root, '占用中') }, 'in_use');
      const closed = await connect(ended.id, owner.secret, origin);
      await assert.rejects(closed.call('join', { name: owner.name }), { code: 'ended' });
    });
    const clean = await command('diff', cold, { baseline: checkpoint });
    assert.equal(clean.changes.equal, true);
    assert.deepEqual(clean.groups, frozen.groups);
    const damaged = join(root, '损坏备份');
    const partial = join(root, '未完成的恢复');
    await cp(checkpoint, damaged, { recursive: true });
    await writeFile(join(damaged, 'manifest.json'), '{}');
    await command('verify', damaged, {}, 'verify_failed');
    await command('restore', damaged, { target: partial }, 'restore_failed');
    await assert.rejects(stat(partial), { code: 'ENOENT' });

    const requestId = randomUUID();
    const payload = Buffer.from('试点后新版本');
    let message;
    await serve(fresh, async (origin) => {
      const client = await connect(group, owner.secret, origin);
      const joined = await client.call('join', { name: owner.name });
      assert.equal(joined.owner, true);
      assert.equal(joined.cursor, '1');
      assert.equal((await client.call('summary.get')).paused, true);
      const file = await client.call('fileStart', {
        name: '试点记录.txt',
        size: payload.length,
      });
      await client.call('filePut', {
        id: file.id,
        index: 0,
        data: payload.toString('base64url'),
      });
      const post = {
        requestId,
        text: '切换后新增消息',
        files: [file.id],
        replyTo: original.id,
      };
      message = await client.call('send', post);
      assert.equal((await client.call('send', post)).id, message.id);
      assert.equal(message.cursor, '2');
    });
    const snapshot = await command('backup', fresh, { target: preserved });
    assert.deepEqual((await command('verify', preserved)).groups, snapshot.groups);
    const change = (await command('diff', fresh, { baseline: checkpoint })).changes;
    assert.equal(change.equal, false);
    assert.equal(change.groups.length, 1);
    const [{ before, after }] = change.groups;
    for (const field of ['messages', 'files', 'receipts']) assert.equal(after[field], before[field] + 1);
    assert.equal(after.lastId, message.id);
    assert.equal(after.through, before.through);
    await command('restore', checkpoint, { target: fresh }, 'target_exists');
    assert.deepEqual((await command('audit', fresh)).groups, snapshot.groups);
    await command('restore', preserved, { target: recovery });
    assert.deepEqual((await command('audit', recovery)).groups, snapshot.groups);
    t.diagnostic('新增写入已保全，拒绝旧快照覆盖。消息、文件、回执均新增 1，暂停未阻止聊天');

    await command('resume', recovery, { group });
    await serve(recovery, async (origin) => {
      const client = await connect(group, owner.secret, origin);
      await client.call('join', { name: owner.name });
      const receipt = await client.call('receipt', { requestId });
      assert.equal(receipt.id, message.id);
      assert.equal(receipt.replyTo, original.id);
      const part = await client.call('fileGet', {
        id: receipt.files[0].id,
        index: 0,
      });
      assert.deepEqual(Buffer.from(part.data, 'base64url'), payload);
      assert.equal((await client.call('summary.get')).paused, false);
      await client.call('summary.request');
      // Three different synthetic devices fail the same batch. No model is called.
      const controller = new AbortController();
      try {
        await new Promise((resolve, reject) => {
          client.subscribe(
            (event) => {
              if (event.type === 'ready') resolve();
            },
            reject,
            AbortSignal.any([controller.signal, t.signal]),
          );
        });
        for (let i = 0; i < 3; i++) {
          const device = randomUUID();
          const { offer: id, lease } = await client.call('worker.heartbeat', {
            device,
            available: true,
          });
          assert.ok(id && lease);
          await client.call('job.claim', { device, id, lease });
          await client.call('job.fail', { device, id, lease });
        }
      } finally {
        controller.abort();
      }
    });
    const blocked = await command('status', recovery);
    assert.equal(blocked.summaries[group].job.failures, 3);
    await command('retry', recovery, { group });
    assert.equal((await command('status', recovery)).summaries[group].job.failures, 0);
    await command('retry', recovery, { group }, 'conflict');
    await command('pause', recovery, { group });
    await command('rebuild', recovery, { group, target: checkpoint }, 'target_exists');
    const reset = await command('rebuild', recovery, {
      group,
      target: rebuild,
    });
    const prior = await command('verify', rebuild);
    assert.ok(point(prior).through > 0);
    assert.equal(point(reset).through, 0);
    assert.equal(point(reset).revisions, 0);
    assert.equal((await command('status', recovery)).summaries[group].paused, true);
    for (const key of ['messages', 'receipts', 'files', 'bytes', 'knowledge', 'maintainers', 'lastId'])
      assert.equal(point(reset)[key], point(prior)[key]);
    assert.deepEqual(
      reset.groups.find((g) => g.id === ended.id),
      frozen.groups.find((g) => g.id === ended.id),
    );
    assert.equal(await treeHash(checkpoint), checkpointHash);
    t.diagnostic('摘要三次失败后重试成功，重建后保留知识、维护人、消息、回执和另一群');
  },
);
