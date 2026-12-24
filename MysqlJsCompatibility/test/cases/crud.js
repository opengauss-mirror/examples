'use strict';

const assert = require('node:assert/strict');
const { packetSummary, query, withTestTable } = require('../helpers/mysql');

async function tcCrud001CreateAndDropTable() {
  const tableName = 'test_mysqljs_crud_001';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, display_name VARCHAR(100) NOT NULL);`,
    async (connection) => {
      const { results: existing } = await query(connection, 'SHOW TABLES LIKE ?;', [tableName]);
      assert.equal(existing.length, 1);
      await query(connection, `DROP TABLE ${tableName};`);
      const { results: removed } = await query(connection, 'SHOW TABLES LIKE ?;', [tableName]);
      assert.equal(removed.length, 0);
    },
  );
}

async function tcCrud002InsertOneAndVerifyInsertId() {
  const tableName = 'test_mysqljs_crud_002';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id BIGINT AUTO_INCREMENT PRIMARY KEY, display_name VARCHAR(100) NOT NULL, score INT NOT NULL);`,
    async (connection) => {
      const { results: inserted } = await query(
        connection,
        `INSERT INTO ${tableName} (display_name, score) VALUES (?, ?);`,
        ['single row', 10],
      );
      assert.equal(inserted.affectedRows, 1);
      assert.ok(Number.isSafeInteger(inserted.insertId));
      assert.ok(inserted.insertId > 0);
      const { results: rows } = await query(
        connection,
        `SELECT id, display_name, score FROM ${tableName} WHERE id = ?;`,
        [inserted.insertId],
      );
      assert.equal(rows.length, 1);
      assert.equal(rows[0].id, inserted.insertId);
      assert.equal(rows[0].display_name, 'single row');
      assert.equal(rows[0].score, 10);
    },
  );
}

async function tcCrud003BulkInsertAndVerifyAffectedRows() {
  const tableName = 'test_mysqljs_crud_003';
  const fixture = [['alpha', 10], ['beta', 20], ['gamma', 30]];
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id BIGINT AUTO_INCREMENT PRIMARY KEY, display_name VARCHAR(100) NOT NULL, score INT NOT NULL);`,
    async (connection) => {
      const { results: inserted } = await query(
        connection,
        `INSERT INTO ${tableName} (display_name, score) VALUES ?;`,
        [fixture],
      );
      assert.equal(inserted.affectedRows, fixture.length);
      const { results: rows } = await query(
        connection,
        `SELECT display_name, score FROM ${tableName} ORDER BY id;`,
      );
      assert.deepEqual(
        rows.map((row) => ({ display_name: row.display_name, score: row.score })),
        fixture.map(([display_name, score]) => ({ display_name, score })),
      );
    },
  );
}

async function tcCrud004ReadBackInsertedRow() {
  const tableName = 'test_mysqljs_crud_004';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, display_name VARCHAR(100) NOT NULL, score INT NOT NULL);`,
    async (connection) => {
      await query(
        connection,
        `INSERT INTO ${tableName} (id, display_name, score) VALUES (?, ?, ?);`,
        [42, 'strict readback', -7],
      );
      const { results: rows } = await query(
        connection,
        `SELECT id, display_name, score FROM ${tableName} WHERE id = ?;`,
        [42],
      );
      assert.equal(rows.length, 1);
      assert.equal(rows[0].id, 42);
      assert.equal(rows[0].display_name, 'strict readback');
      assert.equal(rows[0].score, -7);
    },
  );
}

async function tcCrud005UpdateChangedRowMetadata() {
  const tableName = 'test_mysqljs_crud_005';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id BIGINT AUTO_INCREMENT PRIMARY KEY, score INT NOT NULL);`,
    async (connection) => {
      const { results: inserted } = await query(connection, `INSERT INTO ${tableName} (score) VALUES (?);`, [10]);
      const { results: updated } = await query(
        connection,
        `UPDATE ${tableName} SET score = ? WHERE id = ?;`,
        [11, inserted.insertId],
      );
      const { results: rows } = await query(
        connection,
        `SELECT id, score FROM ${tableName} WHERE id = ?;`,
        [inserted.insertId],
      );
      assert.equal(rows.length, 1);
      assert.equal(rows[0].id, inserted.insertId);
      assert.equal(rows[0].score, 11);
      assert.deepEqual(
        {
          affectedRows: updated.affectedRows,
          changedRows: updated.changedRows,
          insertId: updated.insertId,
          hasUpdateInfo: Boolean(updated.message),
        },
        { affectedRows: 1, changedRows: 1, insertId: 0, hasUpdateInfo: true },
        `Unexpected UPDATE OK packet: ${JSON.stringify(packetSummary(updated))}`,
      );
    },
  );
}

async function tcCrud006UpdateUnchangedRowMetadata() {
  const tableName = 'test_mysqljs_crud_006';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id BIGINT AUTO_INCREMENT PRIMARY KEY, score INT NOT NULL);`,
    async (connection) => {
      const { results: inserted } = await query(connection, `INSERT INTO ${tableName} (score) VALUES (?);`, [11]);
      const { results: updated } = await query(
        connection,
        `UPDATE ${tableName} SET score = ? WHERE id = ?;`,
        [11, inserted.insertId],
      );
      const { results: rows } = await query(
        connection,
        `SELECT id, score FROM ${tableName} WHERE id = ?;`,
        [inserted.insertId],
      );
      assert.equal(rows.length, 1);
      assert.equal(rows[0].id, inserted.insertId);
      assert.equal(rows[0].score, 11);
      assert.deepEqual(
        {
          affectedRows: updated.affectedRows,
          changedRows: updated.changedRows,
          insertId: updated.insertId,
          hasUpdateInfo: Boolean(updated.message),
        },
        { affectedRows: 1, changedRows: 0, insertId: 0, hasUpdateInfo: true },
        `Unexpected unchanged UPDATE OK packet: ${JSON.stringify(packetSummary(updated))}`,
      );
    },
  );
}

async function tcCrud007DeleteAndVerifyRemainingRows() {
  const tableName = 'test_mysqljs_crud_007';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id BIGINT AUTO_INCREMENT PRIMARY KEY, score INT NOT NULL);`,
    async (connection) => {
      const { results: inserted } = await query(connection, `INSERT INTO ${tableName} (score) VALUES (?);`, [10]);
      const { results: deleted } = await query(
        connection,
        `DELETE FROM ${tableName} WHERE id = ?;`,
        [inserted.insertId],
      );
      const { results: rows } = await query(connection, `SELECT COUNT(*) AS remaining FROM ${tableName};`);
      assert.equal(Number(rows[0].remaining), 0);
      assert.deepEqual(
        { affectedRows: deleted.affectedRows, insertId: deleted.insertId },
        { affectedRows: 1, insertId: 0 },
        `Unexpected DELETE OK packet: ${JSON.stringify(packetSummary(deleted))}`,
      );
    },
  );
}

module.exports = {
  tcCrud001CreateAndDropTable,
  tcCrud002InsertOneAndVerifyInsertId,
  tcCrud003BulkInsertAndVerifyAffectedRows,
  tcCrud004ReadBackInsertedRow,
  tcCrud005UpdateChangedRowMetadata,
  tcCrud006UpdateUnchangedRowMetadata,
  tcCrud007DeleteAndVerifyRemainingRows,
};
