// This fixture receives only executables already compared with a fresh
// production build by tools/pack/windows.mjs. It never runs an installer.
import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { existsSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';

const run = promisify(execFile);

export async function portable(exe, work) {
  const home = join(work, '桌面试用');
  const file = (name) => existsSync(join(home, name));
  const options = {
    env: {
      SystemRoot: process.env.SystemRoot,
      WINDIR: process.env.SystemRoot,
      PATH: join(process.env.SystemRoot, 'System32'),
      TEMP: work,
      TMP: work,
      USERPROFILE: work,
      APPDATA: work,
      LOCALAPPDATA: work,
      TONGPIN_HOME: home,
    },
    cwd: work,
    windowsHide: true,
  };
  const app = spawn(exe, ['--data', home], { ...options, stdio: ['ignore', 'inherit', 'inherit'] });
  const stopped = once(app, 'close');
  try {
    await once(app, 'spawn');
    const ready = Date.now() + 60000;
    while (!file('assistant-instance.dat') || !file('WebView2/EBWebView')) {
      assert.equal(app.exitCode, null, '免安装版意外退出');
      assert(Date.now() < ready, '免安装版未就绪');
      await delay(150);
    }
    assert(!file('WebView2/EBWebView/DevToolsActivePort'), '交付程序打开了调试端口');
    const query = run(exe, ['--data', home, '--tongpin-list'], {
      ...options,
      timeout: 15000,
      env: { ...options.env, CODEX_THREAD_ID: randomUUID() },
    });
    await assert.rejects(query, (e) => e.code === 1 && /未绑定/.test(e.stderr));
    await run(exe, ['--data', home, '--quit'], { ...options, timeout: 15000 });
    const timer = setTimeout(() => app.kill(), 30000);
    try {
      assert.equal((await stopped)[0], 0, '免安装版未正常退出');
    } finally {
      clearTimeout(timer);
    }
    assert(!file('assistant-instance.dat') && file('profiles.dat'), '实例未清理或未保存用户资料');
    assert(!file('.agents') && !file('summary-tmp'), '无授权时启用了助手或摘要');
  } finally {
    if (app.pid && app.exitCode === null && app.signalCode === null) app.kill();
    await stopped;
  }
  console.log('PASS 免安装包在中文路径下启动、查询未绑定状态并正常退出');
}

export async function exercise(exes, work) {
  await portable(exes.desktop, work);
  if (!exes.server && !exes.admin) return;
  const { stdout } = await run(
    process.execPath,
    ['--test', 'test/go-pilot.test.mjs'],
    {
      cwd: resolve(import.meta.dirname, '../..'),
      windowsHide: true,
      timeout: 600000,
      env: {
        ...process.env,
        TEMP: work,
        TMP: work,
        TONGPIN_GO_SERVER: exes.server,
        TONGPIN_ADMIN: exes.admin,
      },
    },
  ).catch((error) => {
    if (error.stdout) console.error(error.stdout.trim());
    throw error;
  });
  console.log(stdout.trim());
}
