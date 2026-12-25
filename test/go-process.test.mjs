import test from 'node:test';
import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { cleanup, stopped } from './fixtures/process.mjs';

function processFixture() {
  const child = Object.assign(new EventEmitter(), { pid: 1, exitCode: null, signalCode: null });
  child.close = (code, signal = null) => {
    child.exitCode = code;
    child.signalCode = signal;
    child.emit('close', code, signal);
  };
  child.kill = () => child.close(null, 'SIGTERM');
  return child;
}

test('退出指令尚未送达时不能杀掉桌面，指令返回前退出也能收取退出码', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const child = processFixture();
  await stopped(
    child,
    async () => {
      t.mock.timers.tick(18470);
      assert.equal(child.signalCode, null);
      child.close(0);
    },
    'desktop',
  );
  assert.equal(child.exitCode, 0);
});

test('退出指令送达后仍然检查超时和异常退出码', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const child = processFixture();
  const done = stopped(child, async () => {}, 'desktop');
  await Promise.resolve();
  t.mock.timers.tick(14999);
  assert.equal(child.signalCode, null);
  t.mock.timers.tick(1);
  await assert.rejects(done, /timer expired true/);
  assert.equal(child.signalCode, 'SIGTERM');
  const failed = processFixture();
  await assert.rejects(
    stopped(failed, () => failed.close(1), 'desktop'),
    /desktop exit/,
  );
});

test('退出请求失败时保留原错误并回收测试进程', async () => {
  const child = processFixture();
  const request = new Error('quit failed');
  await assert.rejects(
    stopped(child, () => Promise.reject(request), 'desktop'),
    (e) => e === request,
  );
  assert.equal(child.signalCode, 'SIGTERM');
});

test('桌面清理错误不会遮盖原始失败，后续清理仍会执行', async () => {
  const primary = new Error('settings');
  const secondary = new Error('quit');
  let last = false;
  await assert.rejects(
    cleanup(primary, [() => Promise.reject(secondary), () => (last = true)]),
    (e) => e.cause === primary && e.errors[0] === primary && e.errors[1] === secondary,
  );
  assert.ok(last);
  await assert.rejects(cleanup(primary, []), (e) => e === primary);
});

test('清理开始前进程已异常关闭时保留退出原因，正常关闭可再次清理', async () => {
  const child = processFixture();
  const send = () => assert.fail('已退出的进程不能再发指令');
  child.close(null, 'SIGTERM');
  await assert.rejects(stopped(child, send, 'desktop'), /SIGTERM/);
  child.close(1);
  await assert.rejects(stopped(child, send, 'desktop'), /desktop exit/);
  child.close(0);
  await stopped(child, send, 'desktop');
});
