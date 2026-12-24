'use strict';

const assert = require('node:assert/strict');
const {
  closeConnection,
  openConnection,
  query,
  withConnection,
  withTestTable,
} = require('../helpers/mysql');

async function tcConn001ConnectWithRequiredOptions() {
  await withConnection(async (connection) => {
    const { results: rows } = await query(connection, 'SELECT ? AS connected;', [1]);
    assert.equal(rows.length, 1);
    assert.equal(rows[0].connected, 1);
  });
}

async function tcConn002SelectLogicalDatabase() {
  const tableName = 'test_mysqljs_conn_002';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY);`,
    async (connection) => {
      const { results: rows } = await query(connection, `
        SELECT DATABASE() AS logical_database, current_schema() AS current_schema;
      `);
      assert.equal(rows[0].logical_database, process.env.OG_MYSQL_DATABASE);
      assert.equal(rows[0].current_schema, process.env.OG_MYSQL_DATABASE);
      const { results: tableRows } = await query(
        connection,
        `SELECT table_schema FROM information_schema.tables WHERE table_name = ?;`,
        [tableName],
      );
      assert.equal(tableRows.length, 1);
      assert.equal(tableRows[0].table_schema, process.env.OG_MYSQL_DATABASE);
    },
  );
}

async function tcConn003HonorCharsetOption() {
  const tableName = 'test_mysqljs_conn_003';
  const textValue = '字符集 中文 emoji 😀';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, text_value VARCHAR(255) NOT NULL);`,
    async (connection) => {
      const { results: encodingRows } = await query(
        connection,
        "SELECT current_setting('client_encoding') AS client_encoding;",
      );
      assert.equal(encodingRows[0].client_encoding, 'UTF8');
      await query(connection, `INSERT INTO ${tableName} (id, text_value) VALUES (?, ?);`, [1, textValue]);
      const { results: rows, fields } = await query(connection, `SELECT text_value FROM ${tableName};`);
      assert.equal(rows[0].text_value, textValue);
      assert.equal(fields[0].charsetNr, 45);
    },
    { charset: 'UTF8MB4_GENERAL_CI' },
  );
}

async function tcConn004HonorTimezoneOption(t) {
  const tableName = 'test_mysqljs_conn_004';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, datetime_value DATETIME NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, datetime_value) VALUES (?, ?);`, [
        1, '2026-09-18 12:34:56',
      ]);
      let utcIso;
      let shanghaiIso;
      await withConnection(async (utcConnection) => {
        const { results: rows } = await query(utcConnection, `SELECT datetime_value FROM ${tableName};`);
        utcIso = rows[0].datetime_value.toISOString();
      }, { timezone: 'Z' });
      await withConnection(async (shanghaiConnection) => {
        const { results: rows } = await query(shanghaiConnection, `SELECT datetime_value FROM ${tableName};`);
        shanghaiIso = rows[0].datetime_value.toISOString();
      }, { timezone: '+08:00' });
      assert.equal(utcIso, '2026-09-18T12:34:56.000Z');
      assert.equal(shanghaiIso, '2026-09-18T04:34:56.000Z');
      t.diagnostic(JSON.stringify({ timezoneZ: utcIso, timezonePlus0800: shanghaiIso }));
    },
  );
}

async function tcConn005EnforceConnectTimeout(t) {
  const startedAt = Date.now();
  let error = null;
  try {
    await openConnection({ port: 1, connectTimeout: 1000 });
  } catch (connectionError) {
    error = connectionError;
  }
  const elapsedMs = Date.now() - startedAt;
  assert.ok(error);
  assert.equal(error.fatal, true);
  assert.ok(['ETIMEDOUT', 'ECONNREFUSED', 'EHOSTUNREACH'].includes(error.code));
  assert.ok(elapsedMs < 5000, `Unexpected connection failure duration: ${elapsedMs}ms`);
  if (error.code === 'ETIMEDOUT') {
    assert.ok(elapsedMs >= 800, `Unexpected timeout duration: ${elapsedMs}ms`);
  }
  t.diagnostic(JSON.stringify({ code: error.code, fatal: error.fatal, elapsedMs }));
}

async function tcConn006RejectQueryAfterEnd(t) {
  const connection = await openConnection();
  const { results: rows } = await query(connection, 'SELECT ? AS before_end;', [1]);
  assert.equal(rows[0].before_end, 1);
  await closeConnection(connection);
  let error = null;
  try {
    await query(connection, 'SELECT 2 AS after_end;');
  } catch (queryError) {
    error = queryError;
  }
  assert.ok(error);
  assert.equal(error.code, 'PROTOCOL_ENQUEUE_AFTER_QUIT');
  t.diagnostic(JSON.stringify({ code: error.code, fatal: error.fatal ?? null }));
}

async function tcConn007DestroyConnectionWithoutReuse(t) {
  const connection = await openConnection();
  connection.destroy();
  let error = null;
  try {
    await query(connection, 'SELECT 1 AS after_destroy;');
  } catch (queryError) {
    error = queryError;
  }
  assert.ok(error);
  assert.equal(error.code, 'PROTOCOL_ENQUEUE_AFTER_DESTROY');
  t.diagnostic(JSON.stringify({ code: error.code, fatal: error.fatal ?? null }));
}

async function tcConn008PreserveQueryQueueOrder() {
  const connection = await openConnection();
  try {
    const callbackOrder = [];
    const values = [];
    await new Promise((resolve, reject) => {
      let completed = 0;
      for (const sequenceNumber of [1, 2, 3]) {
        connection.query('SELECT ? AS sequence_number;', [sequenceNumber], (error, rows) => {
          if (error) return reject(error);
          callbackOrder.push(sequenceNumber);
          values.push(rows[0].sequence_number);
          completed += 1;
          if (completed === 3) resolve();
        });
      }
    });
    assert.deepEqual(callbackOrder, [1, 2, 3]);
    assert.deepEqual(values, [1, 2, 3]);
  } finally {
    await closeConnection(connection);
  }
}

module.exports = {
  tcConn001ConnectWithRequiredOptions,
  tcConn002SelectLogicalDatabase,
  tcConn003HonorCharsetOption,
  tcConn004HonorTimezoneOption,
  tcConn005EnforceConnectTimeout,
  tcConn006RejectQueryAfterEnd,
  tcConn007DestroyConnectionWithoutReuse,
  tcConn008PreserveQueryQueueOrder,
};
