import test from 'node:test';
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { checkPE } from '../tools/pack/windows.mjs';
import { icons, mayHaveCertificate, syncGoSymbols, versionInfo } from '../tools/pack/resources.mjs';
import { root, source, version } from '../tools/pack/payload.mjs';

test('V2 管理包独立于旧服务端和 Node 运行时', () => {
  const manifest = JSON.parse(source(join(root, 'package.json')));
  assert.equal(manifest.dependencies['agents-party'], undefined);
  assert.doesNotMatch(source(join(root, 'THIRD-PARTY.txt')).toString('utf8'), /---- agents-party |offline migration reader/i);
  assert.ok(manifest.devDependencies.playwright);
  const payload = source(join(root, 'tools/pack/payload.mjs')).toString('utf8');
  assert.match(payload, /Tongpin-Admin/);
  assert.doesNotMatch(payload, /tools\/migration|TONGPIN_NODE_/);
  assert.match(payload, /if \(component === 'desktop'\) \{\s+const bundle = stageACP\(dir\)/);
});

test('项目声明 MIT 许可并保留独立的第三方声明', () => {
  assert.equal(JSON.parse(source(join(root, 'package.json'))).license, 'MIT');
  assert.equal(JSON.parse(source(join(root, 'package-lock.json'))).packages[''].license, 'MIT');
  const license = source(join(root, 'LICENSE')).toString('utf8');
  assert.match(license, /^MIT License\r?\n/);
  assert.match(license, /Copyright \(c\) \d{4} Tongpin LAN/);
  assert.ok(source(join(root, 'THIRD-PARTY.txt')).length);
});

test('Go 安装器只处理当前用户的桌面程序，保留旧版和用户资料', () => {
  const script = source(join(root, 'pack/go-installer.nsi')).toString('utf8');
  assert.match(script, /^RequestExecutionLevel user$/m);
  assert.match(script, /^!define LOCATION "\$LOCALAPPDATA\\Programs\\Tongpin-Go"$/m);
  assert.match(script, /VIProductVersion "\$\{VERSION\}\.0"/);
  assert.match(script, /ExecWait .*Tongpin\.exe" --quit/);
  assert.match(script, /SetShellVarContext current/);
  assert.match(script, /ReadRegStr \$0 HKCU/);
  assert.match(script, /DeleteRegKey HKCU/);
  assert.match(script, /StrCpy \$INSTDIR "\$\{LOCATION\}"/);
  assert.match(script, /!ifdef TONGPIN_DRILL[\s\S]*SilentInstall silent[\s\S]*SilentUnInstall silent/);
  assert.match(script, /ExecWait[\s\S]*CreateFileW[\s\S]*CloseHandle[\s\S]*Sleep 100/);
  assert.doesNotMatch(script, /ReadEnvStr .*TONGPIN_DRILL|GetParameters|GetOptions/);
  assert.doesNotMatch(
    script,
    /HKLM|CurrentVersion\\Run|TongpinData|RMDir\s+\/r|--data|SetShellVarContext all/i,
  );
  const names = ['Tongpin.exe', 'THIRD-PARTY.txt', '使用说明.txt', 'LICENSE.txt', 'acp\\node.exe', 'acp\\codex-acp.mjs'];
  const files = [...script.matchAll(/^\s*File "\$\{STAGE\}\\([^"]+)"/gm)].map((m) => m[1]);
  assert.deepEqual(files, names);
  const removed = [...script.matchAll(/^\s*Delete "\$INSTDIR\\([^"]+)"/gm)].map((m) => m[1]);
  assert.deepEqual(removed, [...names, 'Uninstall.exe']);
});

test('拒绝错误的 Windows 架构或图形子系统', () => {
  const pe = Buffer.alloc(256);
  pe.write('MZ');
  pe.writeUInt32LE(100, 60);
  pe.writeUInt32LE(0x4550, 100);
  pe.writeUInt16LE(0x8664, 104);
  pe.writeUInt16LE(2, 192);
  checkPE(pe, true);
  assert.throws(() => checkPE(pe, false), /子系统/);
  pe.writeUInt16LE(0x14c, 104);
  assert.throws(() => checkPE(pe, true), /x64/);
});

test('Go 组件与 npm 版本来源一致', () => {
  const command = source(join(root, 'internal/version/version.go')).toString('utf8');
  assert.equal(command.match(/var Number\s*=\s*"([^"]+)"/)?.[1], version);
});

test('版本资源、桌面图标和 PE 证书表', () => {
  const resource = versionInfo(version, 'Tongpin.exe', '同频 LAN 桌面版');
  assert.equal(resource.readUInt16LE(0), resource.length);
  for (const text of [
    'VS_VERSION_INFO',
    'FileVersion',
    'OriginalFilename',
    'ProductVersion',
    version,
    'Tongpin.exe',
    '同频 LAN 桌面版',
  ]) {
    assert(resource.includes(Buffer.from(text + '\0', 'utf16le')));
  }
  const original = source(join(root, 'assets/app.ico'));
  const images = icons(original);
  const count = original.readUInt16LE(4);
  assert.equal(images.length, count + 1);
  assert.equal(images.at(-1).type, 14);
  assert.equal(Buffer.from(images.at(-1).data, 'base64').length, 6 + 14 * count);
  assert.throws(() => icons(original.subarray(0, original.length - 1)));
  const pe = Buffer.alloc(256);
  pe.writeUInt32LE(64, 60);
  pe.writeUInt32LE(0x4550, 64);
  pe.writeUInt16LE(0x20b, 88);
  assert.equal(mayHaveCertificate(pe), false);
  pe.writeUInt32LE(1024, 232);
  assert.equal(mayHaveCertificate(pe), true);
});

test('资源写入后只同步已验证移动的 Go 符号表，保留签名和输入文件', () => {
  const pe = Buffer.alloc(1024);
  pe.writeUInt32LE(64, 60);
  pe.writeUInt32LE(0x4550, 64);
  pe.writeUInt16LE(1, 70);
  pe.writeUInt32LE(512, 76);
  pe.writeUInt16LE(240, 84);
  pe.writeUInt16LE(0x20b, 88);
  pe.write('.symtab', 328);
  pe.writeUInt32LE(4, 344);
  pe.writeUInt32LE(512, 348);
  pe.writeUInt32LE(4, 512);
  const moved = Buffer.from(pe);
  moved.writeUInt32LE(768, 348);
  moved.writeUInt32LE(4, 768);
  assert(syncGoSymbols(pe, moved));
  assert.equal(moved.readUInt32LE(76), 768);
  assert.equal(pe.readUInt32LE(76), 512);
  moved[768] = 0;
  assert.throws(() => syncGoSymbols(pe, moved), /程序节/);
  pe.writeUInt32LE(800, 232);
  assert.equal(syncGoSymbols(pe, Buffer.from(pe)), false);
  assert.throws(() => syncGoSymbols(pe, moved), /签名/);
});
