'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const cases = require('../test_case_manifest');
const { query, withConnection } = require('../helpers/mysql');

const projectRoot = path.resolve(__dirname, '..', '..');
const runnerPath = path.join(projectRoot, 'test', 'compatibility.test.js');

function readSummary(output, childDetails) {
  function readCount(name) {
    const matches = [...output.matchAll(new RegExp(`^# ${name} (\\d+)$`, 'gm'))];
    assert.ok(
      matches.length > 0,
      `Missing TAP summary field: ${name}; child=${JSON.stringify(childDetails)}`,
    );
    return Number(matches.at(-1)[1]);
  }
  return {
    tests: readCount('tests'),
    pass: readCount('pass'),
    fail: readCount('fail'),
    cancelled: readCount('cancelled'),
    skipped: readCount('skipped'),
    todo: readCount('todo'),
  };
}

function runImplementedSuite() {
  const selectedIds = cases
    .filter((item) => item.group !== 'STAB' && item.status === 'implemented')
    .map((item) => item.id);
  const childEnvironment = {
    ...process.env,
    MYSQLJS_CASE_IDS: selectedIds.join(','),
  };
  delete childEnvironment.NODE_TEST_CONTEXT;
  const result = spawnSync(
    process.execPath,
    ['--test', '--test-reporter=tap', runnerPath],
    {
      cwd: projectRoot,
      encoding: 'utf8',
      maxBuffer: 5 * 1024 * 1024,
      env: childEnvironment,
    },
  );
  if (result.error) throw result.error;
  assert.ok(result.status === 0 || result.status === 1, `Unexpected child exit status: ${result.status}`);
  const output = `${result.stdout || ''}\n${result.stderr || ''}`;
  const childDetails = {
    status: result.status,
    selectedCount: selectedIds.length,
    stdout: (result.stdout || '').slice(0, 2000),
    stderr: (result.stderr || '').slice(0, 2000),
  };
  const summary = readSummary(output, childDetails);
  const failedIds = [...output.matchAll(/^not ok \d+ - (TC-[A-Z]+-\d{3})\b/gm)]
    .map((match) => match[1]);
  assert.equal(summary.tests, selectedIds.length);
  assert.equal(summary.pass + summary.fail + summary.cancelled + summary.skipped, summary.tests);
  return { summary, failedIds };
}

async function tcStab001RunFullSuiteTwice(t) {
  const firstRun = runImplementedSuite();
  const secondRun = runImplementedSuite();
  assert.deepEqual(secondRun.summary, firstRun.summary);
  assert.deepEqual(secondRun.failedIds, firstRun.failedIds);
  t.diagnostic(JSON.stringify({ firstRun, secondRun }));
}

async function tcStab002ExitWithoutLeakedHandles(t) {
  await withConnection(async (connection) => {
    const { results: rows } = await query(connection, `
      SELECT table_schema, table_name
      FROM information_schema.tables
      WHERE table_schema = DATABASE()
        AND table_name LIKE 'test_mysqljs_%'
      ORDER BY table_name;
    `);
    t.diagnostic(JSON.stringify({ remainingTables: rows }));
    assert.deepEqual(rows.map((row) => [row.table_schema, row.table_name]), []);
  });
}

module.exports = {
  tcStab001RunFullSuiteTwice,
  tcStab002ExitWithoutLeakedHandles,
};
