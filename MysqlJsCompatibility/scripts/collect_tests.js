'use strict';

const path = require('node:path');
const { spawnSync } = require('node:child_process');

const projectRoot = path.resolve(__dirname, '..');
const runnerPath = path.join(projectRoot, 'test', 'compatibility.test.js');
const result = spawnSync(
  process.execPath,
  ['--test', '--test-reporter=spec', runnerPath],
  {
    cwd: projectRoot,
    encoding: 'utf8',
    env: { ...process.env, MYSQLJS_COLLECT_ONLY: '1' },
  },
);

process.stdout.write(result.stdout || '');
process.stderr.write(result.stderr || '');
process.exitCode = result.status ?? 1;
