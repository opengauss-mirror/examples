'use strict';

const path = require('node:path');
const test = require('node:test');
const cases = require('./test_case_manifest');

const projectRoot = path.resolve(__dirname, '..');
const collectOnly = process.env.MYSQLJS_COLLECT_ONLY === '1';
const selectedIds = new Set(
  (process.env.MYSQLJS_CASE_IDS || '')
    .split(',')
    .map((value) => value.trim())
    .filter(Boolean),
);

for (const item of cases) {
  if (selectedIds.size > 0 && !selectedIds.has(item.id)) {
    continue;
  }
  const caseModule = require(path.join(projectRoot, item.automationFile));
  const implementation = caseModule[item.functionName];
  const options = collectOnly
    ? { skip: 'collection-only inventory check' }
    : ['implemented', 'ready'].includes(item.status)
      ? {}
      : { skip: `${item.status}: automation skeleton` };

  test(`${item.id} ${item.title}`, options, implementation);
}
