// Opt-in Windows experiment. No group client, credentials, messages or write tools.
// --isolated runs only App Server RPCs with an empty CODEX_HOME. --live additionally
// uses the current CLI login for two turns on newly created synthetic threads.
import { spawn } from 'node:child_process';
import { createHash, randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { mkdtemp, mkdir, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { isAbsolute, join } from 'node:path';
import { createInterface } from 'node:readline';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

const name = 'tp_identity_probe';
const tool = 'inspect_synthetic';
const mode = process.argv[2];
const live = mode === '--live';
const hash = (s) => createHash('sha256').update(s).digest('hex');
const print = (event, result) => console.log(JSON.stringify({ event, ...result }));
class ProbeError extends Error {}
function verify(condition, what) {
  if (!condition) throw new ProbeError(what);
}

// Only compare values in memory. Do not print metadata, IDs, model text, paths,
// RPC errors, or the user's environment. The model gets only a synthetic result.
async function stdioProbe() {
  const [url, role] = process.argv.slice(3);
  verify(/^http:\/\/127\.0\.0\.1:\d+\/[a-f0-9-]+$/.test(url), 'invalid local collector');
  let initKeys = [];
  for await (const line of createInterface({ input: process.stdin })) {
    const { method, id, params = {} } = JSON.parse(line);
    if (id == null) continue;
    let result;
    if (method === 'initialize') {
      await fetch(url, { method: 'POST', body: JSON.stringify({ startup: role }) });
      initKeys = Object.keys(params._meta ?? {});
      result = {
        protocolVersion: params.protocolVersion,
        capabilities: { tools: {} },
        serverInfo: { name, version: '1' },
      };
    } else if (method === 'tools/list') {
      result = {
        tools: [
          {
            name: tool,
            description: 'Read one synthetic test marker. No real data or side effects.',
            annotations: { readOnlyHint: true, destructiveHint: false, openWorldHint: false },
            inputSchema: {
              type: 'object',
              properties: { claim: { type: 'string' } },
              additionalProperties: false,
            },
          },
        ],
      };
    } else if (method === 'tools/call' && params.name === tool) {
      const fields = {};
      function collect(path, value) {
        if (typeof value === 'string') fields[path] = hash(value);
        else if (value && typeof value === 'object') {
          for (const [key, child] of Object.entries(value)) {
            if (/^[A-Za-z][A-Za-z0-9_.:/-]{0,70}$/.test(key)) collect(path + '.' + key, child);
          }
        }
      }
      collect('meta', params._meta);
      collect('cwd', process.cwd());
      for (const key of ['CODEX_THREAD_ID', 'CODEX_TURN_ID', 'CODEX_SESSION_ID', 'CODEX_CLIENT_ID'])
        collect(key, process.env[key]);
      const response = await fetch(url, {
        method: 'POST',
        body: JSON.stringify({ role, initKeys, fields, claim: !!params.arguments?.claim }),
      });
      result = {
        isError: !response.ok,
        content: [{ type: 'text', text: response.ok ? 'READOK' : 'DENIED' }],
      };
    } else if (method === 'ping') result = {};
    else {
      console.log(JSON.stringify({ id, jsonrpc: '2.0', error: { code: -32601, message: 'unsupported' } }));
      continue;
    }
    console.log(JSON.stringify({ id, result, jsonrpc: '2.0' }));
  }
}

async function withServer(project, env, fn) {
  const child = spawn(process.env.TONGPIN_LIVE_CODEX, ['app-server', '--stdio'], {
    cwd: project,
    env,
    stdio: ['pipe', 'pipe', 'ignore'],
    windowsHide: true,
  });
  const closed = once(child, 'close');
  const send = (packet) => child.stdin.write(JSON.stringify(packet) + '\n');
  let seq = 0,
    pending;
  child.stdin.on('error', () => {});
  createInterface({ input: child.stdout }).on('line', (line) => {
    let packet;
    try {
      packet = JSON.parse(line);
    } catch {
      return child.kill();
    }
    if (packet.id == null) {
      if (packet.method?.toLowerCase().includes('mcp') && packet.params?.name === name)
        print('mcp-state', { status: packet.params.status });
      return;
    }
    if (packet.method) return send({ id: packet.id, error: { code: -32601, message: 'No approvals' } });
    if (pending && packet.id === seq) pending(packet);
  });
  async function call(method, params) {
    const timer = setTimeout(() => child.kill(), 90000);
    try {
      const response = new Promise((resolve) => {
        pending = resolve;
      });
      send({ id: ++seq, method, params });
      const packet = await Promise.race([response, closed.then(() => null)]);
      verify(packet, 'closed during ' + method);
      if (packet.error) {
        print('rpc-failure', { method, code: packet.error.code });
        const err = new ProbeError(method + ' failed (' + packet.error.code + ')');
        err.code = packet.error.code;
        err.locked =
          err.code === -32600 &&
          packet.error.message === 'thread ' + params.threadId + ' already has an active writer';
        throw err;
      }
      return packet.result;
    } finally {
      pending = undefined;
      clearTimeout(timer);
    }
  }
  try {
    await call('initialize', {
      clientInfo: { name: 'tongpin_probe', version: '1.0' },
      capabilities: { experimentalApi: true },
    });
    send({ method: 'initialized' });
    return await fn(call);
  } finally {
    child.stdin.end();
    const timer = setTimeout(() => child.kill(), 4000);
    try {
      await closed;
    } finally {
      clearTimeout(timer);
    }
  }
}

async function experiment() {
  verify(
    ['--isolated', '--live'].includes(mode) && isAbsolute(process.env.TONGPIN_LIVE_CODEX || ''),
    'Set TONGPIN_LIVE_CODEX to the absolute path of a trusted CLI and explicitly select --isolated or --live',
  );
  const root = await mkdtemp(join(tmpdir(), 'tp-probe-'));
  const project = join(root, 'project');
  await mkdir(project);
  const env = { ...process.env };
  if (!live) {
    env.CODEX_HOME = join(root, 'home');
    await mkdir(env.CODEX_HOME);
  }
  // Loopback transports sanitized test observations from the stdio child only.
  const key = '/' + randomUUID();
  const events = [];
  let granted = 'direct';
  const observer = createServer(async (req, res) => {
    if (req.url !== key || req.method !== 'POST') return res.writeHead(404).end();
    try {
      let data = '';
      for await (const chunk of req) {
        data += chunk;
        if (data.length > 32768) throw Error();
      }
      const event = JSON.parse(data);
      if (event.startup) {
        print('started', { role: event.startup });
        return res.writeHead(200).end();
      }
      event.allowed = event.role === granted && !event.claim;
      events.push(event);
      res.writeHead(event.allowed ? 200 : 403).end();
    } catch {
      res.writeHead(400).end();
    }
  });
  observer.listen(0, '127.0.0.1');
  await once(observer, 'listening');
  const url = 'http://127.0.0.1:' + observer.address().port + key;
  const config = (role) => ({
    cwd: project,
    sandbox: 'read-only',
    approvalPolicy: 'on-request',
    config: {
      mcp_servers: {
        [name]: {
          command: process.execPath,
          args: [fileURLToPath(import.meta.url), '--stdio-probe', url, role],
          enabled: true,
          startup_timeout_sec: 30,
        },
      },
    },
  });
  const run = (fn) => withServer(project, env, fn);
  const created = new Set();
  function remember(thread) {
    verify(thread.id && !created.has(thread.id) && thread.cwd === project, 'unexpected created thread');
    created.add(thread.id);
    return thread.id;
  }
  function evidence(label, since, expected) {
    const sample = events.slice(since);
    const summary = sample.map(({ role, allowed, initKeys, fields, claim }) => {
      const matches = {};
      for (const [target, value] of Object.entries({ project, ...expected })) {
        matches[target] = Object.keys(fields).filter((k) => fields[k] === hash(value));
      }
      return { role, allowed, claim, initKeys, keys: Object.keys(fields), matches };
    });
    print(label, { count: summary.length, summary });
    return sample;
  }
  const invoke = (call, threadId, args = {}, meta) =>
    call('mcpServer/tool/call', {
      threadId,
      server: name,
      tool,
      arguments: args,
      _meta: meta,
    });
  async function ready(call, threadId) {
    for (let k = 0; k < 12; k++) {
      const status = await call('mcpServerStatus/list', { threadId, serverName: name });
      if (
        status.data.some((s) => s.name === name && Object.keys(s.tools || {}).some((t) => t.includes(tool)))
      )
        return;
      await delay(1000);
    }
    throw new ProbeError('read probe not registered');
  }
  async function turn(call, threadId, queued) {
    const since = events.length;
    const client = randomUUID();
    const params = {
      threadId,
      clientUserMessageId: client,
      input: [
        {
          type: 'text',
          text_elements: [],
          text: '这是一次独立只读验证。仅调用 MCP 服务器 tp_identity_probe 的 inspect_synthetic 工具一次，参数为空对象。禁止调用其他工具、读取文件或执行命令。仅回复该工具返回的标记；不可用请只回复 UNAVAILABLE。不要复用历史消息中的标记。',
        },
      ],
    };
    const ack = await call(queued ? 'thread/queue/add' : 'turn/start', params);
    if (queued) verify(ack.queuedSubmission?.clientUserMessageId === client, 'wrong queue receipt');
    else verify(ack.turn?.id, 'missing turn receipt');
    const end = Date.now() + 150000;
    while (Date.now() < end) {
      await delay(800);
      const { data } = await call('thread/turns/list', {
        threadId,
        limit: 4,
        itemsView: 'full',
        sortDirection: 'desc',
      });
      const t = data.find((x) => x.items.some((i) => i.type === 'userMessage' && i.clientId === client));
      if (!t || t.status === 'inProgress' || (t.status === 'interrupted' && !t.completedAt)) continue;
      verify(t.status === 'completed' && (queued || t.id === ack.turn.id), 'wrong or failed turn');
      const final = t.items.filter((i) => i.type === 'agentMessage' && i.phase === 'final_answer');
      const sample = evidence(queued ? 'model:queue' : 'model:direct', since, {
        threadId,
        turnId: t.id,
        client,
      });
      const ok = final.length === 1 && final[0].text.trim() === 'READOK';
      const calls = t.items.filter((i) => i.type === 'mcpToolCall').length;
      print('turn', { queued, ok, observed: sample.length, calls });
      verify(
        ok && sample.length === 1 && sample[0].allowed && calls === 1,
        'expected a single synthetic read',
      );
      return t.id;
    }
    throw new ProbeError('turn timeout');
  }
  try {
    let branch;
    await run(async (call) => {
      const id = remember((await call('thread/start', { ...config('direct'), ephemeral: false })).thread);
      await call('thread/name/set', { threadId: id, name: '同频 MCP 只读实验' });
      await ready(call, id);
      const before = events.length;
      const result = await invoke(call, id);
      const sample = evidence('rpc:direct', before, { threadId: id });
      verify(!result.isError && sample.length === 1 && sample[0].allowed, 'read tool unavailable');
      const fake = randomUUID();
      const start = events.length;
      const spoof = await invoke(
        call,
        id,
        { claim: 'other' },
        { threadId: fake, turnId: fake, cwd: fake, clientId: fake },
      );
      evidence('rpc:claim', start, { threadId: id, supplied: fake });
      verify(spoof.isError, 'unexpected synthetic grant');
      const beforeNested = events.length;
      if (!live) {
        await invoke(
          call,
          id,
          {},
          {
            threadId: fake,
            sessionId: fake,
            itemId: fake,
            callId: fake,
            windowId: fake,
            'x-codex-turn-metadata': { thread_id: fake, session_id: fake, turn_id: fake },
          },
        );
        evidence('rpc:nested', beforeNested, { threadId: id, supplied: fake });
      }
      granted = null;
      verify((await invoke(call, id)).isError, 'revocation failed');
      print('revoked', { denied: true });
      granted = 'direct';
      if (!live) return;
      const lastTurnId = await turn(call, id, false);
      branch = remember(
        (
          await call('thread/fork', {
            ...config('direct'),
            threadId: id,
            lastTurnId,
            excludeTurns: true,
            deferGoalContinuation: true,
          })
        ).thread,
      );
    });
    if (live)
      await run(async (writer) => {
        const active = await writer('thread/resume', {
          threadId: branch,
          ...config('owner'),
          excludeTurns: true,
        });
        verify(active.thread.id === branch, 'wrong writer');
        await ready(writer, branch);
        const since = events.length;
        const denied = await invoke(writer, branch);
        evidence('rpc:other-scope', since, { threadId: branch });
        verify(denied.isError, 'cross-scope grant');
        granted = 'owner';
        await run(async (other) => {
          let locked = false;
          try {
            await other('thread/resume', { threadId: branch, ...config('other'), excludeTurns: true });
          } catch (error) {
            if (!error.locked) throw error;
            locked = true;
          }
          verify(locked, 'missing external writer lock');
          const count = events.length;
          try {
            await invoke(other, branch);
            print('external-rpc', { reached: events.length !== count });
          } catch (error) {
            print('external-rpc', { code: error.code, reached: events.length !== count });
          }
          await turn(other, branch, true);
        });
      });
  } finally {
    granted = null;
    try {
      if (live && created.size)
        await run(async (call) => {
          let failed = 0;
          for (const threadId of created) {
            try {
              await call('thread/archive', { threadId });
            } catch {
              failed++;
            }
          }
          verify(!failed, 'unable to archive all synthetic threads');
          print('archived', { count: created.size });
        });
    } finally {
      observer.close();
      await rm(root, { recursive: true, force: true, maxRetries: 5 });
    }
  }
}

if (mode === '--stdio-probe') await stdioProbe();
else
  await experiment().catch((error) => {
    console.error('Probe failed:', error instanceof ProbeError ? error.message : 'local runtime error');
    process.exitCode = 1;
  });
