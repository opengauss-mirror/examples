'use strict';

const assert = require('node:assert/strict');
const { query, withConnection, withTestTable } = require('../helpers/mysql');

function errorSummary(error) {
  return {
    code: error.code || null,
    errno: error.errno ?? null,
    sqlState: error.sqlState || null,
    sqlMessage: error.sqlMessage || null,
    fatal: error.fatal ?? null,
    sql: error.sql || null,
  };
}

async function tcMulti001RejectMultipleStatementsByDefault(t) {
  const tableName = 'test_mysqljs_multi_001';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY);`,
    async (connection) => {
      let multiError = null;
      try {
        await query(
          connection,
          `INSERT INTO ${tableName} (id) VALUES (1); INSERT INTO ${tableName} (id) VALUES (2);`,
        );
      } catch (error) {
        multiError = error;
      }
      assert.ok(multiError, 'Expected multiple statements to be rejected by default');
      const { results: rows } = await query(connection, `SELECT COUNT(*) AS row_count FROM ${tableName};`);
      assert.equal(Number(rows[0].row_count), 0);
      t.diagnostic(JSON.stringify(errorSummary(multiError)));
    },
  );
}

async function tcMulti002ExecuteMultipleStatementsWhenEnabled() {
  await withConnection(async (connection) => {
    const { results } = await query(
      connection,
      'SELECT ? AS first_value; SELECT ? AS second_value;',
      [1, 2],
    );
    assert.ok(Array.isArray(results));
    assert.equal(results.length, 2);
    assert.equal(results[0].length, 1);
    assert.equal(results[0][0].first_value, 1);
    assert.equal(results[1].length, 1);
    assert.equal(results[1][0].second_value, 2);
  }, { multipleStatements: true });
}

module.exports = {
  tcMulti001RejectMultipleStatementsByDefault,
  tcMulti002ExecuteMultipleStatementsWhenEnabled,
};
