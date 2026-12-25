import { b64, bytes } from './wire.mjs';
const CHUNK = 256 * 1024,
  MAX = 50 * 1024 * 1024;
const picture = (f) => /^image\/(png|jpeg|webp|gif)$/.test(f.type);
const size = (n) =>
  n < 1024 ? n + ' B' : n < 1048576 ? (n / 1024).toFixed(1) + ' KB' : (n / 1048576).toFixed(1) + ' MB';
export function createMedia({ call, download, changed, toast, show, ic, h }) {
  const $ = (s) => document.querySelector(s);
  const chat = $('.chat'),
    tray = $('#fileTray'),
    draft = $('#draft');
  const downloads = new Map(),
    urls = new Map(),
    files = new Map();
  const pending = [];
  let disposed = false,
    uploading = false,
    cancelled = false;
  function check() {
    if (cancelled) throw Error('传输已取消');
  }
  function render() {
    tray.hidden = !pending.length;
    tray.innerHTML = pending
      .map(
        ({ file, url }, i) =>
          '<div class="picked">' +
          (url ? '<img src="' + url + '" alt="">' : ic('FileText', 24)) +
          '<span title="' +
          h(file.name) +
          '"><b>' +
          h(file.name) +
          '</b><small>' +
          size(file.size) +
          '</small></span>' +
          '<button type="button" class="tiny" title="移除附件" data-unpick="' +
          i +
          '">' +
          ic('X', 15) +
          '</button></div>',
      )
      .join('');
    changed();
  }
  function select(list) {
    if (uploading || disposed) return;
    for (const file of list) {
      if (pending.length >= 6) {
        toast('一条消息最多 6 个附件。');
        break;
      }
      if (pending.reduce((sum, x) => sum + x.file.size, 0) + file.size > MAX) {
        toast('附件合计最多 50 MB。');
        continue;
      }
      const url = picture(file) ? URL.createObjectURL(file) : null;
      pending.push({ file, url });
    }
    render();
    draft.focus();
  }
  for (const input of [$('#fileInput'), $('#imageInput')])
    input.onchange = () => {
      select(input.files);
      input.value = '';
    };
  tray.onclick = (e) => {
    const btn = e.target.closest('[data-unpick]');
    if (!btn || uploading) return;
    const entry = pending.splice(Number(btn.dataset.unpick), 1)[0];
    if (entry.url) URL.revokeObjectURL(entry.url);
    render();
  };
  chat.addEventListener('paste', (e) => {
    if (!e.clipboardData?.files?.length) return;
    e.preventDefault();
    select(e.clipboardData.files);
  });
  const drag = (e) => e.dataTransfer?.types?.includes('Files');
  chat.ondragover = (e) => {
    if (drag(e)) {
      e.preventDefault();
      chat.classList.add('dragging');
    }
  };
  chat.ondragleave = (e) => {
    if (!chat.contains(e.relatedTarget)) chat.classList.remove('dragging');
  };
  chat.ondrop = (e) => {
    e.preventDefault();
    chat.classList.remove('dragging');
    select(e.dataTransfer.files);
  };
  $('#cancelUpload').onclick = () => {
    cancelled = true;
  };
  function clear() {
    for (const { url } of pending.splice(0)) if (url) URL.revokeObjectURL(url);
    if (!disposed) render();
  }
  async function send(data, selection) {
    const pending = selection.map((file) => ({ file }));
    if (!pending.length) return call('send', data);
    const ids = [];
    const progress = $('#uploadStatus'),
      status = $('#uploadStatus span');
    let total = pending.reduce((a, x) => a + x.file.size, 0),
      sent = 0;
    uploading = true;
    cancelled = false;
    progress.hidden = false;
    try {
      for (const { file } of pending) {
        check();
        status.textContent = '正在上传 ' + file.name;
        const { id } = await call('fileStart', { name: file.name, size: file.size, type: file.type });
        ids.push(id);
        for (let offset = 0; offset < file.size; offset += CHUNK) {
          const buf = new Uint8Array(await file.slice(offset, offset + CHUNK).arrayBuffer());
          check();
          await call('filePut', { id, index: offset / CHUNK, data: b64(buf) });
          sent += buf.length;
          status.textContent =
            '正在上传 ' + ids.length + '/' + pending.length + ' · ' + Math.floor((sent * 100) / total) + '%';
        }
      }
      check();
      const result = await call('send', { ...data, files: ids });
      return result;
    } catch (error) {
      await Promise.allSettled(ids.map((id) => call('fileDrop', { id })));
      throw error;
    } finally {
      uploading = false;
      cancelled = false;
      progress.hidden = true;
    }
  }

  // Both the chat and history use the same group-scoped file handles, cache
  // and lazy image loader. Opening a result never accepts a URL from the message.
  function prepare(f) {
    if (!f || !/^[\w-]{22}$/.test(f.id) || !Number.isSafeInteger(f.size) || f.size < 0 || f.size > MAX)
      return null;
    files.set(f.id, f);
    const preview = picture(f)
      ? `<button type="button" class="picture" title="查看大图" data-view="${f.id}"><img data-picture="${f.id}" alt="${h(f.name)}"></button>`
      : '';
    return { preview };
  }
  function markup(list) {
    if (!list?.length) return '';
    const html = list
      .map((f) => {
        const info = prepare(f);
        if (!info) return '';
        return (
          '<div class="file-card">' +
          info.preview +
          '<button class="fetch" data-download="' +
          f.id +
          '" title="下载 ' +
          h(f.name) +
          '">' +
          ic(picture(f) ? 'Image' : 'FileText', 21) +
          '<span><b>' +
          h(f.name) +
          '</b><small>' +
          size(f.size) +
          '</small></span>' +
          ic('Download', 17) +
          '</button></div>'
        );
      })
      .join('');
    return '<div class="attachments">' + html + '</div>';
  }
  function obtain(f) {
    if (urls.has(f.id)) return Promise.resolve(urls.get(f.id));
    if (downloads.has(f.id)) return downloads.get(f.id);
    const job = (async () => {
      const chunks = [];
      for (let offset = 0; offset < f.size; offset += CHUNK) {
        if (disposed) throw Error('已离开群聊');
        const { data } = await call('fileGet', { id: f.id, index: offset / CHUNK });
        const buf = bytes(data);
        if (buf.length !== Math.min(CHUNK, f.size - offset)) throw Error('文件传输不完整，请重试。');
        chunks.push(buf);
        for (const t of chat.querySelectorAll('.fetch[data-download="' + f.id + '"] small'))
          t.textContent = Math.floor(((offset + buf.length) * 100) / f.size) + '%';
      }
      if (disposed) throw Error('已离开群聊');
      const url = URL.createObjectURL(
        new Blob(chunks, { type: picture(f) ? f.type : 'application/octet-stream' }),
      );
      urls.set(f.id, url);
      return url;
    })().finally(() => {
      downloads.delete(f.id);
      for (const t of chat.querySelectorAll('.fetch[data-download="' + f.id + '"] small'))
        t.textContent = size(f.size);
    });
    downloads.set(f.id, job);
    return job;
  }
  async function open(id, view) {
    const f = files.get(id);
    if (!f) return;
    if (download && !(view && picture(f))) return download(f);
    const url = await obtain(f);
    if (view && picture(f)) {
      show(
        '查看图片',
        '<img class="large-image" src="' +
          url +
          '" alt="' +
          h(f.name) +
          '"><div class="buttons"><span class="file-label">' +
          h(f.name) +
          '</span><span class="spacer"></span><button type="button" class="secondary" data-download="' +
          id +
          '">' +
          ic('Download', 16) +
          '下载</button></div>',
        true,
      );
      return;
    }
    const a = document.createElement('a');
    a.download = f.name;
    a.href = url;
    document.body.append(a);
    a.click();
    a.remove();
    if (!picture(f)) {
      urls.delete(id);
      setTimeout(() => URL.revokeObjectURL(url), 30000);
    }
  }
  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        const img = entry.target;
        if (!entry.isIntersecting || !img.isConnected) continue;
        observer.unobserve(img);
        const f = files.get(img.dataset.picture);
        if (!f) continue;
        obtain(f)
          .then((url) => {
            if (!disposed && img.isConnected) img.src = url;
          })
          .catch(() => {
            img.alt = '点击重试加载图片';
          });
      }
    },
    { root: chat, rootMargin: '120px' },
  );
  function hydrate() {
    observer.disconnect();
    for (const img of chat.querySelectorAll('[data-picture]')) {
      const url = urls.get(img.dataset.picture);
      if (url) {
        if (img.src !== url) img.src = url;
      } else observer.observe(img);
    }
    let cached = 0;
    for (const [id, url] of Array.from(urls).reverse()) {
      cached += files.get(id)?.size || 0;
      if (cached > 96 * 1024 * 1024 && !document.querySelector('dialog[open] .large-image')) {
        URL.revokeObjectURL(url);
        urls.delete(id);
      }
    }
  }
  return {
    send,
    select,
    clear,
    selection: () => pending.map((x) => x.file),
    open,
    prepare,
    markup,
    hydrate,
    get count() {
      return pending.length;
    },
    dispose() {
      disposed = true;
      observer.disconnect();
      clear();
      for (const url of urls.values()) URL.revokeObjectURL(url);
      urls.clear();
      files.clear();
    },
  };
}
