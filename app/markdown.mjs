import MarkdownIt from 'markdown-it';

// Both the preview and received messages use this renderer. No input becomes raw HTML.
const md = new MarkdownIt({ html: false, breaks: true, linkify: true, maxNesting: 24 });
const { escapeHtml } = md.utils;
const rules = md.renderer.rules;
md.linkify.set({ fuzzyLink: false, fuzzyEmail: false });
const safeLink = (href) => {
  if (!/^https?:\/\//i.test(href)) return false;
  try {
    const url = new URL(href);
    return !!url.hostname && !url.username && !url.password;
  } catch {
    return false;
  }
};

rules.link_open = (tokens, i, options, env) => {
  const href = tokens[i].attrGet('href');
  // Filter at the final output step so an invalid destination isn't reparsed as a partial URL.
  const tail = tokens[i + 3]?.content || '';
  env.inert = !safeLink(href) || (tokens[i].markup === 'linkify' && /^:[^\s/]*@/.test(tail));
  if (env.inert) return '<span>';
  const title = tokens[i].attrGet('title');
  const hint = title ? ' title="' + escapeHtml(title) + '"' : '';
  return '<a href="' + escapeHtml(href) + '"' + hint + ' target="_blank" rel="noopener noreferrer">';
};
rules.link_close = (tokens, i, options, env) => (env.inert ? '</span>' : '</a>');
// Show the image description without contacting its origin.
rules.image = (tokens, i) =>
  '<span class="md-alt">〔图片 · ' + escapeHtml(tokens[i].content || '未加载') + '〕</span>';

// Only decorate ordinary text tokens, leaving URLs, inline code and fenced code intact.
rules.text = (tokens, i) =>
  escapeHtml(tokens[i].content).replace(
    /(^|[\s，。？！：、；（(])(@[\p{L}\p{N}][\p{L}\p{N}._-]*)/gu,
    '$1<span class="md-mention">$2</span>',
  );

rules.fence = rules.code_block = (tokens, i) => {
  const { info, content } = tokens[i];
  const language = info.trim().split(/\s+/, 1)[0];
  if (language.toLowerCase() === 'mermaid') {
    return (
      '<div class="md-code md-diagram"><div class="md-codebar"><span>Mermaid</span>' +
      '<button type="button" data-do="diagram-toggle" hidden>源码</button>' +
      '<button type="button" data-do="codecopy">复制代码</button></div>' +
      '<div class="diagram-note" role="status">正在绘图…</div>' +
      '<button type="button" data-do="diagram-open" aria-label="放大图表" title="点击放大图表" hidden></button>' +
      '<pre tabindex="0"><code>' +
      escapeHtml(content) +
      '</code></pre></div>\n'
    );
  }
  const name = /^[\w+.#-]{1,30}$/.test(language) ? language : '代码';
  return (
    '<div class="md-code"><div class="md-codebar"><span>' +
    name +
    '</span><button type="button" data-do="codecopy">复制代码</button></div>' +
    '<pre tabindex="0"><code>' +
    escapeHtml(content) +
    '</code></pre></div>\n'
  );
};

rules.list_item_open = (tokens, i, options, env, renderer) => {
  const inline = tokens[i + 2];
  const text = inline?.children?.[0];
  const box =
    tokens[i + 1]?.type === 'paragraph_open' &&
    inline?.type === 'inline' &&
    text?.type === 'text' &&
    /^\[([ xX])\](?:[ \t]+|$)/.exec(text.content);
  if (!box) return renderer.renderToken(tokens, i, options);
  text.content = text.content.slice(box[0].length);
  return '<li class="md-task"><input type="checkbox" disabled' + (box[1] === ' ' ? '' : ' checked') + '>';
};

rules.table_open = () => '<div class="md-table" tabindex="0"><table>\n';
rules.table_close = () => '</table></div>\n';
// Inline styles are blocked by Tongpin's CSP. Convert Markdown alignment to static classes.
for (const tag of ['th', 'td']) {
  rules[tag + '_open'] = (tokens, i) => {
    const alignment = /^text-align:(left|right|center)$/.exec(tokens[i].attrGet('style'));
    return alignment ? '<' + tag + ' class="md-' + alignment[1] + '">' : '<' + tag + '>';
  };
}

export function renderMarkdown(text) {
  const source = String(text ?? '');
  try {
    return '<div class="markdown">' + md.render(source).trim() + '</div>';
  } catch {
    // A malformed message must not prevent the rest of the room from rendering.
    return '<div class="markdown">' + escapeHtml(source).replace(/\r?\n/g, '<br>') + '</div>';
  }
}
