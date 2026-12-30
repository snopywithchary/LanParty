// Run the real ACP adapter with the Go client and synthetic model.
import { spawnSync } from 'node:child_process';
import { isAbsolute } from 'node:path';
if (process.argv.includes('--live')) throw Error('Use the opt-in desktop ACP test for a real account.');
if (!isAbsolute(process.env.TP_TEST_ACP || '')) throw Error('Set TP_TEST_ACP to the trusted adapter path.');
const run = spawnSync(
  'go',
  ['test', '-mod=readonly', '-count=1', '-run', '^TestInstalledACP$', './internal/desktop/codex'],
  { stdio: 'inherit' },
);
if (run.error) throw run.error;
process.exitCode = run.status ?? 1;
