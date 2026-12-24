'use strict';

const assert = require('node:assert/strict');
const { randomBytes } = require('node:crypto');
const mysql = require('mysql');

const TABLE_NAME = `test_mysqljs_baseline_crud_${randomBytes(8).toString('hex')}`;

function requiredEnvironmentVariable(name) {
  const value = process.env[name];
  if (!value) {
    throw new Error(`Missing required environment variable: ${name}`);
  }
  return value;
}

function loadConnectionConfig() {
  const portText = process.env.OG_MYSQL_PORT || '3308';
  const port = Number(portText);

  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error('OG_MYSQL_PORT must be an integer between 1 and 65535');
  }

  return {
    host: requiredEnvironmentVariable('OG_MYSQL_HOST'),
    port,
    user: requiredEnvironmentVariable('OG_MYSQL_USER'),
    password: requiredEnvironmentVariable('OG_MYSQL_PASSWORD'),
    database: requiredEnvironmentVariable('OG_MYSQL_DATABASE'),
    connectTimeout: 10000,
  };
}

function connect(connection) {
  return new Promise((resolve, reject) => {
    connection.connect((error) => {
      if (error) {
        reject(error);
        return;
      }
      resolve();
    });
  });
}

function query(connection, sql, values = []) {
  return new Promise((resolve, reject) => {
    connection.query(sql, values, (error, results, fields) => {
      if (error) {
        reject(error);
        return;
      }
      resolve({ results, fields });
    });
  });
}

function end(connection) {
  return new Promise((resolve, reject) => {
    connection.end((error) => {
      if (error) {
        reject(error);
        return;
      }
      resolve();
    });
  });
}

function summarizeOkPacket(packet) {
  return {
    fieldCount: packet.fieldCount,
    insertId: packet.insertId,
    affectedRows: packet.affectedRows,
    changedRows: packet.changedRows,
    serverStatus: packet.serverStatus,
    warningCount: packet.warningCount,
    message: packet.message,
    protocol41: packet.protocol41,
  };
}

function summarizeError(error) {
  return {
    name: error.name || null,
    message: error.message || null,
    code: error.code || null,
    errno: error.errno ?? null,
    sqlState: error.sqlState || null,
    sqlMessage: error.sqlMessage || null,
    fatal: error.fatal ?? null,
    sql: error.sql || null,
    actual: error.actual ?? null,
    expected: error.expected ?? null,
    operator: error.operator || null,
    step: error.testStep || null,
  };
}

async function main() {
  const config = loadConnectionConfig();
  const connection = mysql.createConnection(config);
  let connected = false;
  let schemaVerified = false;
  let tableCreated = false;
  let step = 'connect';
  let operationError = null;
  let cleanupError = null;
  let endError = null;
  let summary = null;

  try {
    await connect(connection);
    connected = true;

    step = 'verify selected database';
    const { results: databaseRows } = await query(connection, 'SELECT DATABASE() AS selected_database;');
    if (databaseRows?.[0]?.selected_database !== config.database) {
      throw new Error(`Logical database mismatch: expected ${config.database}, got ${databaseRows?.[0]?.selected_database ?? 'NULL'}`);
    }
    schemaVerified = true;

    step = 'create table';
    await query(connection, `
      CREATE TABLE ${TABLE_NAME} (
        id BIGINT AUTO_INCREMENT PRIMARY KEY,
        display_name VARCHAR(100) NOT NULL,
        score INT NOT NULL
      );
    `);
    tableCreated = true;

    step = 'insert row';
    const { results: insertResult } = await query(
      connection,
      `INSERT INTO ${TABLE_NAME} (display_name, score) VALUES (?, ?);`,
      ['mysqljs CRUD baseline', 10],
    );
    assert.equal(insertResult.affectedRows, 1);
    assert.ok(Number.isSafeInteger(insertResult.insertId));
    assert.ok(insertResult.insertId > 0);

    step = 'read inserted row';
    const { results: insertedRows } = await query(
      connection,
      `SELECT id, display_name, score FROM ${TABLE_NAME} WHERE id = ?;`,
      [insertResult.insertId],
    );
    assert.equal(insertedRows.length, 1);
    assert.equal(insertedRows[0].id, insertResult.insertId);
    assert.equal(insertedRows[0].display_name, 'mysqljs CRUD baseline');
    assert.equal(insertedRows[0].score, 10);

    step = 'update row';
    const { results: updateResult } = await query(
      connection,
      `UPDATE ${TABLE_NAME} SET score = ? WHERE id = ?;`,
      [11, insertResult.insertId],
    );
    assert.equal(updateResult.affectedRows, 1);
    assert.equal(
      updateResult.changedRows,
      1,
      `Unexpected UPDATE OK packet: ${JSON.stringify(summarizeOkPacket(updateResult))}`,
    );

    step = 'read updated row';
    const { results: updatedRows } = await query(
      connection,
      `SELECT id, display_name, score FROM ${TABLE_NAME} WHERE id = ?;`,
      [insertResult.insertId],
    );
    assert.equal(updatedRows.length, 1);
    assert.equal(updatedRows[0].score, 11);

    step = 'delete row';
    const { results: deleteResult } = await query(
      connection,
      `DELETE FROM ${TABLE_NAME} WHERE id = ?;`,
      [insertResult.insertId],
    );
    assert.equal(deleteResult.affectedRows, 1);

    step = 'verify deletion';
    const { results: remainingRows } = await query(
      connection,
      `SELECT COUNT(*) AS remaining FROM ${TABLE_NAME};`,
    );
    assert.equal(Number(remainingRows[0].remaining), 0);

    summary = {
      table: TABLE_NAME,
      insert: summarizeOkPacket(insertResult),
      insertedRow: insertedRows[0],
      update: summarizeOkPacket(updateResult),
      updatedRow: updatedRows[0],
      delete: summarizeOkPacket(deleteResult),
      remainingRows: Number(remainingRows[0].remaining),
    };
  } catch (error) {
    error.testStep = step;
    operationError = error;
  }

  if (connected) {
    if (schemaVerified && tableCreated) {
      try {
        const { results: databaseRows } = await query(connection, 'SELECT DATABASE() AS selected_database;');
        if (databaseRows?.[0]?.selected_database !== config.database) {
          throw new Error('Logical database changed before cleanup');
        }
        await query(connection, `DROP TABLE IF EXISTS ${TABLE_NAME};`);
      } catch (error) {
        error.testStep = 'cleanup test table';
        cleanupError = error;
      }
    }

    try {
      await end(connection);
    } catch (error) {
      error.testStep = 'close connection';
      endError = error;
    }
  } else {
    connection.destroy();
  }

  if (operationError || cleanupError || endError) {
    const failure = operationError || cleanupError || endError;
    failure.cleanupError = cleanupError ? summarizeError(cleanupError) : null;
    failure.endError = endError ? summarizeError(endError) : null;
    throw failure;
  }

  console.log(JSON.stringify({
    crud: 'PASS',
    summary,
    cleanup: 'PASS',
  }, null, 2));
}

main().catch((error) => {
  console.error(JSON.stringify({
    crud: 'FAIL',
    error: summarizeError(error),
    cleanupError: error.cleanupError || null,
    endError: error.endError || null,
  }, null, 2));
  process.exitCode = 1;
});
