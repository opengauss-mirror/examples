'use strict';

const assert = require('node:assert/strict');
const { randomBytes } = require('node:crypto');
const mysql = require('mysql');

const TABLE_NAME = `test_mysqljs_ok_packet_diag_${randomBytes(8).toString('hex')}`;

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
    connection.connect((error) => error ? reject(error) : resolve());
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
    connection.end((error) => error ? reject(error) : resolve());
  });
}

function packetSummary(packet) {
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

function errorSummary(error) {
  return {
    name: error.name || null,
    message: error.message || null,
    code: error.code || null,
    errno: error.errno ?? null,
    sqlState: error.sqlState || null,
    sqlMessage: error.sqlMessage || null,
    fatal: error.fatal ?? null,
    sql: error.sql || null,
    step: error.testStep || null,
  };
}

function comparePackets(packets) {
  const mismatches = [];

  if (packets.changedUpdate.affectedRows !== 1) {
    mismatches.push('Changed UPDATE affectedRows should be 1.');
  }
  if (packets.changedUpdate.changedRows !== 1) {
    mismatches.push('Changed UPDATE changedRows should be 1.');
  }
  if (packets.changedUpdate.insertId !== 0) {
    mismatches.push('Changed UPDATE insertId should be 0.');
  }
  if (!packets.changedUpdate.message) {
    mismatches.push('Changed UPDATE OK packet should include update-info text.');
  }
  if (packets.unchangedUpdate.changedRows !== 0) {
    mismatches.push('Unchanged UPDATE changedRows should be 0.');
  }
  if (packets.unchangedUpdate.insertId !== 0) {
    mismatches.push('Unchanged UPDATE insertId should be 0.');
  }
  if (!packets.unchangedUpdate.message) {
    mismatches.push('Unchanged UPDATE OK packet should include update-info text.');
  }
  if (packets.delete.insertId !== 0) {
    mismatches.push('DELETE insertId should be 0.');
  }

  return {
    status: mismatches.length === 0 ? 'MATCH' : 'MISMATCH',
    mismatches,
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
  let report = null;

  try {
    await connect(connection);
    connected = true;

    step = 'verify selected database';
    const { results: databaseRows } = await query(connection, 'SELECT DATABASE() AS selected_database;');
    if (databaseRows?.[0]?.selected_database !== config.database) {
      throw new Error(`Logical database mismatch: expected ${config.database}, got ${databaseRows?.[0]?.selected_database ?? 'NULL'}`);
    }
    schemaVerified = true;

    step = 'create diagnostic table';
    await query(connection, `
      CREATE TABLE ${TABLE_NAME} (
        id BIGINT AUTO_INCREMENT PRIMARY KEY,
        score INT NOT NULL
      );
    `);
    tableCreated = true;

    step = 'insert row';
    const { results: insert } = await query(
      connection,
      `INSERT INTO ${TABLE_NAME} (score) VALUES (?);`,
      [10],
    );
    assert.equal(insert.affectedRows, 1);
    assert.ok(Number.isSafeInteger(insert.insertId));
    assert.ok(insert.insertId > 0);

    step = 'update row to a different value';
    const { results: changedUpdate } = await query(
      connection,
      `UPDATE ${TABLE_NAME} SET score = ? WHERE id = ?;`,
      [11, insert.insertId],
    );

    step = 'verify changed update';
    const { results: changedRows } = await query(
      connection,
      `SELECT id, score FROM ${TABLE_NAME} WHERE id = ?;`,
      [insert.insertId],
    );
    assert.equal(changedRows.length, 1);
    assert.equal(changedRows[0].score, 11);

    step = 'update row to the same value';
    const { results: unchangedUpdate } = await query(
      connection,
      `UPDATE ${TABLE_NAME} SET score = ? WHERE id = ?;`,
      [11, insert.insertId],
    );

    step = 'delete row';
    const { results: deleteResult } = await query(
      connection,
      `DELETE FROM ${TABLE_NAME} WHERE id = ?;`,
      [insert.insertId],
    );
    assert.equal(deleteResult.affectedRows, 1);

    step = 'verify deletion';
    const { results: remainingRows } = await query(
      connection,
      `SELECT COUNT(*) AS remaining FROM ${TABLE_NAME};`,
    );
    assert.equal(Number(remainingRows[0].remaining), 0);

    const packets = {
      insert: packetSummary(insert),
      changedUpdate: packetSummary(changedUpdate),
      unchangedUpdate: packetSummary(unchangedUpdate),
      delete: packetSummary(deleteResult),
    };

    report = {
      execution: 'PASS',
      packets,
      dataChecks: {
        changedUpdateReadback: changedRows[0],
        remainingRows: Number(remainingRows[0].remaining),
      },
      compatibility: comparePackets(packets),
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
        error.testStep = 'cleanup diagnostic table';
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
    failure.cleanupError = cleanupError ? errorSummary(cleanupError) : null;
    failure.endError = endError ? errorSummary(endError) : null;
    throw failure;
  }

  console.log(JSON.stringify({
    diagnostic: 'COMPLETE',
    ...report,
    cleanup: 'PASS',
  }, null, 2));
}

main().catch((error) => {
  console.error(JSON.stringify({
    diagnostic: 'FAIL',
    error: errorSummary(error),
    cleanupError: error.cleanupError || null,
    endError: error.endError || null,
  }, null, 2));
  process.exitCode = 1;
});
