import assert from 'node:assert/strict';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  renameSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import { rm } from 'node:fs/promises';
import { basename, dirname, join, relative, resolve } from 'node:path';
import { parseArgs } from 'node:util';
import { digest, prepare, root, run, source, tools, version } from './payload.mjs';

const seven = process.env.SEVENZIP || join(tools, 'nsis/seven/7z.exe');
const makensis = process.env.MAKENSIS || join(tools, 'nsis/compiler/Bin/makensis.exe');
const artifacts = {
  desktop: 'Tongpin-Portable-' + version + '-x64.zip',
  server: 'Tongpin-Server-' + version + '-x64.zip',
  admin: 'Tongpin-Admin-' + version + '-x64.zip',
  setup: 'Tongpin-Setup-' + version + '-x64.exe',
};
const sha = (path) => digest(source(path));

function files(dir) {
  const result = {};
  for (const entry of readdirSync(dir, { recursive: true, withFileTypes: true })) {
    if (entry.isDirectory()) continue;
    const path = join(entry.parentPath, entry.name);
    result[relative(dir, path).replaceAll('\\', '/')] = sha(path);
  }
  return result;
}

export function assemble(staged, out) {
  mkdirSync(out);
  for (const [key, { folder, dir }] of Object.entries(staged)) {
    run(seven, ['a', '-tzip', '-mcu=on', '-mx=5', '-mmt=2', join(out, artifacts[key]), folder], {
      cwd: dirname(dir),
    });
  }
  const dir = staged.desktop.dir;
  const size = readdirSync(dir, { recursive: true, withFileTypes: true })
    .filter((f) => f.isFile())
    .reduce((n, f) => n + statSync(join(f.parentPath, f.name)).size, 0);
  run(makensis, [
    '/V2',
    '/INPUTCHARSET',
    'UTF8',
    '/DVERSION=' + version,
    '/DSTAGE=' + dir,
    '/DICON=' + join(root, 'assets/app.ico'),
    '/DTOTALKB=' + (Math.ceil(size / 1024) + 256),
    '/DOUTPUT=' + join(out, artifacts.setup),
    join(root, 'pack/go-installer.nsi'),
  ]);
}

// Verify the payloads without installing anything or invoking an uninstaller.
export function compare(staged, out, work) {
  const unpacked = {};
  for (const [key, name] of Object.entries(artifacts)) {
    if (key !== 'setup' && !staged[key]) continue;
    const input = join(out, name),
      target = join(work, '中文 解包', key);
    run(seven, ['t', input]);
    run(seven, ['x', '-y', '-o' + target, input]);
    const actual = files(target);
    if (key === 'setup') {
      const installer = source(input);
      assert(installer.includes('asInvoker'), '安装程序没有当前用户清单');
      const known = [
        'Uninstall.exe',
        '$PLUGINSDIR/modern-wizard.bmp',
        '$PLUGINSDIR/nsDialogs.dll',
        '$PLUGINSDIR/System.dll',
      ];
      for (const extra of known) {
        assert(actual[extra], '安装器缺少 ' + extra);
        delete actual[extra];
      }
      assert.deepEqual(actual, files(staged.desktop.dir), '安装器与免安装包不一致');
      unpacked.setup = input;
    } else {
      const { folder, dir, name } = staged[key];
      const expected = Object.fromEntries(
        Object.entries(files(dir)).map(([file, hash]) => [folder + '/' + file, hash]),
      );
      assert.deepEqual(actual, expected, '解包校验失败 ' + key);
      unpacked[key] = join(target, folder, name);
    }
  }
  return unpacked;
}

function versionsAndSignatures(paths) {
  const ps = [
    "$ErrorActionPreference='Stop'",
    '$paths=ConvertFrom-Json -InputObject $env:TONGPIN_PACKAGE_FILES -AsHashtable',
    '$report=@{}',
    'foreach($key in $paths.Keys){ $f=Get-Item -LiteralPath $paths[$key]; $s=Get-AuthenticodeSignature -LiteralPath $f.FullName; ' +
      '$report[$key]=@{signature=$s.Status.ToString();fileVersion=$f.VersionInfo.FileVersion;productVersion=$f.VersionInfo.ProductVersion} }',
    'ConvertTo-Json -InputObject $report -Compress',
  ].join(';');
  const meta = JSON.parse(
    run('pwsh.exe', ['-NoLogo', '-NoProfile', '-Command', ps], {
      env: { ...process.env, TONGPIN_PACKAGE_FILES: JSON.stringify(paths) },
    }),
  );
  assert.equal(meta.setup.fileVersion, version);
  assert.equal(meta.setup.productVersion, version);
  for (const [key, info] of Object.entries(meta)) {
    assert.notEqual(info.signature, 'HashMismatch', key + ' 签名摘要不匹配');
    if (info.productVersion) assert.equal(info.productVersion, version);
  }
  return meta;
}

export function checkPE(bytes, gui) {
  assert.equal(bytes.toString('ascii', 0, 2), 'MZ');
  const pe = bytes.readUInt32LE(60);
  assert.equal(bytes.readUInt32LE(pe), 0x4550);
  assert.equal(bytes.readUInt16LE(pe + 4), 0x8664, '需要 Windows x64 可执行程序');
  assert.equal(bytes.readUInt16LE(pe + 24 + 68), gui ? 2 : 3, 'Windows 子系统不匹配');
}

function smoke(paths, work) {
  const metadata = versionsAndSignatures(paths);
  const env = {
    SystemRoot: process.env.SystemRoot,
    WINDIR: process.env.SystemRoot,
    PATH: join(process.env.SystemRoot, 'System32'),
    TEMP: work,
    TMP: work,
    USERPROFILE: work,
    LOCALAPPDATA: work,
    APPDATA: work,
    TONGPIN_HOME: join(work, '独立桌面资料'),
  };
  const invoke = (file, args) => run(file, args, { cwd: work, env, timeout: 60000 });
  for (const key of Object.keys(paths)) {
    if (key === 'setup') continue;
    checkPE(source(paths[key]), key === 'desktop');
    const output = invoke(paths[key], ['--version']);
    assert(output.split(/[^0-9.]+/).includes(version), '命令行版本不匹配 ' + key);
    metadata[key].commandVersion = output;
  }
  assert(!existsSync(env.TONGPIN_HOME), '版本查询意外创建了用户目录');
  if (paths.admin) assert(!existsSync(join(dirname(paths.admin), 'node.exe')), '管理包不应包含 Node 运行时');
  const acp = join(dirname(paths.desktop), 'acp');
  const host = join(acp, 'node.exe');
  const entry = join(acp, 'codex-acp.mjs');
  assert.equal(invoke(host, ['--version']), process.version);
  invoke(host, ['--check', entry]);
  for (const component of ['admin', 'server']) {
    if (paths[component]) assert(!existsSync(join(dirname(paths[component]), 'acp')));
  }
  return metadata;
}

function checksums(dir, names) {
  return [...names, 'release.json']
    .sort()
    .map((name) => sha(join(dir, name)) + '  ' + name + '\n')
    .join('');
}

async function main() {
  assert.equal(process.platform, 'win32', '仅支持 Windows 打包');
  const { values } = parseArgs({
    options: {
      bin: { type: 'string', default: 'out/tp-go' },
      out: { type: 'string' },
      check: { type: 'boolean' },
      exercise: { type: 'boolean' },
      'desktop-only': { type: 'boolean' },
    },
  });
  assert(values.out, '请提供 --out 独立输出目录');
  const out = resolve(values.out),
    bin = resolve(values.bin),
    parent = dirname(out);
  assert(!/[\r\n$]/.test(parent), 'NSIS 暂存路径含有特殊字符');
  if (!values.check) assert(!existsSync(out), '输出目录已存在，请使用新目录或 --check');
  mkdirSync(parent, { recursive: true });
  const work = mkdtempSync(join(parent, '.tongpin-打包-'));
  let failure;
  try {
    const dir = values.check ? out : join(work, 'publish');
    const staged = await prepare(bin, join(work, 'stage'), values['desktop-only']);
    const names = [...Object.keys(staged), 'setup'].map((key) => artifacts[key]);
    if (values.check) {
      assert.deepEqual(readdirSync(dir).sort(), [...names, 'SHA256SUMS.txt', 'release.json'].sort());
      assert.equal(
        source(join(dir, 'SHA256SUMS.txt')).toString(),
        checksums(dir, names),
        '发布文件摘要不匹配',
      );
    } else {
      assemble(staged, dir);
    }
    const unpacked = compare(staged, dir, work);
    const binaries = smoke(unpacked, work);
    if (values.exercise) {
      const { exercise } = await import('../../test/fixtures/distribution.mjs');
      await exercise(unpacked, work);
    }
    for (const [key, { runtime }] of Object.entries(staged)) Object.assign(binaries[key], runtime);
    binaries.desktop.acp = staged.desktop.acp;
    const packages = Object.fromEntries(
      names.map((name) => [name, { bytes: statSync(join(dir, name)).size, sha256: sha(join(dir, name)) }]),
    );
    if (values.check) {
      const report = JSON.parse(source(join(dir, 'release.json')));
      assert.equal(report.version, version);
      assert.deepEqual(report.packages, packages);
      assert.deepEqual(report.binaries, binaries, '程序版本、依赖或签名状态已变化');
    } else {
      writeFileSync(
        join(dir, 'release.json'),
        JSON.stringify({ version, platform: 'windows-amd64', packages, binaries }, null, 2) + '\n',
      );
      writeFileSync(join(dir, 'SHA256SUMS.txt'), checksums(dir, names));
      renameSync(dir, out);
    }
    console.log('已校验 ' + basename(out) + ' / ' + version);
    for (const [key, m] of Object.entries(binaries))
      console.log(key, m.signature, m.commandVersion || m.fileVersion);
    console.log(source(join(out, 'SHA256SUMS.txt')).toString().trim());
  } catch (error) {
    failure = error;
    throw error;
  } finally {
    assert.equal(dirname(work), parent);
    assert(basename(work).startsWith('.tongpin-打包-'));
    // WebView2 can hold files for a few seconds after the host exits.
    try {
      await rm(work, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
    } catch (error) {
      if (failure) throw new AggregateError([failure, error], '打包校验与临时目录清理均失败');
      throw error;
    }
  }
}

if (import.meta.main) await main();
