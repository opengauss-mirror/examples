'use strict';

const path = require('node:path');
const { spawnSync } = require('node:child_process');
const cases = require('../test/test_case_manifest');

const selectors = process.argv.slice(2);
if (selectors.length === 0) {
  console.error('Usage: npm run test:case -- <TC-ID|GROUP> [...]');
  process.exitCode = 2;
} else {
  const selected = cases.filter((item) => (
    selectors.includes(item.id) || selectors.includes(item.group)
  ));
  const selectedIds = new Set(selected.map((item) => item.id));
  const unknownSelectors = selectors.filter((selector) => (
    !cases.some((item) => item.id === selector || item.group === selector)
  ));

  if (unknownSelectors.length > 0) {
    console.error(`Unknown TC ID or group: ${unknownSelectors.join(', ')}`);
    process.exitCode = 2;
  } else if (selectedIds.size === 0) {
    console.error('No test cases matched the selectors.');
    process.exitCode = 2;
  } else {
    const projectRoot = path.resolve(__dirname, '..');
    const runnerPath = path.join(projectRoot, 'test', 'compatibility.test.js');
    const result = spawnSync(
      process.execPath,
      ['--test', '--test-reporter=spec', runnerPath],
      {
        cwd: projectRoot,
        encoding: 'utf8',
        env: {
          ...process.env,
          MYSQLJS_CASE_IDS: [...selectedIds].join(','),
        },
      },
    );
    process.stdout.write(result.stdout || '');
    process.stderr.write(result.stderr || '');
    process.exitCode = result.status ?? 1;
  }
}
