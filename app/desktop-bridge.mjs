import { bytes } from './wire.mjs';

// The desktop bundle is served by Wails. The browser bundle has no native runtime.
export async function connectDesktop(onSnapshot, onError) {
  const { Call, Events } = await import('/wails/runtime.js');
  async function invoke(op, data = {}, key = '') {
    const result = await Call.ByName(
      'tongpin.local/lan/internal/desktop.Bridge.Execute',
      op,
      key,
      JSON.stringify(data),
    );
    if (result.code) throw Object.assign(Error(result.message), { code: result.code });
    return result.value;
  }

  // Subscribe before reading. A missing revision is harmless because every
  // invalidation fetches a complete sidebar and the active room's latest page.
  let seen = 0,
    requested = 0,
    reading = false;
  async function refresh(revision = 1) {
    requested = Math.max(requested, revision);
    if (reading) return;
    reading = true;
    try {
      do {
        const next = await invoke('state');
        if (next.revision <= seen) break;
        seen = next.revision;
        onSnapshot(next);
      } while (requested > seen);
    } catch (e) {
      onError(e.message);
      setTimeout(() => refresh(requested), 1200);
    } finally {
      reading = false;
    }
  }

  let writing = Promise.resolve();
  function draft(key, text) {
    writing = writing.then(() => invoke('draft', { text }, key)).catch((e) => onError(e.message));
  }
  return {
    start() {
      Events.On('desktop:changed', (event) => {
        const revision = Number(event.data);
        if (revision > seen) void refresh(revision);
      });
      return refresh();
    },
    draft,
    async call(op, data, key, signal) {
      if (['select', 'home', 'quit', 'leave', 'endRoom'].includes(op)) await writing;
      signal?.throwIfAborted();
      const value = await invoke(op, data, key);
      signal?.throwIfAborted();
      return value;
    },
    async pick(images) {
      const items = await invoke('pick', { images });
      const files = [];
      try {
        for (const { token, name, size, type } of items ?? []) {
          const chunks = [];
          for (let offset = 0; offset < size; offset += 262144) {
            const chunk = bytes(await invoke('read', { token, index: chunks.length }));
            if (chunk.length !== Math.min(262144, size - offset)) throw Error('附件读取不完整，请重新选择。');
            chunks.push(chunk);
          }
          files.push(new File(chunks, name, { type }));
        }
        return files;
      } finally {
        for (const { token } of items ?? []) await invoke('drop', { token });
      }
    },
  };
}
