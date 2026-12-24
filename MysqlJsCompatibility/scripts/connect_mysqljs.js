'use strict';

const mysql = require('mysql');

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

function query(connection, sql) {
  return new Promise((resolve, reject) => {
    connection.query(sql, (error, results, fields) => {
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
  };
}

async function main() {
  const connection = mysql.createConnection(loadConnectionConfig());
  let connected = false;

  try {
    await connect(connection);
    connected = true;

    const sql = `
      SELECT
        VERSION() AS server_version,
        DATABASE() AS logical_database,
        CURRENT_USER() AS current_user,
        current_setting('server_encoding') AS server_encoding,
        current_setting('client_encoding') AS client_encoding,
        current_setting('standard_conforming_strings') AS standard_conforming_strings;
    `;
    const { results, fields } = await query(connection, sql);

    console.log(JSON.stringify({
      baseline: 'PASS',
      result: results[0],
      fields: fields.map((field) => ({
        name: field.name,
        type: field.type,
        length: field.length,
        charsetNr: field.charsetNr,
      })),
    }, null, 2));
  } finally {
    if (connected) {
      await end(connection);
    } else {
      connection.destroy();
    }
  }
}

main().catch((error) => {
  console.error(JSON.stringify({
    baseline: 'FAIL',
    error: summarizeError(error),
  }, null, 2));
  process.exitCode = 1;
});
