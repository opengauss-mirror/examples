'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const Module = require('node:module');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const expectedDatabase = 'test_schema';
const environment = {
  OG_MYSQL_HOST: '127.0.0.1',
  OG_MYSQL_USER: 'test_user',
  OG_MYSQL_PASSWORD: 'not-a-real-password',
  OG_MYSQL_DATABASE: expectedDatabase,
};

function fakeConnection(scenario, calls) {
  let databaseChecks = 0;
  return {
    connect(callback) {
      calls.push('connect');
      callback(scenario === 'connect-failure' ? new Error('connect failed') : null);
    },
    query(sql, values, callback) {
      if (typeof values === 'function') {
        callback = values;
      }
      const normalized = sql.trim().replace(/\s+/g, ' ');
      calls.push(normalized);
      if (normalized.startsWith('SELECT DATABASE()')) {
        databaseChecks += 1;
        const selected = scenario === 'wrong-schema' ||
          (scenario === 'changed-before-cleanup' && databaseChecks > 1) ? null : expectedDatabase;
        callback(null, [{ selected_database: selected }], []);
      } else if (normalized.startsWith('CREATE TABLE ')) {
        callback(scenario === 'create-failure' ? new Error('create failed') : null, {}, []);
      } else if (normalized.startsWith('DROP TABLE ')) {
        callback(null, {}, []);
      } else if (normalized.startsWith('INSERT INTO ')) {
        callback(new Error('insert failed'));
      } else {
        callback(new Error(`unexpected SQL: ${normalized}`));
      }
    },
    end(callback) {
      calls.push('end');
      callback(null);
    },
    destroy() {
      calls.push('destroy');
    },
  };
}

function countSql(calls, prefix) {
  return calls.filter((call) => call.startsWith(prefix)).length;
}

function loadHelperWithFakeMysql(createConnection) {
  const helperPath = require.resolve('./helpers/mysql');
  delete require.cache[helperPath];
  const originalLoad = Module._load;
  Module._load = function load(request, parent, isMain) {
    if (request === 'mysql' && parent?.filename === helperPath) {
      return { createConnection };
    }
    return originalLoad.call(this, request, parent, isMain);
  };
  try {
    return require(helperPath);
  } finally {
    Module._load = originalLoad;
  }
}

test('withTestTables only drops tables created in a verified schema', async () => {
  const savedEnvironment = Object.fromEntries(
    Object.keys(environment).map((name) => [name, process.env[name]]),
  );
  Object.assign(process.env, environment);
  let scenario;
  let calls;
  const helper = loadHelperWithFakeMysql(() => fakeConnection(scenario, calls));
  const definitions = [{
    tableName: 'test_mysqljs_safety',
    createSql: 'CREATE TABLE test_mysqljs_safety (id INT)',
  }];
  try {
    for (const current of [
      'connect-failure', 'wrong-schema', 'create-failure', 'body-failure', 'changed-before-cleanup', 'success',
    ]) {
      scenario = current;
      calls = [];
      let error = null;
      try {
        await helper.withTestTables(definitions, async () => {
          if (current === 'body-failure') {
            throw new Error('body failed');
          }
        });
      } catch (caught) {
        error = caught;
      }
      assert.equal(error === null, current === 'success', current);
      assert.equal(countSql(calls, 'CREATE TABLE '),
        ['connect-failure', 'wrong-schema'].includes(current) ? 0 : 1, current);
      assert.equal(countSql(calls, 'DROP TABLE '),
        ['body-failure', 'success'].includes(current) ? 1 : 0, current);
      assert.equal(calls.at(-1), current === 'connect-failure' ? 'destroy' : 'end', current);
      if (!['connect-failure', 'wrong-schema'].includes(current)) {
        assert.ok(calls.indexOf('SELECT DATABASE() AS selected_database;') < calls.findIndex(
          (call) => call.startsWith('CREATE TABLE ')), current);
      }
    }
  } finally {
    for (const [name, value] of Object.entries(savedEnvironment)) {
      if (value === undefined) {
        delete process.env[name];
      } else {
        process.env[name] = value;
      }
    }
  }
});

async function runDiagnosticScript(scriptName, scenario) {
  const calls = [];
  const connection = fakeConnection(scenario, calls);
  const source = fs.readFileSync(path.join(__dirname, '..', 'scripts', scriptName), 'utf8');
  const entryAt = source.lastIndexOf('main().catch(');
  assert.notEqual(entryAt, -1);
  const context = {
    require(name) {
      return name === 'mysql' ? { createConnection: () => connection } : require(name);
    },
    process: { env: environment },
    console: { log() {}, error() {} },
  };
  vm.runInNewContext(source.slice(0, entryAt) + 'globalThis.completion = main();', context);
  let error = null;
  try {
    await context.completion;
  } catch (caught) {
    error = caught;
  }
  return { calls, error };
}

for (const scriptName of ['crud_mysqljs.js', 'diagnose_ok_packets.js']) {
  test(`${scriptName} does not drop a table unless its own CREATE succeeded`, async () => {
    for (const scenario of ['connect-failure', 'wrong-schema', 'create-failure', 'insert-failure']) {
      const { calls, error } = await runDiagnosticScript(scriptName, scenario);
      assert.ok(error, scenario);
      assert.equal(countSql(calls, 'CREATE TABLE '),
        ['connect-failure', 'wrong-schema'].includes(scenario) ? 0 : 1, scenario);
      assert.equal(countSql(calls, 'DROP TABLE '), scenario === 'insert-failure' ? 1 : 0, scenario);
      assert.equal(calls.at(-1), scenario === 'connect-failure' ? 'destroy' : 'end', scenario);
      const create = calls.find((call) => call.startsWith('CREATE TABLE '));
      if (create) {
        assert.match(create, /^CREATE TABLE test_mysqljs_[a-z0-9_]+_[0-9a-f]{16} /);
      }
    }
  });
}
