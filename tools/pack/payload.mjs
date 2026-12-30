// Build only from explicit binaries and generated licences. Never copy an
// application directory, a module cache or a desktop's working directory.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readFileSync,
  readdirSync,
  realpathSync,
  writeFileSync,
} from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { icons, mayHaveCertificate, syncGoSymbols, versionInfo } from './resources.mjs';

export const root = resolve(import.meta.dirname, '../..');
export const version = JSON.parse(readFileSync(join(root, 'package.json'))).version;
assert.match(version, /^\d+\.\d+\.\d+$/);

export function run(command, args, options = {}) {
  return execFileSync(command, args, {
    encoding: 'utf8',
    windowsHide: true,
    timeout: 180000,
    ...options,
  }).trim();
}

export function source(path) {
  const info = lstatSync(path);
  assert(
    info.isFile() && info.size && !relative(path, realpathSync.native(path)),
    '文件缺失、为空或经过重定向 ' + path,
  );
  return readFileSync(path);
}

export const digest = (bytes) => createHash('sha256').update(bytes).digest('hex');

export const tools = join(root, 'build-tools');
const localGo = join(tools, 'proactive-check/go');
const go = process.env.GOEXE || (existsSync(localGo) ? join(localGo, 'bin/go.exe') : 'go');
const goEnv = (key) => run(go, ['env', key], { env: { ...process.env, GOTOOLCHAIN: 'local' } });
const localCache = join(tools, 'go-work/pkg/mod');

function notice(label, dir) {
  const names = readdirSync(dir)
    .filter((n) => /^(?:licen[cs]e|patents|notice|copying)(?:[.-].*)?$/i.test(n))
    .sort();
  assert(
    names.some((n) => /^(?:licen[cs]e|copying)/i.test(n)),
    '缺少许可证 ' + label,
  );
  return names
    .map((n) => '\n---- ' + label + ' / ' + n + ' ----\n' + source(join(dir, n)).toString('utf8'))
    .join('\n');
}

export function goInfo(exe, component) {
  const cache = process.env.GOMODCACHE || (existsSync(localCache) ? localCache : goEnv('GOMODCACHE'));
  const output = run(go, ['version', '-m', exe]);
  const toolchain = output.split(/\r?\n/)[0].split(': ').at(-1);
  assert.match(toolchain, /^go1\.\d+(?:\.\d+)?$/);
  assert.equal(output.match(/^\s*path\t(\S+)/m)?.[1], 'tongpin.local/lan/cmd/tongpin-' + component);
  for (const setting of ['GOOS=windows', 'GOARCH=amd64', 'CGO_ENABLED=0', '-trimpath=true']) {
    assert(output.includes('build\t' + setting), '非生产构建 ' + component + ' ' + setting);
  }
  if (component === 'desktop') assert.match(output, /build\s+-tags=production\s/);
  const modules = [...output.matchAll(/^\s*dep\t(\S+)\t(\S+)/gm)]
    .filter(([, name]) => name !== 'tongpin.local/lan')
    .map(([, name, v]) => name + '@' + v);
  if (component !== 'desktop')
    assert(!modules.some((n) => /wails|webview2/i.test(n)), '无界面程序含桌面依赖');
  const sdk = [
    goEnv('GOROOT'),
    localGo,
    join(cache, 'golang.org', 'toolchain@v0.0.1-' + toolchain + '.windows-amd64'),
  ].find(
    (d) =>
      existsSync(join(d, 'VERSION')) && readFileSync(join(d, 'VERSION'), 'utf8').split(/\s/)[0] === toolchain,
  );
  assert(sdk, '缺少 Go 运行时许可 ' + toolchain);
  return {
    runtime: { toolchain, modules },
    notices: [
      notice(toolchain, sdk),
      ...modules.map((m) =>
        notice(
          m,
          join(
            cache,
            m.replace(/[A-Z]/g, (c) => '!' + c.toLowerCase()),
          ),
        ),
      ),
    ].join('\n'),
  };
}

// The desktop ships two private files. No global installation or npm at runtime.
export function stageACP(dir) {
  assert.equal(process.platform, 'win32');
  assert.equal(process.arch, 'x64');
  assert.match(process.versions.node, /^24\./, '桌面包请使用 Windows x64 Node.js 24 构建');
  const host = realpathSync.native(process.execPath);
  const base = join(import.meta.dirname, 'acp');
  const lock = JSON.parse(source(join(base, 'package-lock.json')));
  const id = '@agentclientprotocol/codex-acp';
  const entry = join(base, 'node_modules', id, 'dist/index.js');
  assert(existsSync(entry), '请先执行 npm ci --prefix tools/pack/acp --omit=optional --ignore-scripts');
  const code = source(entry);
  const adapter = lock.packages['node_modules/' + id].version;
  // The pinned distribution is bundled ESM. The host always supplies CODEX_PATH.
  assert.equal(adapter, '2.18.0');
  assert.equal(
    digest(code),
    '7ea64affa5f661e208d8a13edc14283d557331ccc0ca0f67daa721d1e787301f',
    'ACP 入口与锁定版本不一致',
  );
  const node = source(host);
  const licenses = [
    '---- Node.js ' + process.version + ' ----\n' + source(join(dirname(host), 'LICENSE')).toString('utf8'),
  ];
  for (const [key, dep] of Object.entries(lock.packages)) {
    if (!key || dep.optional || key.startsWith('node_modules/@openai/')) continue;
    const location = join(base, key);
    const pkg = JSON.parse(source(join(location, 'package.json')));
    assert.equal(pkg.version, dep.version, 'ACP 依赖版本不匹配 ' + key);
    licenses.push(notice(pkg.name + '@' + pkg.version, location));
  }
  mkdirSync(join(dir, 'acp'));
  writeFileSync(join(dir, 'acp/node.exe'), node, { flag: 'wx' });
  writeFileSync(join(dir, 'acp/codex-acp.mjs'), code, { flag: 'wx' });
  return {
    notices: licenses.join('\n'),
    info: {
      adapter: id,
      version: adapter,
      node: process.version,
      hostSHA256: digest(node),
      entrySHA256: digest(code),
    },
  };
}

const notes = {
  desktop:
    '双击 Tongpin.exe，输入已部署的同频 Go 服务端地址。需要 Microsoft Edge WebView2 运行时。首次迁移旧群时请核对服务端身份。\n关闭窗口后程序驻留托盘。升级前请从托盘退出。卸载会保留当前用户数据。项目助手已内置 ACP 适配器和专用 Node.js。请保留 acp 子目录，使用已登录的本机 Codex。\n安装版和免安装版使用相同的本机资料，请勿同时运行。',
  server:
    '请使用同一 Windows 账户和独立的新数据目录。PowerShell 7 本机启动示例\n.\\tongpin-server.exe --ip 127.0.0.1 --port 7799 --data D:\\TongpinServerData\n在可信局域网部署时将地址改为本机内网 IPv4。按 Ctrl+C 正常停止。\n请使用 V2 数据目录。切换或升级前请停止写入并备份。请勿单独移走数据库或密钥。',
  admin:
    '在当前目录打开 PowerShell 7，运行 .\\tongpin-admin.exe --version 核对版本。\n本工具仅管理 V2 数据目录，不需要 Node.js。停止服务后再做审计、备份或恢复。详见同目录《Windows 离线管理与恢复.md》。',
};

export async function prepare(bin, staging, desktopOnly = false) {
  const result = {};
  const entries = [];
  const license = source(join(root, 'LICENSE'));
  const descriptions = {
    desktop: '同频 LAN 桌面版',
    server: '同频 LAN 独立服务端',
    admin: '同频 LAN 离线管理工具',
  };
  for (const [component, folder] of [
    ['desktop', 'Tongpin'],
    ['server', 'Tongpin-Server'],
    ['admin', 'Tongpin-Admin'],
  ]) {
    if (desktopOnly && component !== 'desktop') continue;
    const dir = join(staging, folder);
    mkdirSync(dir, { recursive: true });
    const input = 'tongpin-' + component + '.exe';
    const name = component === 'desktop' ? 'Tongpin.exe' : input;
    const exe = join(dir, name);
    const bytes = source(join(bin, input));
    writeFileSync(exe, bytes, { flag: 'wx' });
    entries.push({
      path: exe,
      version,
      certificate: mayHaveCertificate(bytes),
      resources: [
        { type: 16, id: 1, data: versionInfo(version, name, descriptions[component]).toString('base64') },
        ...(component === 'desktop' ? icons(source(join(root, 'assets/app.ico'))) : []),
      ],
    });
    const { runtime, notices } = goInfo(exe, component);
    let extra = '';
    if (component === 'admin') {
      const guide = source(join(root, 'docs/Windows 离线管理与恢复.md')).toString('utf8');
      writeFileSync(join(dir, 'Windows 离线管理与恢复.md'), guide);
    } else {
      extra = source(join(root, 'cmd', 'tongpin-' + component, 'web', 'THIRD-PARTY.txt')).toString('utf8');
      assert(extra.includes('---- mermaid ') && extra.includes('---- markdown-it '), '网页依赖许可不完整');
      assert(source(exe).includes(Buffer.from(extra)), '请以当前网页资源重新构建 ' + input);
    }
    let acp;
    if (component === 'desktop') {
      const bundle = stageACP(dir);
      acp = bundle.info;
      extra += '\n' + bundle.notices;
    }
    const nsis =
      component === 'desktop'
        ? source(process.env.NSIS_COPYING || join(tools, 'nsis/compiler/COPYING')).toString('utf8')
        : '';
    writeFileSync(
      join(dir, 'THIRD-PARTY.txt'),
      'Tongpin LAN ' +
        version +
        ' / ' +
        component +
        '\n' +
        notices +
        '\n' +
        extra +
        (nsis ? '\n---- NSIS (installer) ----\n' + nsis : ''),
    );
    writeFileSync(
      join(dir, '使用说明.txt'),
      '\ufeff同频 LAN ' +
        version +
        ' · Windows x64\r\n\r\n' +
        notes[component].replaceAll('\n', '\r\n') +
        '\r\n',
    );
    writeFileSync(join(dir, 'LICENSE.txt'), license);
    result[component] = { folder, dir, name, runtime, input, original: digest(bytes), acp };
  }
  run('pwsh.exe', ['-NoLogo', '-NoProfile', '-Command', '& $env:TONGPIN_RESOURCE_SCRIPT'], {
    env: { ...process.env, TONGPIN_RESOURCE_SCRIPT: join(import.meta.dirname, 'resources.ps1') },
    input: Buffer.from(JSON.stringify(entries)).toString('base64'),
  });
  for (const [component, { dir, name, input, runtime, original }] of Object.entries(result)) {
    const exe = join(dir, name);
    const before = source(join(bin, input)),
      after = source(exe);
    assert.equal(digest(before), original, '打包期间输入程序发生变化');
    if (syncGoSymbols(before, after)) writeFileSync(exe, after);
    assert.deepEqual(goInfo(exe, component).runtime, runtime, '写入资源后 Go 元数据不匹配');
  }
  return result;
}
