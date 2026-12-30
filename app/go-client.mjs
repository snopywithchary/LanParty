// The HTTP acknowledgement can precede older WebSocket messages. Only this
// stream advances the contiguous cursor. The UI deduplicates by message ID.
const stopped = new Set(['ended', 'replaced', 'missing', 'version', 'forbidden', 'invalid', 'taken', 'full']);
const fail = (code, message) => Object.assign(Error(message), { code });

export async function joinGuest(connect, roomId, name, saved) {
  if (!/^\d{10}$/.test(roomId)) throw Error('请输入 10 位群号。');
  name = name.trim();
  const open = async (identity, signal) => {
    const peer = await connect(roomId, identity?.secret);
    signal?.throwIfAborted();
    if (identity && peer.serverId !== identity.serverId)
      throw fail('forbidden', '服务器身份已变更，请核对地址后重新加入。');
    const data = await peer.call('join', { name }, signal);
    return { peer, data };
  };
  const { peer, data } = await open(saved);
  const identity = { roomId, name, secret: peer.secret, serverId: peer.serverId };
  let current = peer;
  let cursor = BigInt(data.cursor);

  async function call(action, params, signal) {
    const channel = current;
    if (!channel) throw fail('offline', '尚未连上群聊，请稍后重试。');
    try {
      const result = await channel.call(action, params, signal);
      if (action === 'rename') identity.name = name = result;
      return result;
    } catch (error) {
      if (action === 'send' && error.code === 'unknown') {
        const found = await channel
          .call('receipt', { requestId: params.requestId }, signal)
          .catch(() => null);
        if (found) return found;
      }
      throw error;
    }
  }

  async function catchUp(channel, target, update, signal) {
    while (cursor < target) {
      const page = await channel.call('poll', { since: String(cursor) }, signal);
      signal.throwIfAborted();
      const messages = [];
      let end = cursor;
      for (const m of page.messages ?? []) {
        const seq = BigInt(m.cursor);
        if (seq > target) break;
        if (seq !== end + 1n) throw Error('消息顺序不连续。');
        messages.push(m);
        end = seq;
      }
      if (!messages.length) throw Error('暂时无法补齐消息。');
      update({ messages });
      cursor = end;
    }
  }

  function listen(channel, update, signal) {
    const session = new AbortController();
    const active = session.signal;
    return new Promise((resolve, reject) => {
      let ready = false;
      let chain = Promise.resolve();
      let queued = 0;
      function close(error) {
        if (active.aborted) return;
        signal.removeEventListener('abort', stop);
        session.abort();
        if (error) reject(error);
        else resolve();
      }
      const stop = () => close();
      signal.addEventListener('abort', stop, { once: true });

      async function apply(event) {
        if (active.aborted) return;
        if (!ready) {
          if (event.type !== 'ready') throw fail('version', '服务器未确认订阅，请核对版本。');
          const target = BigInt(event.cursor);
          if (target < cursor) throw fail('invalid', '群记录已回退，请核对备份后重新加入。');
          await catchUp(channel, target, update, active);
          active.throwIfAborted();
          ready = true;
          update({ online: true, problem: '', members: event.members, progress: event.progress });
        } else if (event.type === 'members') {
          update({ members: event.members, progress: event.progress });
        } else if (event.type === 'discussion') {
          update({ discussion: event.discussion });
        } else if (event.type === 'message') {
          const seq = BigInt(event.message.cursor);
          if (seq <= cursor) return;
          if (seq > cursor + 1n) await catchUp(channel, seq - 1n, update, active);
          active.throwIfAborted();
          update({ messages: [event.message] });
          cursor = seq;
        }
      }

      // Serialize pushes behind the initial HTTP replay, including events
      // received while an earlier page is in flight. Reconnect on overflow.
      try {
        channel.subscribe(
          (event) => {
            if (event.type === 'ended') return close(fail('ended', '本群已结束。'));
            if (event.type === 'replaced')
              return close(fail('replaced', '此群已在另一窗口打开，请在新窗口继续。'));
            if (++queued > 1024) return close(Error('正在重新同步群消息。'));
            chain = chain.then(() => apply(event)).then(() => queued--, close);
          },
          close,
          active,
        );
      } catch (error) {
        close(error);
      }
    });
  }

  async function follow(update, signal) {
    while (!signal.aborted) {
      try {
        if (!current) {
          const next = await open(identity, signal);
          if (signal.aborted) return;
          // A rejoin snapshot may only contain the last 100 messages. Replay
          // from our own cursor up to ready.cursor on every reconnect.
          current = next.peer;
        }
        await listen(current, update, signal);
        return;
      } catch (error) {
        if (signal.aborted) return;
        current = null;
        const terminal = stopped.has(error.code);
        update({ online: false, problem: terminal ? error.message : '正在重新连接…' });
        if (terminal) return;
        await new Promise((resolve) => setTimeout(resolve, 1200));
      }
    }
  }

  return {
    identity,
    initial: { ...data, messages: data.messages ?? [], roomId, online: false, problem: '正在同步群消息…' },
    call,
    follow,
  };
}
