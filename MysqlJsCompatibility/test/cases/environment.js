'use strict';

const assert = require('node:assert/strict');
const mysqlPackage = require('mysql/package.json');
const projectPackage = require('../../package.json');
const packageLock = require('../../package-lock.json');
const { query, withConnection } = require('../helpers/mysql');

async function tcEnv001RecordClientVersions(t) {
  assert.equal(projectPackage.dependencies.mysql, '2.18.1');
  assert.equal(packageLock.packages['node_modules/mysql'].version, '2.18.1');
  assert.equal(mysqlPackage.name, 'mysql');
  assert.equal(mysqlPackage.version, '2.18.1');
  assert.equal(mysqlPackage.license, 'MIT');
  assert.match(process.version, /^v\d+\.\d+\.\d+$/);
  const npmUserAgent = process.env.npm_config_user_agent || '';
  assert.match(npmUserAgent, /npm\/\d+\.\d+\.\d+/);
  t.diagnostic(JSON.stringify({
    node: process.version,
    npmUserAgent,
    package: mysqlPackage.name,
    mysqlVersion: mysqlPackage.version,
    license: mysqlPackage.license,
    repository: mysqlPackage.repository,
  }));
}

async function tcEnv002RecordServerEnvironment(t) {
  await withConnection(async (connection) => {
    const { results: rows } = await query(connection, `
      SELECT
        VERSION() AS server_version,
        current_database() AS physical_database,
        DATABASE() AS logical_database,
        CURRENT_USER() AS current_user;
    `);
    assert.equal(rows.length, 1);
    assert.match(rows[0].server_version, /^\(openGauss /);
    assert.ok(rows[0].physical_database);
    assert.equal(rows[0].logical_database, process.env.OG_MYSQL_DATABASE);
    assert.equal(rows[0].current_user, process.env.OG_MYSQL_USER);
    t.diagnostic(JSON.stringify(rows[0]));
  });
}

async function tcEnv003VerifyBModeUtf8AndDolphin(t) {
  await withConnection(async (connection) => {
    const { results: rows } = await query(connection, `
      SELECT
        d.datname,
        d.datcompatibility,
        pg_encoding_to_char(d.encoding) AS database_encoding,
        current_setting('server_encoding') AS server_encoding,
        current_setting('client_encoding') AS client_encoding,
        e.extversion AS dolphin_version
      FROM pg_database d
      CROSS JOIN pg_extension e
      WHERE d.datname = current_database()
        AND e.extname = 'dolphin';
    `);
    assert.equal(rows.length, 1);
    assert.equal(rows[0].datcompatibility, 'B');
    assert.equal(rows[0].database_encoding, 'UTF8');
    assert.equal(rows[0].server_encoding, 'UTF8');
    assert.equal(rows[0].client_encoding, 'UTF8');
    assert.ok(rows[0].dolphin_version);
    t.diagnostic(JSON.stringify(rows[0]));
  });
}

async function tcEnv004VerifyTopologyAndSessionModes(t) {
  await withConnection(async (connection) => {
    const { results: rows } = await query(connection, `
      SELECT
        current_database() AS physical_database,
        DATABASE() AS logical_database,
        CURRENT_USER() AS current_user,
        current_setting('standard_conforming_strings') AS standard_conforming_strings,
        current_setting('dolphin.sql_mode') AS dolphin_sql_mode,
        current_setting('dolphin_server_port') AS dolphin_server_port;
    `);
    assert.equal(rows.length, 1);
    assert.equal(rows[0].logical_database, process.env.OG_MYSQL_DATABASE);
    assert.equal(rows[0].current_user, process.env.OG_MYSQL_USER);
    assert.equal(rows[0].standard_conforming_strings, 'off');
    assert.equal(rows[0].dolphin_server_port, process.env.OG_MYSQL_PORT || '3308');
    assert.ok(rows[0].physical_database);
    assert.ok(rows[0].dolphin_sql_mode);
    t.diagnostic(JSON.stringify(rows[0]));
  });
}

module.exports = {
  tcEnv001RecordClientVersions,
  tcEnv002RecordServerEnvironment,
  tcEnv003VerifyBModeUtf8AndDolphin,
  tcEnv004VerifyTopologyAndSessionModes,
};
