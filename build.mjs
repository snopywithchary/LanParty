import { build } from 'esbuild';
import fs from 'node:fs/promises';
import { resolve, join } from 'node:path';
const targets = process.argv.slice(2);
if (targets.length > 1 || targets.some((x) => !['--go-desktop', '--go-server'].includes(x)))
  throw Error('请使用 --go-desktop 或 --go-server，省略参数时构建两端');
for (const target of targets.length ? targets : ['--go-server', '--go-desktop']) {
  const desktop = target === '--go-desktop';
  const assets = resolve(desktop ? 'cmd/tongpin-desktop/web' : 'cmd/tongpin-server/web');
  await fs.mkdir(assets, { recursive: true });
  const ui = await build({
    entryPoints: ['app/web.mjs'],
    platform: 'browser',
    target: 'es2022',
    outfile: join(assets, 'client.js'),
    define: { __TONGPIN_DESKTOP__: String(desktop) },
    external: ['/wails/runtime.js'],
    bundle: true,
    metafile: true,
    minify: true,
    legalComments: 'inline',
  });
  const assistant =
    desktop &&
    (await build({
      entryPoints: ['app/assistant-window.mjs'],
      platform: 'browser',
      target: 'es2022',
      outfile: join(assets, 'assistant.js'),
      external: ['/wails/runtime.js'],
      bundle: true,
      metafile: true,
      minify: true,
      legalComments: 'inline',
    }));
  if (desktop) await fs.copyFile('app/public/assistant.html', join(assets, 'assistant.html'));
  // This bundle is requested only when the first Mermaid diagram is shown.
  const diagrams = await build({
    entryPoints: ['app/diagram-frame.mjs'],
    platform: 'browser',
    target: 'es2022',
    outfile: join(assets, 'diagram.js'),
    bundle: true,
    metafile: true,
    minify: true,
    legalComments: 'inline',
  });
  for (const name of ['index.html', 'mark.svg', 'diagram.html'])
    await fs.copyFile(join('app/public', name), join(assets, name));
  if (desktop) await fs.copyFile('assets/app.ico', join(assets, 'app.ico'));
  const styles = await Promise.all(
    [
      'style.css',
      'markdown.css',
      'media.css',
      'history.css',
      ...(desktop ? ['group-tasks.css', 'desktop.css', 'assistant.css'] : []),
    ].map((n) => fs.readFile(join('app/public', n), 'utf8')),
  );
  await fs.writeFile(join(assets, 'style.css'), styles.join('\n'));
  const pkgs = new Set();
  for (const b of [ui, assistant, diagrams].filter(Boolean))
    for (const info of Object.values(b.metafile.outputs))
      for (const [path, meta] of Object.entries(info.inputs)) {
        const pkg = path.match(/^node_modules\/((?:.*\/node_modules\/)?(?:@[^/]+\/)?[^/]+)/)?.[1];
        if (pkg && meta.bytesInOutput) pkgs.add(pkg);
      }
  let notices = `同频 LAN · Go ${desktop ? '桌面端' : '服务端网页'}依赖\n`;
  for (const p of [...pkgs].sort()) {
    const path = 'node_modules/' + p;
    const license = (await fs.readdir(path)).find((n) => /^licen[cs]e(?:-mit)?(\.md|\.txt)?$/i.test(n));
    const meta = JSON.parse(await fs.readFile(path + '/package.json', 'utf8'));
    const licenseText = license
      ? await fs.readFile(path + '/' + license, 'utf8')
      : (await fs.readFile(path + '/README.md', 'utf8')).split(/^## License\s*$/im)[1];
    if (!licenseText) throw Error('Check license: ' + p);
    notices += '\n\n---- ' + meta.name + ' ' + meta.version + ' ----\n' + licenseText;
  }
  await fs.writeFile(join(assets, 'THIRD-PARTY.txt'), notices);
  if (!desktop) {
    const { createHash } = await import('node:crypto');
    const files = {};
    for (const file of ['index.html', 'style.css', 'mark.svg', 'client.js', 'diagram.html', 'diagram.js'])
      files[file] = createHash('sha256').update(await fs.readFile(join(assets, file))).digest('hex');
    await fs.writeFile(join(assets, 'release.json'), JSON.stringify({ api: 2, files }));
  }
  console.log('Built ' + assets + ' (bundled ' + [...pkgs].join(', ') + ')');
}
