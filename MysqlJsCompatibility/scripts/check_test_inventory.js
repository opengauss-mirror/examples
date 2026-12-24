'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const cases = require('../test/test_case_manifest');

const projectRoot = path.resolve(__dirname, '..');
const requiredFields = [
  'id',
  'group',
  'title',
  'functionName',
  'automationFile',
  'purpose',
  'preconditions',
  'data',
  'steps',
  'expected',
  'actual',
  'cleanup',
  'status',
];

const ids = new Set();
const functionNames = new Set();
const countsByGroup = {};
const countsByStatus = {};
const idPrefixByGroup = {
  FORMAT: 'FMT',
  ERROR: 'ERR',
};

for (const item of cases) {
  for (const field of requiredFields) {
    assert.ok(item[field], `${item.id || '<unknown>'} is missing ${field}`);
  }
  assert.match(item.id, /^TC-[A-Z]+-\d{3}$/);
  assert.ok(['planned', 'ready', 'implemented'].includes(item.status), `${item.id} has invalid status`);
  assert.ok(Array.isArray(item.steps) && item.steps.length > 0, `${item.id} has no steps`);
  if (item.status === 'implemented') {
    assert.notEqual(item.actual, '待执行', `${item.id} is implemented but has no actual result`);
  }
  assert.ok(!ids.has(item.id), `Duplicate TC ID: ${item.id}`);
  assert.ok(!functionNames.has(item.functionName), `Duplicate function name: ${item.functionName}`);
  ids.add(item.id);
  functionNames.add(item.functionName);

  const expectedPrefix = `TC-${idPrefixByGroup[item.group] || item.group}-`;
  assert.ok(item.id.startsWith(expectedPrefix), `${item.id} does not match group ${item.group}`);

  const modulePath = path.join(projectRoot, item.automationFile);
  assert.ok(fs.existsSync(modulePath), `${item.id} module does not exist: ${item.automationFile}`);
  const caseModule = require(modulePath);
  assert.equal(typeof caseModule[item.functionName], 'function', `${item.id} function is missing`);
  assert.equal(caseModule[item.functionName].name, item.functionName, `${item.id} function name differs`);

  countsByGroup[item.group] = (countsByGroup[item.group] || 0) + 1;
  countsByStatus[item.status] = (countsByStatus[item.status] || 0) + 1;
}

const documentPath = path.join(projectRoot, 'docs', '用例清单.md');
assert.ok(fs.existsSync(documentPath), 'docs/用例清单.md does not exist; run npm run docs:cases');
const documentText = fs.readFileSync(documentPath, 'utf8');
const documentedIds = [...documentText.matchAll(/^### (TC-[A-Z]+-\d{3})\b/gm)].map((match) => match[1]);
assert.deepEqual(documentedIds, cases.map((item) => item.id), 'Documented TC IDs differ from manifest');

const runnerPath = path.join(projectRoot, 'test', 'compatibility.test.js');
const runner = spawnSync(
  process.execPath,
  ['--test', '--test-reporter=tap', runnerPath],
  {
    cwd: projectRoot,
    encoding: 'utf8',
    env: { ...process.env, MYSQLJS_COLLECT_ONLY: '1' },
  },
);

if (runner.status !== 0) {
  process.stdout.write(runner.stdout || '');
  process.stderr.write(runner.stderr || '');
  throw new Error(`node:test collection failed with exit code ${runner.status}`);
}

const countMatches = [...runner.stdout.matchAll(/^# tests (\d+)$/gm)];
assert.ok(countMatches.length > 0, 'Unable to find node:test collected count');
const runnerCount = Number(countMatches.at(-1)[1]);
assert.equal(runnerCount, cases.length, 'node:test collected count differs from manifest');

console.log(JSON.stringify({
  inventory: 'PASS',
  manifestCount: cases.length,
  documentedCount: documentedIds.length,
  uniqueIdCount: ids.size,
  uniqueFunctionCount: functionNames.size,
  runnerCollectedCount: runnerCount,
  countsByGroup,
  countsByStatus,
}, null, 2));
