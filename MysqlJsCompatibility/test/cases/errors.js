'use strict';

const assert = require('node:assert/strict');
const {
  closeConnection,
  openConnection,
  query,
  withConnection,
  withTestTable,
} = require('../helpers/mysql');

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
  };
}

async function captureConnectionError(overrides) {
  try {
    const connection = await openConnection(overrides);
    await closeConnection(connection);
  } catch (error) {
    return error;
  }
  throw new Error('Expected connection attempt to fail');
}

async function tcErr001ReportWrongPort(t) {
  const error = await captureConnectionError({ port: 1, connectTimeout: 1000 });
  assert.ok(['ECONNREFUSED', 'ETIMEDOUT', 'EHOSTUNREACH'].includes(error.code));
  assert.equal(error.fatal, true);
  t.diagnostic(JSON.stringify(errorSummary(error)));
}

async function tcErr002ReportWrongPassword(t) {
  const error = await captureConnectionError({ password: 'wrong-password-for-negative-test' });
  assert.equal(error.fatal, true);
  const summary = errorSummary(error);
  assert.ok(!JSON.stringify(summary).includes(process.env.OG_MYSQL_PASSWORD));
  t.diagnostic(JSON.stringify(summary));
  assert.deepEqual(
    { code: error.code, errno: error.errno, sqlState: error.sqlState },
    { code: 'ER_ACCESS_DENIED_ERROR', errno: 1045, sqlState: '28000' },
    `Unexpected authentication error mapping: ${JSON.stringify(summary)}`,
  );
}

async function tcErr003ReportUnknownDatabase(t) {
  let connection = null;
  let connectError = null;
  let selectedDatabase = null;
  try {
    connection = await openConnection({ database: 'test_mysqljs_missing_schema' });
    const { results: rows } = await query(connection, 'SELECT DATABASE() AS selected_database;');
    selectedDatabase = rows[0].selected_database;
  } catch (error) {
    connectError = error;
  } finally {
    if (connection) await closeConnection(connection);
  }
  t.diagnostic(JSON.stringify({
    requestedDatabase: 'test_mysqljs_missing_schema',
    selectedDatabase,
    error: connectError ? errorSummary(connectError) : null,
  }));
  assert.ok(connectError, `Expected unknown database to fail, but connected with DATABASE()=${selectedDatabase}`);
  assert.equal(connectError.fatal, true);
  assert.deepEqual(
    { code: connectError.code, errno: connectError.errno, sqlState: connectError.sqlState },
    { code: 'ER_BAD_DB_ERROR', errno: 1049, sqlState: '42000' },
    `Unexpected unknown-database error mapping: ${JSON.stringify(errorSummary(connectError))}`,
  );
}

async function tcErr004ReportQueryErrors(t) {
  await withConnection(async (connection) => {
    let missingTableError = null;
    try {
      await query(connection, 'SELECT * FROM test_mysqljs_missing_table;');
    } catch (error) {
      missingTableError = error;
    }
    assert.ok(missingTableError);
    assert.notEqual(missingTableError.fatal, true);
    const { results: afterMissingTable } = await query(connection, 'SELECT ? AS connection_alive;', [1]);
    assert.equal(afterMissingTable[0].connection_alive, 1);

    let syntaxError = null;
    try {
      await query(connection, 'SELEC invalid_syntax;');
    } catch (error) {
      syntaxError = error;
    }
    assert.ok(syntaxError);
    assert.notEqual(syntaxError.fatal, true);
    const { results: afterSyntaxError } = await query(connection, 'SELECT ? AS connection_alive;', [2]);
    assert.equal(afterSyntaxError[0].connection_alive, 2);
    const summaries = {
      missingTable: errorSummary(missingTableError),
      syntax: errorSummary(syntaxError),
    };
    t.diagnostic(JSON.stringify(summaries));
    assert.deepEqual(
      {
        missingTable: {
          code: missingTableError.code,
          errno: missingTableError.errno,
          sqlState: missingTableError.sqlState,
        },
        syntax: {
          code: syntaxError.code,
          errno: syntaxError.errno,
          sqlState: syntaxError.sqlState,
        },
      },
      {
        missingTable: { code: 'ER_NO_SUCH_TABLE', errno: 1146, sqlState: '42S02' },
        syntax: { code: 'ER_PARSE_ERROR', errno: 1064, sqlState: '42000' },
      },
      `Unexpected query error mapping: ${JSON.stringify(summaries)}`,
    );
  });
}

async function tcErr005ReportDuplicateKey(t) {
  const tableName = 'test_mysqljs_err_005';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, unique_value VARCHAR(32) UNIQUE NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, unique_value) VALUES (?, ?);`, [1, 'duplicate']);
      let duplicateError = null;
      try {
        await query(connection, `INSERT INTO ${tableName} (id, unique_value) VALUES (?, ?);`, [2, 'duplicate']);
      } catch (error) {
        duplicateError = error;
      }
      assert.ok(duplicateError);
      const { results: rows } = await query(connection, `SELECT COUNT(*) AS row_count FROM ${tableName};`);
      assert.equal(Number(rows[0].row_count), 1);
      assert.notEqual(duplicateError.fatal, true);
      assert.match(duplicateError.sql, /^INSERT INTO test_mysqljs_err_005/);
      const summary = errorSummary(duplicateError);
      t.diagnostic(JSON.stringify(summary));
      assert.deepEqual(
        { code: duplicateError.code, errno: duplicateError.errno, sqlState: duplicateError.sqlState },
        { code: 'ER_DUP_ENTRY', errno: 1062, sqlState: '23000' },
        `Unexpected duplicate-key error mapping: ${JSON.stringify(summary)}`,
      );
    },
  );
}

async function tcErr006HandleConnectionLoss(t) {
  const connectionA = await openConnection();
  let connectionKilled = false;
  let terminateError = null;
  let emittedError = null;
  let reuseError = null;
  connectionA.once('error', (error) => {
    emittedError = error;
  });
  try {
    const threadId = connectionA.threadId;
    assert.ok(Number.isInteger(threadId) && threadId > 0);
    try {
      await query(connectionA, 'SELECT pg_terminate_backend(pg_backend_pid());');
    } catch (error) {
      terminateError = error;
    }
    await new Promise((resolve) => setTimeout(resolve, 50));
    try {
      await query(connectionA, 'SELECT 1 AS should_fail;');
    } catch (error) {
      reuseError = error;
    }
    connectionKilled = true;
  } finally {
    if (connectionKilled) {
      connectionA.destroy();
    } else {
      try {
        await closeConnection(connectionA);
      } catch {
        connectionA.destroy();
      }
    }
  }
  let reconnected = false;
  await withConnection(async (newConnection) => {
    const { results: rows } = await query(newConnection, 'SELECT ? AS reconnected;', [1]);
    assert.equal(rows[0].reconnected, 1);
    reconnected = true;
  });
  const observedErrors = [terminateError, emittedError, reuseError].filter(Boolean);
  t.diagnostic(JSON.stringify({
    terminateError: terminateError ? errorSummary(terminateError) : null,
    emittedError: emittedError ? errorSummary(emittedError) : null,
    reuseError: reuseError ? errorSummary(reuseError) : null,
    reconnected,
  }));
  assert.ok(terminateError, 'Expected self-termination query to return an error');
  assert.ok(reuseError, 'Expected terminated connection to reject reuse');
  assert.ok(observedErrors.some((error) => error.fatal === true), 'Expected at least one fatal connection error');
}

module.exports = {
  tcErr001ReportWrongPort,
  tcErr002ReportWrongPassword,
  tcErr003ReportUnknownDatabase,
  tcErr004ReportQueryErrors,
  tcErr005ReportDuplicateKey,
  tcErr006HandleConnectionLoss,
};
