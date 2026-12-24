'use strict';

const assert = require('node:assert/strict');
const mysql = require('mysql');
const { loadConnectionConfig } = require('../helpers/config');

function createPool(overrides = {}) {
  return mysql.createPool({
    ...loadConnectionConfig(),
    ...overrides,
  });
}

function poolQuery(pool, sql, values = []) {
  return new Promise((resolve, reject) => {
    pool.query(sql, values, (error, results, fields) => {
      if (error) return reject(error);
      resolve({ results, fields });
    });
  });
}

function getPoolConnection(pool) {
  return new Promise((resolve, reject) => {
    pool.getConnection((error, connection) => error ? reject(error) : resolve(connection));
  });
}

function connectionQuery(connection, sql, values = []) {
  return new Promise((resolve, reject) => {
    connection.query(sql, values, (error, results, fields) => {
      if (error) return reject(error);
      resolve({ results, fields });
    });
  });
}

function endPool(pool) {
  return new Promise((resolve, reject) => {
    pool.end((error) => error ? reject(error) : resolve());
  });
}

async function withPool(overrides, testBody) {
  const pool = createPool(overrides);
  let returnValue;
  let primaryError = null;
  let endError = null;
  try {
    returnValue = await testBody(pool);
  } catch (error) {
    primaryError = error;
  }
  try {
    await endPool(pool);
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
  if (endError) throw endError;
  return returnValue;
}

async function tcPool001QueryThroughPool() {
  await withPool({ connectionLimit: 2 }, async (pool) => {
    const { results: rows } = await poolQuery(pool, 'SELECT ? AS answer;', [42]);
    assert.equal(rows.length, 1);
    assert.equal(rows[0].answer, 42);
  });
}

async function tcPool002AcquireAndReleaseConnection() {
  await withPool({ connectionLimit: 1 }, async (pool) => {
    const connectionA = await getPoolConnection(pool);
    let firstThreadId;
    try {
      firstThreadId = connectionA.threadId;
      const { results: firstRows } = await connectionQuery(connectionA, 'SELECT ? AS phase;', ['first']);
      assert.equal(firstRows[0].phase, 'first');
    } finally {
      connectionA.release();
    }

    const connectionB = await getPoolConnection(pool);
    try {
      assert.equal(connectionB.threadId, firstThreadId);
      const { results: secondRows } = await connectionQuery(connectionB, 'SELECT ? AS phase;', ['second']);
      assert.equal(secondRows[0].phase, 'second');
    } finally {
      connectionB.release();
    }
  });
}

async function tcPool003RespectConnectionLimit() {
  await withPool({ connectionLimit: 1, waitForConnections: true }, async (pool) => {
    let connectionA = await getPoolConnection(pool);
    let connectionB = null;
    let secondAcquired = false;
    const secondPromise = getPoolConnection(pool).then((connection) => {
      secondAcquired = true;
      return connection;
    });
    try {
      await new Promise((resolve) => setTimeout(resolve, 100));
      assert.equal(secondAcquired, false);
      connectionA.release();
      connectionA = null;
      connectionB = await secondPromise;
      assert.equal(secondAcquired, true);
      const { results: rows } = await connectionQuery(connectionB, 'SELECT ? AS queued;', [1]);
      assert.equal(rows[0].queued, 1);
    } finally {
      if (connectionB) connectionB.release();
      if (connectionA) connectionA.release();
    }
  });
}

async function tcPool004RunConcurrentQueries() {
  await withPool({ connectionLimit: 2, waitForConnections: true }, async (pool) => {
    const results = await Promise.all(
      Array.from({ length: 10 }, async (_, index) => {
        const { results: rows } = await poolQuery(pool, 'SELECT ? AS sequence_number;', [index]);
        return rows[0].sequence_number;
      }),
    );
    assert.deepEqual(results, [0, 1, 2, 3, 4, 5, 6, 7, 8, 9]);
  });
}

async function tcPool005EndPoolAndRejectFurtherWork() {
  const pool = createPool({ connectionLimit: 1 });
  let ended = false;
  try {
    const { results: rows } = await poolQuery(pool, 'SELECT ? AS before_end;', [1]);
    assert.equal(rows[0].before_end, 1);
    await endPool(pool);
    ended = true;
    const error = await new Promise((resolve) => {
      pool.query('SELECT 2 AS after_end;', (queryError) => resolve(queryError));
    });
    assert.ok(error);
    assert.equal(error.code, 'POOL_CLOSED');
  } finally {
    if (!ended) await endPool(pool);
  }
}

module.exports = {
  tcPool001QueryThroughPool,
  tcPool002AcquireAndReleaseConnection,
  tcPool003RespectConnectionLimit,
  tcPool004RunConcurrentQueries,
  tcPool005EndPoolAndRejectFurtherWork,
};
