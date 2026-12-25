import { b64, box, bytes, identity, restoreKey, unbox } from './wire.mjs';

const failure = (code, message) => Object.assign(new Error(message), { code });
const offline = () => failure('offline', '与群服务端的连接已断开。');

async function request(url, options, signal, timeoutMs = 25000) {
  const timeout = AbortSignal.timeout(timeoutMs);
  const response = await fetch(url, {
    ...options,
    cache: 'no-store',
    redirect: 'error',
    signal: signal ? AbortSignal.any([timeout, signal]) : timeout,
  });
  if (!response.ok) throw offline();
  return response.json();
}

// Reconnect with the same per-group secret, but always fetch a fresh endpoint
// key and time offset. A server restart invalidates previously sealed packets.
export async function connect(roomId, secret, origin = location.origin) {
  const base = new URL(origin);
  if (!['http:', 'https:'].includes(base.protocol)) throw offline();
  const info = await request(new URL('/v1/info', base)).catch(() => {
    throw offline();
  });
  if (info?.version !== 2) throw failure('version', '群服务端协议版本不匹配，请升级客户端。');
  if (!info.serverId || !Number.isSafeInteger(info.time)) throw offline();
  const server = bytes(info.publicKey);
  if (server.length !== 32) throw offline();
  const skew = info.time - Date.now();
  secret ||= identity();
  const key = restoreKey(secret);
  const id = b64(key.publicKey);

  function packet(transport, action, data) {
    const body = { version: 2, id, roomId, transport, action, data, time: Date.now() + skew };
    return { id, ...box(body, server, key) };
  }

  function read(envelope, nonce, seq) {
    const result = unbox(envelope, server, key);
    if (result?.request !== nonce || result.seq !== seq) throw offline();
    return result;
  }

  async function call(action, data = {}, signal) {
    signal?.throwIfAborted();
    const body = packet('http', action, data);
    let result;
    try {
      const envelope = await request(
        new URL('/v1/rpc', base),
        {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        },
        signal,
        action === 'history.search' || action === 'history.facets' ? 120000 : undefined,
      );
      result = read(envelope, body.nonce, 1);
    } catch {
      if (action === 'send' || action === 'create')
        throw failure('unknown', '提交结果待核对，请勿重复提交。');
      signal?.throwIfAborted();
      throw offline();
    }
    if (result.code) throw failure(result.code, result.message || '群服务端拒绝了请求。');
    return result.value;
  }

  function subscribe(onEvent, onDisconnect, signal) {
    if (signal?.aborted) return;
    const url = new URL('/v1/events', base);
    url.protocol = base.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(url);
    let nonce,
      seq = 0,
      stopped = false;
    const timeout = setTimeout(() => stop(offline()), 12000);
    const cancel = () => stop();
    function stop(reason) {
      if (stopped) return;
      stopped = true;
      clearTimeout(timeout);
      signal?.removeEventListener('abort', cancel);
      ws.close();
      if (reason) onDisconnect(reason);
    }
    signal?.addEventListener('abort', cancel, { once: true });
    ws.onopen = () => {
      if (stopped) return;
      const body = packet('ws', 'subscribe', {});
      nonce = body.nonce;
      ws.send(JSON.stringify(body));
    };
    ws.onmessage = ({ data }) => {
      if (stopped) return;
      let result;
      try {
        result = read(JSON.parse(data), nonce, ++seq);
      } catch {
        return stop(offline());
      }
      if (result.code) return stop(failure(result.code, result.message));
      clearTimeout(timeout);
      onEvent(result.value);
    };
    ws.onclose = ws.onerror = () => stop(offline());
    return cancel;
  }

  return { secret, serverId: info.serverId, call, subscribe };
}
