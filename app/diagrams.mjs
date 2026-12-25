// Load Mermaid lazily. The renderer is separate from the chat document and
// sends back only static image data on a private MessageChannel.
let frame,
  port,
  active,
  previewTimer,
  queued = Promise.resolve();
const cache = new Map();
let cacheSize = 0;

function stopFrame() {
  port?.close();
  frame?.remove();
  frame = port = null;
  active?.({ unavailable: true });
}

export function clearDiagrams() {
  clearTimeout(previewTimer);
  stopFrame();
  cache.clear();
  cacheSize = 0;
}

function request(source) {
  return new Promise((resolve) => {
    const timeout = setTimeout(stopFrame, 12000);
    active = (result) => {
      clearTimeout(timeout);
      active = null;
      resolve(result);
    };
    if (port) {
      port.postMessage(source);
      return;
    }
    const channel = new MessageChannel();
    port = channel.port1;
    port.onmessage = ({ data }) => {
      if (port !== channel.port1) return;
      if (data?.ready) port.postMessage(source);
      else active?.(data || {});
    };
    frame = document.createElement('iframe');
    frame.className = 'diagram-frame';
    frame.title = '图表渲染器';
    frame.setAttribute('sandbox', 'allow-scripts');
    frame.setAttribute('aria-hidden', 'true');
    frame.tabIndex = -1;
    frame.src = '/diagram.html';
    frame.onload = () => {
      if (port === channel.port1) frame.contentWindow.postMessage('init', '*', [channel.port2]);
    };
    document.body.append(frame);
  });
}

function remember(source, result) {
  cache.set(source, result);
  cacheSize += result.url?.length || 0;
  while (cache.size > 64 || cacheSize > 8 * 1024 * 1024) {
    const first = cache.keys().next().value;
    cacheSize -= cache.get(first).url?.length || 0;
    cache.delete(first);
  }
}

function failed(panel, text) {
  const note = panel.querySelector('.diagram-note');
  note.textContent = text;
  note.hidden = false;
  panel.querySelector('pre').hidden = false;
  panel.querySelector('[data-do=diagram-toggle]').hidden = true;
  panel.querySelector('[data-do=diagram-open]').hidden = true;
}

async function draw(panel) {
  if (!panel.isConnected) return;
  const source = panel.querySelector('code').textContent;
  let result = cache.get(source);
  if (!result) {
    const data = await request(source);
    if (!panel.isConnected) return;
    if (data.unavailable) return failed(panel, '图表组件暂时不可用，已显示源码。');
    result =
      typeof data.svg === 'string' && data.svg.startsWith('<svg') && data.svg.length <= 2000000
        ? { url: 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(data.svg) }
        : {
            error: data.blocked
              ? '图表包含外部资源或自定义配置，已显示源码。'
              : '暂时无法绘图，请检查 Mermaid 语法。',
          };
    remember(source, result);
  }
  if (!result.url) return failed(panel, result.error);
  const img = new Image();
  img.className = 'diagram-image';
  img.alt = 'Mermaid 图表，点击放大';
  img.src = result.url;
  await img.decode();
  if (!panel.isConnected) return;
  const log = document.querySelector('#log');
  const atBottom = log && log.scrollHeight - log.clientHeight - log.scrollTop < 90;
  const opener = panel.querySelector('[data-do=diagram-open]');
  opener.replaceChildren(img);
  opener.hidden = false;
  panel.querySelector('.diagram-note').hidden = true;
  panel.querySelector('pre').hidden = true;
  panel.querySelector('[data-do=diagram-toggle]').hidden = false;
  if (atBottom) log.scrollTop = log.scrollHeight;
}

// Preserve each unchanged diagram, including its source toggle, while editing
// the surrounding Markdown or appending messages to a room.
export function reuseDiagrams(container) {
  const prior = new Map();
  for (const panel of container.querySelectorAll('.md-diagram:has(.diagram-image)')) {
    const key = panel.querySelector('code').textContent;
    if (!prior.has(key)) prior.set(key, []);
    prior.get(key).push(panel);
  }
  return prior;
}

export function hydrateDiagrams(container, prior, preview = false) {
  const panels = [];
  for (const panel of container.querySelectorAll('.md-diagram')) {
    const source = panel.querySelector('code').textContent;
    const match = prior.get(source)?.shift();
    if (match) panel.replaceWith(match);
    else panels.push(panel);
  }
  function enqueue() {
    // Start at the bottom of the chat so recent messages are rendered first.
    for (const panel of panels.reverse()) {
      queued = queued.then(() => draw(panel)).catch(() => failed(panel, '图表加载失败，已显示源码。'));
    }
  }
  if (!preview) return enqueue();
  clearTimeout(previewTimer);
  if (panels.length) previewTimer = setTimeout(enqueue, 180);
}

export function toggleDiagram(button) {
  const panel = button.closest('.md-diagram');
  const pre = panel.querySelector('pre');
  pre.hidden = !pre.hidden;
  panel.querySelector('[data-do=diagram-open]').hidden = !pre.hidden;
  button.textContent = pre.hidden ? '源码' : '图表';
}
