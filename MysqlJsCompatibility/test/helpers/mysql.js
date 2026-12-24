'use strict';

const mysql = require('mysql');
const { loadConnectionConfig } = require('./config');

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

function beginTransaction(connection) {
  return new Promise((resolve, reject) => {
    connection.beginTransaction((error) => error ? reject(error) : resolve());
  });
}

function commit(connection) {
  return new Promise((resolve, reject) => {
    connection.commit((error) => error ? reject(error) : resolve());
  });
}

function rollback(connection) {
  return new Promise((resolve, reject) => {
    connection.rollback((error) => error ? reject(error) : resolve());
  });
}

async function openConnection(overrides = {}) {
  const connection = mysql.createConnection(loadConnectionConfig(overrides));
  try {
    await connect(connection);
    return connection;
  } catch (error) {
    connection.destroy();
    throw error;
  }
}

async function withConnection(testBody, overrides = {}) {
  const connection = await openConnection(overrides);
  let returnValue;
  let primaryError = null;
  let endError = null;
  try {
    returnValue = await testBody(connection);
  } catch (error) {
    primaryError = error;
  }
  try {
    await end(connection);
  } catch (error) {
    endError = error;
  }
  if (primaryError) {
    primaryError.endError = endError ? {
      code: endError.code || null,
      message: endError.message || null,
    } : null;
    throw primaryError;
  }
  if (endError) {
    throw endError;
  }
  return returnValue;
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

function assertSafeTableName(tableName) {
  if (!/^test_mysqljs_[a-z0-9_]+$/.test(tableName)) {
    throw new Error(`Unsafe test table name: ${tableName}`);
  }
}

async function verifySelectedDatabase(connection, expectedDatabase) {
  const { results: rows } = await query(connection, 'SELECT DATABASE() AS selected_database;');
  const actualDatabase = rows?.[0]?.selected_database ?? null;
  if (actualDatabase !== expectedDatabase) {
    throw new Error(`Logical database mismatch: expected ${expectedDatabase}, got ${actualDatabase}`);
  }
}

async function withTestTables(tableDefinitions, testBody, overrides = {}) {
  if (!Array.isArray(tableDefinitions) || tableDefinitions.length === 0) {
    throw new Error('At least one test table definition is required');
  }
  const tableNames = tableDefinitions.map(({ tableName }) => {
    assertSafeTableName(tableName);
    return tableName;
  });
  if (new Set(tableNames).size !== tableNames.length) {
    throw new Error('Test table names must be unique');
  }

  const config = loadConnectionConfig(overrides);
  const connection = mysql.createConnection(config);
  let connected = false;
  let schemaVerified = false;
  const createdTableNames = [];
  let returnValue;
  let primaryError = null;
  const cleanupErrors = [];

  try {
    await connect(connection);
    connected = true;
    await verifySelectedDatabase(connection, config.database);
    schemaVerified = true;
    for (const { tableName, createSql } of tableDefinitions) {
      await query(connection, createSql);
      createdTableNames.push(tableName);
    }
    returnValue = await testBody(connection);
  } catch (error) {
    primaryError = error;
  }

  if (connected) {
    let canCleanup = false;
    if (schemaVerified && createdTableNames.length > 0) {
      try {
        await verifySelectedDatabase(connection, config.database);
        canCleanup = true;
      } catch (error) {
        cleanupErrors.push({ phase: 'verify database before cleanup', error });
      }
    }
    if (canCleanup) {
      for (const tableName of [...createdTableNames].reverse()) {
        try {
          await query(connection, `DROP TABLE IF EXISTS ${tableName};`);
        } catch (error) {
          cleanupErrors.push({ phase: `drop table ${tableName}`, error });
        }
      }
    }
    try {
      await end(connection);
    } catch (error) {
      cleanupErrors.push({ phase: 'end connection', error });
    }
  } else {
    connection.destroy();
  }

  if (primaryError) {
    primaryError.cleanupErrors = cleanupErrors.map(({ phase, error }) => ({
      phase,
      code: error.code || null,
      message: error.message || null,
    }));
    throw primaryError;
  }
  if (cleanupErrors.length > 0) {
    const cleanupError = new Error('Test cleanup failed');
    cleanupError.cleanupErrors = cleanupErrors;
    throw cleanupError;
  }

  return returnValue;
}

async function withTestTable(tableName, createSql, testBody, overrides = {}) {
  return withTestTables([{ tableName, createSql }], testBody, overrides);
}

module.exports = {
  beginTransaction,
  closeConnection: end,
  commit,
  openConnection,
  packetSummary,
  query,
  rollback,
  withConnection,
  withTestTable,
  withTestTables,
};
