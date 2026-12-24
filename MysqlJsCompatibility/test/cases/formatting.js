'use strict';

const assert = require('node:assert/strict');
const mysql = require('mysql');
const { query, withTestTable } = require('../helpers/mysql');

async function tcFmt001EscapeQuotesAndBackslashes() {
  const tableName = 'test_mysqljs_fmt_001';
  const fixture = [
    [1, "O'Reilly"],
    [2, 'double "quote"'],
    [3, 'C:\\tmp\\mysqljs\\file'],
    [4, "mix ' \" \\ end"],
  ];
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, payload VARCHAR(255) NOT NULL);`,
    async (connection) => {
      for (const row of fixture) {
        await query(connection, `INSERT INTO ${tableName} (id, payload) VALUES (?, ?);`, row);
      }
      const { results: rows } = await query(connection, `SELECT id, payload FROM ${tableName} ORDER BY id;`);
      assert.deepEqual(rows.map((row) => [row.id, row.payload]), fixture);
      const formatted = mysql.format(`INSERT INTO ${tableName} (id, payload) VALUES (?, ?);`, fixture[0]);
      assert.match(formatted, /O\\'Reilly/);
    },
  );
}

async function tcFmt002EscapeIdentifiers() {
  const tableName = 'test_mysqljs_fmt_002';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, \`order\` VARCHAR(64) NOT NULL);`,
    async (connection) => {
      assert.equal(mysql.escapeId('order'), '`order`');
      await query(
        connection,
        'INSERT INTO ?? (??, ??) VALUES (?, ?);',
        [tableName, 'id', 'order', 1, 'reserved-value'],
      );
      const { results: rows } = await query(
        connection,
        'SELECT ?? AS ?? FROM ?? WHERE ?? = ?;',
        ['order', 'selected_value', tableName, 'id', 1],
      );
      assert.equal(rows.length, 1);
      assert.equal(rows[0].selected_value, 'reserved-value');
    },
  );
}

async function tcFmt003FormatArrayForInList() {
  const tableName = 'test_mysqljs_fmt_003';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id) VALUES ?;`, [[[1], [2], [3], [4], [5]]]);
      const formatted = mysql.format(`SELECT id FROM ${tableName} WHERE id IN (?) ORDER BY id;`, [[1, 3, 5]]);
      assert.match(formatted, /IN \(1, 3, 5\)/);
      const { results: rows } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE id IN (?) ORDER BY id;`,
        [[1, 3, 5]],
      );
      assert.deepEqual(rows.map((row) => row.id), [1, 3, 5]);
    },
  );
}

async function tcFmt004FormatNestedArraysForBulkInsert() {
  const tableName = 'test_mysqljs_fmt_004';
  const fixture = [[1, 'one'], [2, 'two'], [3, 'three']];
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, label VARCHAR(32) NOT NULL);`,
    async (connection) => {
      const formatted = mysql.format(`INSERT INTO ${tableName} (id, label) VALUES ?;`, [fixture]);
      assert.match(formatted, /\(1, 'one'\), \(2, 'two'\), \(3, 'three'\)/);
      const { results: inserted } = await query(
        connection,
        `INSERT INTO ${tableName} (id, label) VALUES ?;`,
        [fixture],
      );
      assert.equal(inserted.affectedRows, 3);
      const { results: rows } = await query(connection, `SELECT id, label FROM ${tableName} ORDER BY id;`);
      assert.deepEqual(rows.map((row) => [row.id, row.label]), fixture);
    },
  );
}

async function tcFmt005CompareEscapeAndFormatOutput() {
  assert.equal(mysql.escape(null), 'NULL');
  assert.equal(mysql.escape(42), '42');
  assert.equal(mysql.escape(true), 'true');
  assert.equal(mysql.escape("O'Reilly"), "'O\\'Reilly'");
  assert.equal(mysql.escapeId('schema.table'), '`schema`.`table`');
  assert.equal(mysql.escape(Buffer.from([0x00, 0x5c, 0xff])), "X'005cff'");

  const tableName = 'test_mysqljs_fmt_005';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY);`,
    async (connection) => {
      const { results: rows } = await query(
        connection,
        'SELECT ? AS string_value, ? AS number_value, ? AS null_value;',
        ["O'Reilly", 42, null],
      );
      assert.equal(rows.length, 1);
      assert.equal(rows[0].string_value, "O'Reilly");
      assert.equal(rows[0].number_value, 42);
      assert.equal(rows[0].null_value, null);
    },
  );
}

async function tcFmt006RejectInjectionPayloads() {
  const tableName = 'test_mysqljs_fmt_006';
  const payload = `x'); DROP TABLE ${tableName}; -- \\ tail`;
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, payload TEXT NOT NULL);`,
    async (connection) => {
      const { results: modeRows } = await query(
        connection,
        "SELECT current_setting('standard_conforming_strings') AS standard_conforming_strings;",
      );
      assert.equal(modeRows[0].standard_conforming_strings, 'off');
      const formatted = mysql.format(`INSERT INTO ${tableName} (id, payload) VALUES (?, ?);`, [1, payload]);
      assert.match(formatted, /DROP TABLE/);
      await query(connection, `INSERT INTO ${tableName} (id, payload) VALUES (?, ?);`, [1, payload]);
      const { results: rows } = await query(connection, `SELECT id, payload FROM ${tableName};`);
      assert.equal(rows.length, 1);
      assert.equal(rows[0].id, 1);
      assert.equal(rows[0].payload, payload);
      const { results: countRows } = await query(connection, `SELECT COUNT(*) AS row_count FROM ${tableName};`);
      assert.equal(Number(countRows[0].row_count), 1);
    },
  );
}

module.exports = {
  tcFmt001EscapeQuotesAndBackslashes,
  tcFmt002EscapeIdentifiers,
  tcFmt003FormatArrayForInList,
  tcFmt004FormatNestedArraysForBulkInsert,
  tcFmt005CompareEscapeAndFormatOutput,
  tcFmt006RejectInjectionPayloads,
};
