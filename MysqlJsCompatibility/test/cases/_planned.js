'use strict';

const cases = require('../test_case_manifest');

function createPlannedFunctions(group) {
  return Object.fromEntries(
    cases
      .filter((item) => item.group === group)
      .map((item) => {
        const plannedFunction = async function plannedTestCase() {
          throw new Error(`${item.id} has not been implemented yet`);
        };
        Object.defineProperty(plannedFunction, 'name', {
          value: item.functionName,
        });
        return [item.functionName, plannedFunction];
      }),
  );
}

module.exports = { createPlannedFunctions };
