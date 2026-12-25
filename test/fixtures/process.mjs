import assert from 'node:assert/strict';
import { once } from 'node:events';

export const running = (child) => child?.pid && child.exitCode === null && child.signalCode === null;

export async function stopped(child, action, name) {
  if (!child?.pid) return;
  if (!running(child)) {
    assert.equal(child.exitCode, 0, `${name} exit before shutdown, signal ${child.signalCode}`);
    return;
  }
  const closed = once(child, 'close');
  const started = Date.now();
  // Subscribe before sending quit so that an immediate exit cannot be missed.
  // Starting a second instance on Windows can block spawn itself. That time
  // belongs to the request, not to the running application's shutdown.
  try {
    await action();
  } catch (error) {
    if (running(child)) child.kill();
    await closed.catch(() => {});
    throw error;
  }
  const requested = Date.now() - started;
  let expired = false;
  const timer = setTimeout(() => {
    expired = true;
    child.kill();
  }, 15000);
  try {
    const [code, signal] = await closed;
    const elapsed = Date.now() - started;
    assert.equal(
      code,
      0,
      `${name} exit after ${elapsed} ms, request ${requested} ms, signal ${signal}, timer expired ${expired}`,
    );
  } finally {
    clearTimeout(timer);
  }
}

export async function cleanup(failure, steps) {
  const errors = failure ? [failure] : [];
  for (const step of steps) {
    try {
      await step();
    } catch (error) {
      errors.push(error);
    }
  }
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) {
    throw new AggregateError(errors, 'Desktop test and cleanup failures', { cause: errors[0] });
  }
}
