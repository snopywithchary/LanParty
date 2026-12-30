// Explicit Windows integration drill. Never accept or execute a release installer.
import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { rm } from 'node:fs/promises';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  realpathSync,
  rmSync,
  statSync,
  utimesSync,
  writeFileSync,
} from 'node:fs';
import { basename, dirname, join, resolve } from 'node:path';
import { setTimeout as pause } from 'node:timers/promises';
import { parseArgs } from 'node:util';
import { stageACP, digest, goInfo, root, run, source, tools, version } from '../tools/pack/payload.mjs';
import { checkPE } from '../tools/pack/windows.mjs';
import { cleanup } from './fixtures/process.mjs';

assert.equal(process.platform, 'win32');
const { values } = parseArgs({ options: { bin: { type: 'string' } } });
assert(values.bin, '请显式指定 out 内的生产构建目录，例如 --bin out/tp-go');
const out = join(root, 'out');
const input = resolve(values.bin, 'tongpin-desktop.exe');
assert.match(out, /^[a-z]:\\/i);
assert.doesNotMatch(out, /[\r\n$]/);
assert.equal(realpathSync.native(out), out);
assert(input.startsWith(out + '\\'));
const desktop = source(input);
checkPE(desktop, true);
const { notices } = goInfo(input, 'desktop');

const compiler = process.env.MAKENSIS || join(tools, 'nsis/compiler/Bin/makensis.exe');
const seven = process.env.SEVENZIP || join(tools, 'nsis/seven/7z.exe');
const work = mkdtempSync(join(out, 'NSIS 演练-'));
const at = (...parts) => join(work, ...parts);
const env = {
  SystemRoot: process.env.SystemRoot,
  WINDIR: process.env.SystemRoot,
  PATH: join(process.env.SystemRoot, 'System32'),
  TEMP: at('temp'),
  TMP: at('temp'),
  USERPROFILE: at('profile'),
  LOCALAPPDATA: at('profile/local'),
  APPDATA: at('profile/roaming'),
  TONGPIN_HOME: at('no-instance'),
};
const options = { cwd: work, env, windowsHide: true, timeout: 30000 };
// Setup starts a second desktop process to deliver --quit. Count that cold
// start separately from the installer's own 100 write/delete attempts.
const setupOptions = { ...options, timeout: 75000 };
const program = at('program');
const exe = at('program/Tongpin.exe');
const uninstall = at('program/Uninstall.exe');
const ini = at('install.ini');
const record = () => source(ini).toString('utf16le');
const hash = (file) => digest(source(file));
const appName = '同频 LAN 桌面版';
const links = [
  at('desktop', appName + '.lnk'),
  ...[appName, '退出同频', '卸载'].map((n) => at('menu', appName, n + '.lnk')),
];
const files = ['Tongpin.exe', 'THIRD-PARTY.txt', '使用说明.txt', 'LICENSE.txt', 'acp/node.exe', 'acp/codex-acp.mjs'];
const marker = at('active.marker');

function checkRoot() {
  assert.equal(dirname(work), out);
  assert.match(basename(work), /^NSIS 演练-[a-z0-9]{6}$/i);
  assert.equal(realpathSync.native(work), work);
  assert(!existsSync(env.TONGPIN_HOME));
}

// Check the preprocessor output before creating the executable. No production
// paths, registry commands, shell launches or interactive finish page allowed.
function checkExpansion(text, setup) {
  assert.doesNotMatch(
    text,
    /HKCU|HKLM|HKEY_|(?:Write|Read|Delete)Reg|\$(?:LOCALAPPDATA|APPDATA|DESKTOP|SMPROGRAMS|STARTUP|WINDIR|SYSDIR|PROFILE)|RunOnce|RMDir\s+\/r|^\s*Exec(?:Shell|\s)|MUI_FINISHPAGE_RUN|SetShellVarContext/im,
  );
  for (const line of [
    'RequestExecutionLevel user',
    'SilentInstall silent',
    'SilentUnInstall silent',
    'OutFile "' + setup + '"',
    'InstallDir "' + program + '"',
    'StrCpy $INSTDIR "' + program + '"',
    'WriteINIStr "' + ini + '"',
    'ReadINIStr $0 "' + ini + '"',
    'DeleteINISec "' + ini + '"',
  ]) {
    assert(text.includes(line), line);
  }
  assert.equal(text.match(/ReadEnvStr \$3 "TONGPIN_HOME"/g)?.length, 2);
  assert.equal(text.match(/ExecWait '"\$INSTDIR\\Tongpin\.exe" --quit' \$1/g)?.length, 2);
  assert.deepEqual(
    [...text.matchAll(/^CreateShortcut "([^"]+)"/gim)].map((m) => m[1]),
    links,
  );
  for (const match of text.matchAll(
    /^(?:CreateDirectory|Delete|RMDir|WriteINIStr|DeleteINISec|SetOutPath|WriteUninstaller) "([^"]+)"/gim,
  )) {
    const path = resolve(match[1].replace('$INSTDIR', program).replace('$TEMP', env.TEMP));
    assert(path.startsWith(work + '\\'), path);
  }
}

function compile(release) {
  const stage = at('stage-' + release);
  const setup = at('setup-' + release + '.exe');
  mkdirSync(stage);
  writeFileSync(join(stage, files[0]), desktop);
  writeFileSync(join(stage, files[1]), notices + stageACP(stage).notices);
  writeFileSync(join(stage, files[2]), release);
  writeFileSync(join(stage, files[3]), source(join(root, 'LICENSE')));
  const args = [
    '/INPUTCHARSET',
    'UTF8',
    '/OUTPUTCHARSET',
    'UTF8',
    '/DVERSION=' + release,
    '/DTOTALKB=' + Math.ceil(desktop.length / 1024),
    '/DSTAGE=' + stage,
    '/DOUTPUT=' + setup,
    '/DTONGPIN_DRILL=' + work,
    join(root, 'pack/go-installer.nsi'),
  ];
  checkExpansion(run(compiler, ['/PPO', ...args], options), setup);
  run(compiler, ['/V2', ...args], { ...options, timeout: 120000 });
  assert(source(setup).includes('asInvoker'));
  const extracted = at('unpacked-' + release);
  run(seven, ['t', setup], options);
  run(seven, ['x', '-y', '-o' + extracted, setup], options);
  for (const file of files) assert.equal(hash(join(extracted, file)), hash(join(stage, file)));
  const uninstaller = join(extracted, 'Uninstall.exe');
  assert(source(uninstaller).includes('asInvoker'));
  return { release, setup, stage, checksum: hash(setup), uninstaller: hash(uninstaller) };
}

function installed(build) {
  checkRoot();
  for (const file of files) assert.equal(hash(join(program, file)), hash(join(build.stage, file)));
  assert.equal(hash(uninstall), build.uninstaller);
  for (const path of links) source(path);
  assert(record().includes('DisplayVersion=' + build.release));
  assert(record().includes('InstallLocation=' + program));
  assert(record().includes('QuietUninstallString="' + uninstall + '" /S'));
}

function install(build, expectedStatus) {
  checkRoot();
  assert.equal(hash(build.setup), build.checksum);
  const { error, status } = spawnSync(build.setup, ['/S', '/D=' + at('ignored')], setupOptions);
  if (error) throw error;
  assert.equal(status, expectedStatus);
  assert(!existsSync(at('ignored')));
}

async function until(test, timeout) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    if (test()) return;
    await pause(50);
  }
  throw Error('等待隔离测试信号超时');
}

// Read sharing blocks upgrades. Read/write sharing allows the write probe
// to succeed but prevents deletion until Windows releases the handle.
async function lockedChange(build, operation, release) {
  const removing = operation === 'uninstall';
  const name = operation + '-' + release;
  const ready = at('ready-' + name);
  const unlock = at('unlock-' + name);
  const wait = at('wait.ini');
  const script = [
    "$ErrorActionPreference='Stop'",
    '$file=[IO.File]::Open($env:TARGET,"Open","Read",[IO.FileShare]$env:SHARE)',
    'try { [IO.File]::WriteAllText($env:READY,"ok")',
    '$deadline=[Environment]::TickCount64 + [int]$env:HOLD_MS',
    'while([Environment]::TickCount64 -lt $deadline){',
    'if([IO.File]::Exists($env:UNLOCK) -or [IO.File]::Exists($env:SIGNAL)){ break }',
    'Start-Sleep -Milliseconds 50 }',
    'Start-Sleep -Milliseconds 700 } finally { $file.Dispose() }',
  ].join('\n');
  const holder = spawn('pwsh.exe', ['-NoLogo', '-NoProfile', '-Command', script], {
    ...options,
    timeout: options.timeout + setupOptions.timeout + 10000,
    stdio: ['ignore', 'ignore', 'inherit'],
    env: {
      ...env,
      PATH: process.env.PATH,
      TARGET: exe,
      READY: ready,
      HOLD_MS: String(setupOptions.timeout + 5000),
      SHARE: removing ? 'ReadWrite' : 'Read',
      UNLOCK: unlock,
      SIGNAL: release ? wait : unlock,
    },
  });
  const done = once(holder, 'close');
  let failure;
  try {
    await until(() => existsSync(ready), options.timeout);
    const start = Date.now();
    if (removing) {
      assert.equal(hash(uninstall), build.uninstaller);
      // The launcher exits before the child in TEMP. Do not open the lock
      // counter while NSIS rewrites it. A separate file signals completion.
      const finished = at(release ? 'uninstall-finished.ini' : 'uninstall-blocked.ini');
      assert(!existsSync(finished));
      run(uninstall, ['/S'], setupOptions);
      await until(() => existsSync(finished), setupOptions.timeout - (Date.now() - start));
      assert.equal(existsSync(uninstall), !release);
      assert.equal(record().includes('[Uninstall]'), !release);
    } else {
      install(build, release ? 0 : 1);
    }
    const elapsed = Date.now() - start;
    assert(elapsed >= (release ? 600 : 9900));
    const count = Number(
      source(wait)
        .toString('ascii')
        .replaceAll('\0', '')
        .match(/attempt=(\d+)/)?.[1],
    );
    assert(release ? count >= 3 && count < 100 : count === 100, name + ' attempts ' + count);
    if (!release) assert.equal(holder.exitCode, null, 'the test lock expired early');
    console.log(operation, release ? '等待释放后成功' : '占用超时后安全中止', elapsed, 'ms', count, '次等待');
  } catch (error) {
    failure = error;
  }
  await cleanup(failure, [() => writeFileSync(unlock, 'ok'), async () => assert.equal((await done)[0], 0)]);
  rmSync(wait);
}

let failure;
try {
  checkRoot();
  for (const dir of [env.TEMP, env.APPDATA, env.LOCALAPPDATA, at('desktop'), at('menu')])
    mkdirSync(dir, { recursive: true });
  writeFileSync(ini, '\ufeff[Other]\r\nkeep=yes\r\n', 'utf16le');
  const first = compile('0.0.0');
  const next = compile(version);
  assert.equal(run(join(first.stage, 'Tongpin.exe'), ['--version'], options), version);
  console.log('隔离路径、当前用户清单和解包校验通过');
  install(first, 2);
  assert(!existsSync(program));
  writeFileSync(marker, 'ok', { flag: 'wx' });
  install(first, 0);
  installed(first);
  const saved = [at('program/用户自存.txt'), at('profile/local/TongpinData/sentinel')];
  for (const path of saved) {
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, '保留');
  }
  // Both packages use the same production build. A changed timestamp proves
  // overwrite even when the executable hashes match.
  utimesSync(exe, 946684800, 946684800);
  const before = statSync(exe).mtimeMs;
  await lockedChange(next, 'upgrade', false);
  installed(first);
  assert.equal(statSync(exe).mtimeMs, before);
  await lockedChange(next, 'upgrade', true);
  installed(next);
  assert.notEqual(statSync(exe).mtimeMs, before);
  await lockedChange(next, 'uninstall', false);
  installed(next);
  await lockedChange(next, 'uninstall', true);
  checkRoot();
  assert(record().includes('Uninstaller=' + program));
  assert.deepEqual(readdirSync(program), ['用户自存.txt']);
  assert(links.every((file) => !existsSync(file)));
  for (const path of saved) assert.equal(source(path).toString(), '保留');
  assert(record().includes('keep=yes'));
  console.log('卸载清理完成，用户文件、配置和无关登记项均保留');
} catch (error) {
  failure = error;
}
await cleanup(failure, [
  async () => {
    checkRoot();
    rmSync(marker, { force: true });
    // The uninstaller can still own its temporary executable when all
    // assertions pass. Retry transient Windows locks during cleanup.
    await rm(work, { recursive: true, force: true, maxRetries: 10, retryDelay: 150 });
    assert(!existsSync(work));
  },
]);
