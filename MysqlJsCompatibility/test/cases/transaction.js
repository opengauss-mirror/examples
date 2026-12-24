'use strict';

const assert = require('node:assert/strict');
const {
  beginTransaction,
  commit,
  query,
  rollback,
  withConnection,
  withTestTable,
} = require('../helpers/mysql');

async function tcTx001CommitTransaction() {
  const tableName = 'test_mysqljs_tx_001';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, label VARCHAR(32) NOT NULL);`,
    async (connection) => {
      await beginTransaction(connection);
      await query(connection, `INSERT INTO ${tableName} (id, label) VALUES (?, ?);`, [1, 'committed']);
      await commit(connection);
      const { results: rows } = await query(connection, `SELECT id, label FROM ${tableName};`);
      assert.equal(rows.length, 1);
      assert.equal(rows[0].id, 1);
      assert.equal(rows[0].label, 'committed');
    },
  );
}

async function tcTx002RollbackTransaction() {
  const tableName = 'test_mysqljs_tx_002';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, label VARCHAR(32) NOT NULL);`,
    async (connection) => {
      await beginTransaction(connection);
      await query(connection, `INSERT INTO ${tableName} (id, label) VALUES (?, ?);`, [1, 'rolled-back']);
      await rollback(connection);
      const { results: rows } = await query(connection, `SELECT COUNT(*) AS row_count FROM ${tableName};`);
      assert.equal(Number(rows[0].row_count), 0);
    },
  );
}

async function tcTx003RollbackAfterStatementError() {
  const tableName = 'test_mysqljs_tx_003';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, label VARCHAR(32) NOT NULL);`,
    async (connection) => {
      await beginTransaction(connection);
      let statementError = null;
      try {
        await query(connection, `INSERT INTO ${tableName} (id, label) VALUES (?, ?);`, [1, 'first']);
        await query(connection, `INSERT INTO ${tableName} (id, label) VALUES (?, ?);`, [1, 'duplicate']);
      } catch (error) {
        statementError = error;
        await rollback(connection);
      }
      assert.ok(statementError, 'Expected duplicate-key statement to fail');
      assert.ok(statementError.code || statementError.errno || statementError.sqlState);
      const { results: rows } = await query(connection, `SELECT COUNT(*) AS row_count FROM ${tableName};`);
      assert.equal(Number(rows[0].row_count), 0);
    },
  );
}

async function tcTx004ObserveAutocommitVisibility() {
  const tableName = 'test_mysqljs_tx_004';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, label VARCHAR(32) NOT NULL);`,
    async (connectionA) => {
      await withConnection(async (connectionB) => {
        await beginTransaction(connectionA);
        await query(connectionA, `INSERT INTO ${tableName} (id, label) VALUES (?, ?);`, [1, 'visibility']);
        const { results: beforeCommit } = await query(
          connectionB,
          `SELECT COUNT(*) AS row_count FROM ${tableName};`,
        );
        assert.equal(Number(beforeCommit[0].row_count), 0);
        await commit(connectionA);
        const { results: afterCommit } = await query(
          connectionB,
          `SELECT COUNT(*) AS row_count FROM ${tableName};`,
        );
        assert.equal(Number(afterCommit[0].row_count), 1);
      });
    },
  );
}

async function tcTx005PreserveTransactionQueueOrder() {
  const tableName = 'test_mysqljs_tx_005';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, label VARCHAR(32) NOT NULL);`,
    async (connection) => {
      const events = [];
      await beginTransaction(connection);
      events.push('begin');
      await new Promise((resolve, reject) => {
        let failed = false;
        function fail(error) {
          if (failed) return;
          failed = true;
          connection.rollback(() => reject(error));
        }
        connection.query(
          `INSERT INTO ${tableName} (id, label) VALUES (?, ?);`,
          [1, 'first'],
          (error) => {
            if (error) return fail(error);
            events.push('insert-1');
          },
        );
        connection.query(
          `INSERT INTO ${tableName} (id, label) VALUES (?, ?);`,
          [2, 'second'],
          (error) => {
            if (error) return fail(error);
            events.push('insert-2');
          },
        );
        connection.commit((error) => {
          if (error) return fail(error);
          events.push('commit');
          resolve();
        });
      });
      assert.deepEqual(events, ['begin', 'insert-1', 'insert-2', 'commit']);
      const { results: rows } = await query(connection, `SELECT id, label FROM ${tableName} ORDER BY id;`);
      assert.deepEqual(rows.map((row) => [row.id, row.label]), [[1, 'first'], [2, 'second']]);
    },
  );
}

module.exports = {
  tcTx001CommitTransaction,
  tcTx002RollbackTransaction,
  tcTx003RollbackAfterStatementError,
  tcTx004ObserveAutocommitVisibility,
  tcTx005PreserveTransactionQueueOrder,
};
