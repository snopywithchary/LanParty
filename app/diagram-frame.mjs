// This entry point runs only in the opaque, sandboxed diagram document.
// It never receives chat credentials, member metadata or a link to a room.
import mermaid from 'mermaid';

mermaid.initialize({
  startOnLoad: false,
  securityLevel: 'strict',
  suppressErrorRendering: true,
  htmlLabels: false,
  flowchart: { htmlLabels: false, useMaxWidth: false },
  maxTextSize: 4100,
  maxEdges: 300,
  fontFamily: '"Segoe UI", "Microsoft YaHei", "PingFang SC", sans-serif',
  theme: 'base',
  themeVariables: {
    primaryColor: '#f1eeff',
    primaryBorderColor: '#8069df',
    primaryTextColor: '#242039',
    secondaryColor: '#e1f7f3',
    tertiaryColor: '#f3f5fb',
    lineColor: '#635e80',
    actorBkg: '#f1eeff',
    actorBorder: '#8069df',
    actorTextColor: '#242039',
    signalColor: '#635e80',
    signalTextColor: '#242039',
    fontSize: '16px',
  },
});

async function draw(source) {
  if (typeof source !== 'string' || !source.trim() || source.length > 4100) return {};
  // Keep the renderer offline. Configuration directives could change the
  // renderer or request CSS, icons and external images from untrusted input.
  if (/%%\s*\{|^\s*config\s*:|\bimg\s*:\s*['"]?(?:https?:|\/\/)|@import\b/im.test(source))
    return { blocked: true };
  const work = document.createElement('div');
  document.body.append(work);
  try {
    const { svg } = await mermaid.render('tongpinDiagram', source, work);
    if (svg.length > 2_000_000) return {};
    const doc = new DOMParser().parseFromString(svg, 'image/svg+xml');
    const figure = doc.documentElement;
    if (figure.localName !== 'svg' || doc.querySelector('parsererror,script,iframe,object,embed')) return {};
    const vb = figure.viewBox.baseVal;
    if (!(vb.width > 0 && vb.height > 0 && vb.width <= 30000 && vb.height <= 30000)) return {};
    // Explicit intrinsic dimensions make a responsive SVG readable in an img.
    figure.removeAttribute('style');
    figure.setAttribute('width', String(Math.ceil(vb.width)));
    figure.setAttribute('height', String(Math.ceil(vb.height)));
    return { svg: new XMLSerializer().serializeToString(figure) };
  } catch {
    return {};
  } finally {
    work.remove();
  }
}

window.addEventListener(
  'message',
  (e) => {
    if (e.source !== window.parent || window === window.parent || !e.ports[0]) return;
    const port = e.ports[0];
    port.onmessage = async ({ data }) => port.postMessage(await draw(data));
    port.postMessage({ ready: true });
  },
  { once: true },
);
