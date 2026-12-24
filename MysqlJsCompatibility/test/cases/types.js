'use strict';

const assert = require('node:assert/strict');
const { query, withConnection, withTestTable } = require('../helpers/mysql');

async function tcType001RoundTripIntegerBoundaries() {
  const tableName = 'test_mysqljs_type_001';
  const fixture = [[1, 0], [2, -2147483648], [3, 2147483647]];
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, int_value INT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, int_value) VALUES ?;`, [fixture]);
      const { results: rows } = await query(connection, `SELECT id, int_value FROM ${tableName} ORDER BY id;`);
      assert.deepEqual(rows.map((row) => [row.id, row.int_value]), fixture);
      for (const row of rows) assert.equal(typeof row.int_value, 'number');

      let overflowError = null;
      try {
        await query(connection, `INSERT INTO ${tableName} (id, int_value) VALUES (?, ?);`, [4, 2147483648]);
      } catch (error) {
        overflowError = error;
      }
      assert.ok(overflowError, 'Expected INT overflow to return an error');
    },
  );
}

async function tcType002RecordDefaultBigIntBehavior(t) {
  const tableName = 'test_mysqljs_type_002';
  const safeText = '9007199254740991';
  const unsafeText = '9007199254740993';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, bigint_value BIGINT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, bigint_value) VALUES (?, ?), (?, ?);`, [
        1, safeText, 2, unsafeText,
      ]);
      const { results: rows } = await query(connection, `SELECT id, bigint_value FROM ${tableName} ORDER BY id;`);
      assert.equal(rows.length, 2);
      assert.equal(typeof rows[0].bigint_value, 'number');
      assert.equal(rows[0].bigint_value, Number(safeText));
      assert.equal(typeof rows[1].bigint_value, 'number');
      assert.notEqual(String(rows[1].bigint_value), unsafeText);
      t.diagnostic(JSON.stringify({
        connectionOptions: 'default',
        safe: { value: rows[0].bigint_value, type: typeof rows[0].bigint_value },
        unsafe: {
          value: rows[1].bigint_value,
          type: typeof rows[1].bigint_value,
          exact: String(rows[1].bigint_value) === unsafeText,
        },
      }));
    },
  );
}

async function tcType003PreserveBigIntWithOptions(t) {
  const tableName = 'test_mysqljs_type_003';
  const safeText = '9007199254740991';
  const unsafeText = '9007199254740993';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, bigint_value BIGINT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, bigint_value) VALUES (?, ?), (?, ?);`, [
        1, safeText, 2, unsafeText,
      ]);
      await withConnection(async (bigNumberConnection) => {
        const { results: rows } = await query(
          bigNumberConnection,
          `SELECT id, bigint_value FROM ${tableName} ORDER BY id;`,
        );
        assert.equal(rows[0].bigint_value, Number(safeText));
        assert.equal(rows[1].bigint_value, unsafeText);
        assert.equal(typeof rows[1].bigint_value, 'string');
        t.diagnostic(JSON.stringify({
          connectionOptions: { supportBigNumbers: true },
          values: rows.map((row) => ({ value: row.bigint_value, type: typeof row.bigint_value })),
        }));
      }, { supportBigNumbers: true });
      await withConnection(async (stringConnection) => {
        const { results: rows } = await query(
          stringConnection,
          `SELECT id, bigint_value FROM ${tableName} ORDER BY id;`,
        );
        assert.deepEqual(rows.map((row) => row.bigint_value), [safeText, unsafeText]);
        assert.ok(rows.every((row) => typeof row.bigint_value === 'string'));
        t.diagnostic(JSON.stringify({
          connectionOptions: { supportBigNumbers: true, bigNumberStrings: true },
          values: rows.map((row) => ({ value: row.bigint_value, type: typeof row.bigint_value })),
        }));
      }, { supportBigNumbers: true, bigNumberStrings: true });
    },
  );
}

async function tcType004PreserveDecimalPrecision(t) {
  const tableName = 'test_mysqljs_type_004';
  const decimalText = '12345678901234567890.1234567890';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, decimal_value DECIMAL(30,10) NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, decimal_value) VALUES (?, ?);`, [1, decimalText]);
      const { results: defaultRows } = await query(connection, `SELECT decimal_value FROM ${tableName};`);
      assert.ok(['number', 'string'].includes(typeof defaultRows[0].decimal_value));
      t.diagnostic(JSON.stringify({
        connectionOptions: 'default',
        value: defaultRows[0].decimal_value,
        type: typeof defaultRows[0].decimal_value,
        exact: String(defaultRows[0].decimal_value) === decimalText,
      }));
      await withConnection(async (stringConnection) => {
        const { results: rows } = await query(stringConnection, `SELECT decimal_value FROM ${tableName};`);
        assert.equal(typeof rows[0].decimal_value, 'string');
        assert.equal(rows[0].decimal_value, decimalText);
        t.diagnostic(JSON.stringify({
          connectionOptions: { supportBigNumbers: true, bigNumberStrings: true },
          value: rows[0].decimal_value,
          type: typeof rows[0].decimal_value,
          exact: rows[0].decimal_value === decimalText,
        }));
      }, { supportBigNumbers: true, bigNumberStrings: true });
    },
  );
}

async function tcType005RoundTripFloatingPointValues() {
  const tableName = 'test_mysqljs_type_005';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, float_value FLOAT NOT NULL, double_value DOUBLE NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, float_value, double_value) VALUES (?, ?, ?);`, [
        1, 0.1, -123.456,
      ]);
      const { results: rows } = await query(connection, `SELECT float_value, double_value FROM ${tableName};`);
      assert.equal(typeof rows[0].float_value, 'number');
      assert.equal(typeof rows[0].double_value, 'number');
      assert.ok(Math.abs(rows[0].float_value - 0.1) < 1e-6);
      assert.ok(Math.abs(rows[0].double_value - (-123.456)) < 1e-12);
    },
  );
}

async function tcType006DistinguishNullAndEmptyString() {
  const tableName = 'test_mysqljs_type_006';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, text_value VARCHAR(32));`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES (?, ?), (?, ?), (?, ?);`, [
        1, null, 2, '', 3, 'null',
      ]);
      const { results: rows } = await query(connection, `SELECT id, text_value FROM ${tableName} ORDER BY id;`);
      assert.equal(rows[0].text_value, null);
      assert.equal(rows[1].text_value, '');
      assert.equal(rows[2].text_value, 'null');
    },
  );
}

async function tcType007RoundTripBufferBlobAndText(t) {
  const tableName = 'test_mysqljs_type_007';
  const bufferValue = Buffer.from([0x00, 0x5c, 0xff]);
  const textValue = '中文与 emoji 😀 — text';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, blob_value BLOB NOT NULL, text_value TEXT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, blob_value, text_value) VALUES (?, ?, ?);`, [
        1, bufferValue, textValue,
      ]);
      const { results: rows } = await query(connection, `SELECT blob_value, text_value FROM ${tableName};`);
      assert.equal(rows.length, 1);
      assert.ok(Buffer.isBuffer(rows[0].blob_value));
      assert.equal(Buffer.compare(rows[0].blob_value, bufferValue), 0);
      assert.equal(rows[0].text_value, textValue);
      t.diagnostic(JSON.stringify({
        blob: { type: rows[0].blob_value.constructor.name, hex: rows[0].blob_value.toString('hex') },
        text: { type: typeof rows[0].text_value, value: rows[0].text_value },
      }));
    },
  );
}

async function tcType008CompareDateTimeOptions(t) {
  const tableName = 'test_mysqljs_type_008';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, date_value DATE NOT NULL, datetime_value DATETIME NOT NULL, timestamp_value TIMESTAMP NOT NULL);`,
    async (connection) => {
      await query(
        connection,
        `INSERT INTO ${tableName} (id, date_value, datetime_value, timestamp_value) VALUES (?, ?, ?, ?);`,
        [1, '2026-09-18', '2026-09-18 12:34:56', '2026-09-18 12:34:56'],
      );
      const { results: defaultRows } = await query(
        connection,
        `SELECT date_value, datetime_value, timestamp_value FROM ${tableName};`,
      );
      assert.ok(defaultRows[0].date_value instanceof Date);
      assert.ok(defaultRows[0].datetime_value instanceof Date);
      assert.ok(defaultRows[0].timestamp_value instanceof Date);
      for (const value of Object.values(defaultRows[0])) assert.ok(!Number.isNaN(value.getTime()));
      t.diagnostic(JSON.stringify({
        connectionOptions: 'default',
        values: Object.fromEntries(Object.entries(defaultRows[0]).map(([key, value]) => [key, {
          value: value.toISOString(),
          type: value.constructor.name,
        }])),
      }));

      await withConnection(async (stringConnection) => {
        const { results: rows } = await query(
          stringConnection,
          `SELECT date_value, datetime_value, timestamp_value FROM ${tableName};`,
        );
        assert.equal(rows[0].date_value, '2026-09-18');
        assert.equal(rows[0].datetime_value, '2026-09-18 12:34:56');
        assert.equal(rows[0].timestamp_value, '2026-09-18 12:34:56');
        t.diagnostic(JSON.stringify({
          connectionOptions: { dateStrings: true, timezone: 'Z' },
          values: rows[0],
          types: Object.fromEntries(Object.entries(rows[0]).map(([key, value]) => [key, typeof value])),
        }));
      }, { dateStrings: true, timezone: 'Z' });

      await withConnection(async (typeCastConnection) => {
        const { results: rows } = await query(
          typeCastConnection,
          `SELECT datetime_value FROM ${tableName};`,
        );
        assert.equal(rows[0].datetime_value, 'RAW:2026-09-18 12:34:56');
        t.diagnostic(JSON.stringify({
          connectionOptions: { timezone: 'Z', typeCast: 'DATETIME -> RAW:string' },
          value: rows[0].datetime_value,
          type: typeof rows[0].datetime_value,
        }));
      }, {
        timezone: 'Z',
        typeCast(field, next) {
          if (field.type === 'DATETIME') return `RAW:${field.string()}`;
          return next();
        },
      });
    },
  );
}

module.exports = {
  tcType001RoundTripIntegerBoundaries,
  tcType002RecordDefaultBigIntBehavior,
  tcType003PreserveBigIntWithOptions,
  tcType004PreserveDecimalPrecision,
  tcType005RoundTripFloatingPointValues,
  tcType006DistinguishNullAndEmptyString,
  tcType007RoundTripBufferBlobAndText,
  tcType008CompareDateTimeOptions,
};
