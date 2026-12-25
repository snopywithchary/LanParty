import test from 'node:test';
import assert from 'node:assert/strict';
import { renderMarkdown } from '../app/markdown.mjs';

test('标题、换行、强调、删除线、引用和嵌套列表共用聊天渲染器', () => {
  const html = renderMarkdown(
    '## 联调\n\n**完成**\n*稍后* ~~跳过~~\n\n> 已处理\n\n1. 采集\n   - 通道一\n2. 显示',
  );
  assert.match(html, /^<div class="markdown"><h2>联调<\/h2>/);
  assert.match(html, /<strong>完成<\/strong><br>\s*<em>稍后<\/em> <s>跳过<\/s>/);
  assert.match(html, /<blockquote>\s*<p>已处理<\/p>/);
  assert.match(html, /<ol>\s*<li>采集\s*<ul>\s*<li>通道一/);
  assert.equal(renderMarkdown(''), '<div class="markdown"></div>');
});

test('只对普通文本标记点名，保留原始邮件、行内代码和围栏代码', () => {
  const html = renderMarkdown(
    '@采集助手 请问，@ui_team-2 是否收到？ test@example.com `@函数`\n\n~~~csharp\n  string s = @"<数据>";\n  // @代码\n~~~',
  );
  assert.equal(html.match(/class="md-mention"/g)?.length, 2);
  assert.match(html, /<span class="md-mention">@ui_team-2<\/span>/);
  assert.match(html, /test@example.com <code>@函数<\/code>/);
  assert.match(html, /<span>csharp<\/span>/);
  assert.match(html, /<button type="button" data-do="codecopy">复制代码<\/button>/);
  assert.match(html, /<code>  string s = @&quot;&lt;数据&gt;&quot;;\n  \/\/ @代码\n<\/code>/);
  assert.match(renderMarkdown('    @code'), /<pre[^>]*><code>@code\n<\/code>/);
});

test('任务清单使用只读选框，表格可以横向滚动并保留对齐', () => {
  const html = renderMarkdown(
    '- [ ] 待办\n- [X] **已办**\n\n|列一|列二|列三|\n|:---|:---:|---:|\n|甲|乙|丙|',
  );
  assert.equal(html.match(/type="checkbox" disabled/g)?.length, 2);
  assert.match(html, /disabled checked><strong>已办<\/strong>/);
  assert.match(html, /<div class="md-table" tabindex="0"><table>/);
  assert.match(html, /<td class="md-left">甲<\/td>/);
  assert.match(html, /<td class="md-center">乙<\/td>/);
  assert.match(html, /<td class="md-right">丙<\/td>/);
  assert.doesNotMatch(html, / style=/);
  assert.doesNotMatch(renderMarkdown('[x] 仅文本'), /checkbox/);
});

test('常规网页链接可单击，其他协议、相对路径与隐含凭据不成为链接', () => {
  const good = renderMarkdown('[文档](https://example.org/docs)\nhttp://192.168.1.20:7799/');
  assert.equal(good.match(/target="_blank" rel="noopener noreferrer"/g)?.length, 2);
  assert.match(good, /<a href="https:\/\/example.org\/docs"/);
  assert.match(good, /<a href="http:\/\/192.168.1.20:7799\/"/);
  for (const uri of [
    'javascript:alert(1)',
    'data:text/html,obj',
    'file:///etc/',
    '/control',
    '//example.org',
    'mailto:test@example.org',
    'https://user:pass@example.org/',
    'codex://threads/new',
  ]) {
    assert.doesNotMatch(renderMarkdown('[文档](' + uri + ')'), /<a\b/i, uri);
  }
});

test('HTML、图片、围栏语言与标题均不能注入标签、事件或客户端按钮', () => {
  const html = renderMarkdown(
    '<button data-do="quit">退出</button>\n<img src="x" onerror="fail()">\n\n' +
      '![插图](https://example.org/a.png) ![<b>图</b>](https://example.org/b.png)\n\n' +
      '[标题](https://example.org "测试&quot; onclick=&quot;fail")\n\n' +
      '~~~js"><svg/onload=fail>\n</code><script>alert(1)</script>\n~~~',
  );
  assert.doesNotMatch(html, /<(?:img|svg|script|iframe|video|audio|b)\b|<[^>]+"\s+on\w+=/i);
  assert.doesNotMatch(html, /data-do="quit"|example\.org\/[ab]\.png/i);
  assert.match(html, /&lt;script&gt;/);
  assert.match(html, /md-alt[^>]*>〔图片 · 插图〕/);
  assert.equal(html.match(/<button\b/g)?.length, 1);
});

test('Mermaid 围栏支持两种标记、多个图表及未闭合实时预览，源码保持转义', () => {
  const source = [
    '```Mermaid',
    'flowchart LR',
    '  A --> B',
    '```',
    '',
    '~~~mermaid',
    'sequenceDiagram',
    'A->>B: @按钮 </code><script>oops()</script>',
  ].join('\n');
  const html = renderMarkdown(source);
  assert.equal(html.match(/class="md-code md-diagram"/g)?.length, 2);
  assert.equal(html.match(/data-do="diagram-open"/g)?.length, 2);
  assert.equal(html.match(/data-do="codecopy"/g)?.length, 2);
  assert.match(html, /A --&gt; B/);
  assert.match(html, /&lt;\/code&gt;&lt;script&gt;/);
  assert.doesNotMatch(html, /md-mention|<(script|svg|iframe|img)\b/i);
  for (const other of ['mermaid-js', 'mermaid"><script>', 'js', 'csharp'])
    assert.doesNotMatch(renderMarkdown('~~~' + other + '\nflowchart LR\n~~~'), /md-diagram|<script>/);
});
