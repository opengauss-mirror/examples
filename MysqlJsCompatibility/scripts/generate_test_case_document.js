'use strict';

const fs = require('node:fs');
const path = require('node:path');
const cases = require('../test/test_case_manifest');

const projectRoot = path.resolve(__dirname, '..');
const outputPath = path.join(projectRoot, 'docs', '用例清单.md');
const countsByGroup = Object.fromEntries(
  [...new Set(cases.map((item) => item.group))]
    .map((group) => [group, cases.filter((item) => item.group === group).length]),
);

const lines = [
  '# mysqljs × Dolphin 测试用例清单',
  '',
  '> 本文件由 `test/test_case_manifest.js` 通过 `npm run docs:cases` 生成，请勿手工修改用例正文。',
  '',
  `- TC 总数：${cases.length}`,
  `- 分组计数：${Object.entries(countsByGroup).map(([group, count]) => `${group}=${count}`).join('，')}`,
  '- `implemented` 表示用例已实现。各项实际结果取自 2026-11-07 的[合入后回归](自测报告.md)。',
  '',
  '## TC ID 与自动化函数映射',
  '',
  '| TC ID | 分组 | 标题 | 状态 | 自动化文件 | 唯一函数 |',
  '| --- | --- | --- | --- | --- | --- |',
  ...cases.map((item) => `| ${item.id} | ${item.group} | ${item.title} | ${item.status} | \`${item.automationFile}\` | \`${item.functionName}\` |`),
  '',
  '## 用例详情',
  '',
];

for (const item of cases) {
  lines.push(
    `### ${item.id} ${item.title}`,
    '',
    `- **分组**：${item.group}`,
    `- **状态**：${item.status}`,
    `- **目的**：${item.purpose}`,
    `- **前置条件**：${item.preconditions}`,
    `- **测试数据**：${item.data}`,
    '- **操作步骤**：',
    ...item.steps.map((step, index) => `  ${index + 1}. ${step}`),
    `- **预期结果**：${item.expected}`,
    `- **实际结果**：${item.actual}`,
    `- **清理方式**：${item.cleanup}`,
    `- **自动化映射**：\`${item.automationFile}\` → \`${item.functionName}\``,
    '',
  );
}

fs.mkdirSync(path.dirname(outputPath), { recursive: true });
fs.writeFileSync(outputPath, `${lines.join('\n').trimEnd()}\n`, 'utf8');
console.log(`Generated ${path.relative(projectRoot, outputPath)} with ${cases.length} cases.`);
