'use strict';

const assert = require('node:assert/strict');
const mysql = require('mysql');
const { query, withTestTable } = require('../helpers/mysql');

async function tcChar001RoundTripChineseAndEmoji() {
  const tableName = 'test_mysqljs_char_001';
  const fixture = [
    [1, '中文文本'],
    [2, 'emoji 😀🚀'],
    [3, 'ASCII + 中文 + emoji 🌏'],
  ];
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, text_value VARCHAR(255) NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES ?;`, [fixture]);
      const { results: rows } = await query(connection, `SELECT id, text_value FROM ${tableName} ORDER BY id;`);
      assert.deepEqual(rows.map((row) => [row.id, row.text_value]), fixture);
      for (let index = 0; index < rows.length; index += 1) {
        assert.equal(Buffer.byteLength(rows[index].text_value, 'utf8'), Buffer.byteLength(fixture[index][1], 'utf8'));
      }
    },
  );
}

async function tcChar002RoundTripQuotesAndBackslashes() {
  const tableName = 'test_mysqljs_char_002';
  const fixture = [
    [1, "single ' quote"],
    [2, 'double " quote'],
    [3, 'C:\\Users\\mysqljs\\data.txt'],
    [4, "'quoted' and \\\\ doubled"],
  ];
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, text_value VARCHAR(255) NOT NULL);`,
    async (connection) => {
      for (const row of fixture) {
        await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES (?, ?);`, row);
      }
      const { results: rows } = await query(connection, `SELECT id, text_value FROM ${tableName} ORDER BY id;`);
      assert.deepEqual(rows.map((row) => [row.id, row.text_value]), fixture);
      const finalSql = mysql.format(`INSERT INTO ${tableName} (id, text_value) VALUES (?, ?);`, fixture[0]);
      assert.match(finalSql, /single \\' quote/);
    },
  );
}

async function tcChar003EscapeLikeWildcards() {
  const tableName = 'test_mysqljs_char_003';
  const fixture = [[1, '100%'], [2, '1000'], [3, 'a_b'], [4, 'acb']];
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, text_value VARCHAR(32) NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES ?;`, [fixture]);
      const { results: wildcardPercent } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE text_value LIKE ? ORDER BY id;`,
        ['100%'],
      );
      assert.deepEqual(wildcardPercent.map((row) => row.id), [1, 2]);
      const { results: literalPercent } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE text_value LIKE ? ESCAPE '=' ORDER BY id;`,
        ['100=%'],
      );
      assert.deepEqual(literalPercent.map((row) => row.id), [1]);
      const { results: wildcardUnderscore } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE text_value LIKE ? ORDER BY id;`,
        ['a_b'],
      );
      assert.deepEqual(wildcardUnderscore.map((row) => row.id), [3, 4]);
      const { results: literalUnderscore } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE text_value LIKE ? ESCAPE '=' ORDER BY id;`,
        ['a=_b'],
      );
      assert.deepEqual(literalUnderscore.map((row) => row.id), [3]);
    },
  );
}

async function tcChar004CompareNoBackslashEscapesModes(t) {
  const tableName = 'test_mysqljs_char_004';
  const payload = "O'Reilly\\path";
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, text_value VARCHAR(255) NOT NULL);`,
    async (connection) => {
      const { results: settings } = await query(
        connection,
        "SELECT current_setting('standard_conforming_strings') AS scs, current_setting('dolphin.sql_mode') AS dolphin_sql_mode;",
      );
      const originalScs = settings[0].scs;
      assert.ok(originalScs === 'on' || originalScs === 'off');
      let onModeError = null;
      try {
        await query(connection, 'SET standard_conforming_strings = off;');
        await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES (?, ?);`, [1, payload]);
        await query(connection, 'SET standard_conforming_strings = on;');
        try {
          await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES (?, ?);`, [2, payload]);
        } catch (error) {
          onModeError = error;
        }
      } finally {
        await query(connection, `SET standard_conforming_strings = ${originalScs};`);
      }
      assert.ok(onModeError, 'Expected mysqljs backslash escaping to fail in NO_BACKSLASH_ESCAPES-equivalent mode');
      const { results: rows } = await query(connection, `SELECT id, text_value FROM ${tableName} ORDER BY id;`);
      assert.deepEqual(rows.map((row) => [row.id, row.text_value]), [[1, payload]]);
      t.diagnostic(JSON.stringify({
        originalStandardConformingStrings: originalScs,
        dolphinSqlMode: settings[0].dolphin_sql_mode,
        noBackslashEscapesEquivalentError: {
          code: onModeError.code || null,
          errno: onModeError.errno ?? null,
          sqlState: onModeError.sqlState || null,
          message: onModeError.sqlMessage || onModeError.message,
        },
      }));
    },
  );
}

async function tcChar005RoundTripLongMultibyteText(t) {
  const tableName = 'test_mysqljs_char_005';
  const textValue = '中文😀'.repeat(2000);
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, text_value TEXT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES (?, ?);`, [1, textValue]);
      const { results: rows } = await query(connection, `SELECT text_value FROM ${tableName} WHERE id = ?;`, [1]);
      assert.equal(rows.length, 1);
      assert.equal(rows[0].text_value, textValue);
      assert.equal(rows[0].text_value.length, textValue.length);
      assert.equal(Buffer.byteLength(rows[0].text_value, 'utf8'), Buffer.byteLength(textValue, 'utf8'));
      t.diagnostic(JSON.stringify({
        javascriptLength: textValue.length,
        utf8Bytes: Buffer.byteLength(textValue, 'utf8'),
      }));
    },
  );
}

module.exports = {
  tcChar001RoundTripChineseAndEmoji,
  tcChar002RoundTripQuotesAndBackslashes,
  tcChar003EscapeLikeWildcards,
  tcChar004CompareNoBackslashEscapesModes,
  tcChar005RoundTripLongMultibyteText,
};
