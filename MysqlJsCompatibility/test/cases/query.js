'use strict';

const assert = require('node:assert/strict');
const { query, withTestTable, withTestTables } = require('../helpers/mysql');

async function tcQuery001FilterWithWhereComparisons() {
  const tableName = 'test_mysqljs_query_001';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, display_name VARCHAR(32) NOT NULL, score INT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, display_name, score) VALUES ?;`, [[
        [1, 'one', 5], [2, 'two', 10], [3, 'three', 15], [4, 'four', 20], [5, 'five', 25],
      ]]);
      const { results: equalRows } = await query(connection, `SELECT id FROM ${tableName} WHERE score = ?;`, [15]);
      assert.deepEqual(equalRows.map((row) => row.id), [3]);
      const { results: rangeRows } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE score >= ? AND score < ? ORDER BY id;`,
        [10, 25],
      );
      assert.deepEqual(rangeRows.map((row) => row.id), [2, 3, 4]);
      const { results: betweenRows } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE score BETWEEN ? AND ? ORDER BY id;`,
        [10, 20],
      );
      assert.deepEqual(betweenRows.map((row) => row.id), [2, 3, 4]);
    },
  );
}

async function tcQuery002FilterWithLikeAndIn() {
  const tableName = 'test_mysqljs_query_002';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, display_name VARCHAR(32) NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, display_name) VALUES ?;`, [[
        [1, 'alpha'], [2, 'alphabet'], [3, 'beta'], [4, 'gamma'], [5, 'delta'],
      ]]);
      const { results: likeRows } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE display_name LIKE ? ORDER BY id;`,
        ['alpha%'],
      );
      assert.deepEqual(likeRows.map((row) => row.id), [1, 2]);
      const { results: inRows } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE id IN (?) ORDER BY id;`,
        [[1, 3, 5]],
      );
      assert.deepEqual(inRows.map((row) => row.id), [1, 3, 5]);
    },
  );
}

async function tcQuery003CombineAndOrPredicates() {
  const tableName = 'test_mysqljs_query_003';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, state VARCHAR(16) NOT NULL, score INT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, state, score) VALUES ?;`, [[
        [1, 'inactive', 10], [2, 'active', 30], [3, 'inactive', 30], [4, 'active', 5],
      ]]);
      const { results: parenthesized } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE state = ? AND (score >= ? OR id = ?) ORDER BY id;`,
        ['active', 20, 1],
      );
      assert.deepEqual(parenthesized.map((row) => row.id), [2]);
      const { results: precedence } = await query(
        connection,
        `SELECT id FROM ${tableName} WHERE state = ? AND score >= ? OR id = ? ORDER BY id;`,
        ['active', 20, 1],
      );
      assert.deepEqual(precedence.map((row) => row.id), [1, 2]);
    },
  );
}

async function tcQuery004OrderAndLimitRows() {
  const tableName = 'test_mysqljs_query_004';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, score INT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, score) VALUES ?;`, [[
        [1, 20], [2, 30], [3, 30], [4, 10], [5, 40],
      ]]);
      const { results: rows } = await query(
        connection,
        `SELECT id, score FROM ${tableName} ORDER BY score DESC, id ASC LIMIT ?;`,
        [3],
      );
      assert.deepEqual(rows.map((row) => [row.id, row.score]), [[5, 40], [2, 30], [3, 30]]);
    },
  );
}

async function tcQuery005PaginateWithoutGaps() {
  const tableName = 'test_mysqljs_query_005';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, display_name VARCHAR(32) NOT NULL);`,
    async (connection) => {
      const fixture = Array.from({ length: 7 }, (_, index) => [index + 1, `row-${index + 1}`]);
      await query(connection, `INSERT INTO ${tableName} (id, display_name) VALUES ?;`, [fixture]);
      const collectedIds = [];
      for (const offset of [0, 3, 6]) {
        const { results: page } = await query(
          connection,
          `SELECT id FROM ${tableName} ORDER BY id LIMIT ? OFFSET ?;`,
          [3, offset],
        );
        collectedIds.push(...page.map((row) => row.id));
      }
      assert.deepEqual(collectedIds, [1, 2, 3, 4, 5, 6, 7]);
      assert.equal(new Set(collectedIds).size, 7);
    },
  );
}

async function tcQuery006JoinRelatedTables() {
  const parentTable = 'test_mysqljs_query_006_parent';
  const childTable = 'test_mysqljs_query_006_child';
  await withTestTables(
    [
      { tableName: parentTable, createSql: `CREATE TABLE ${parentTable} (id INT PRIMARY KEY, display_name VARCHAR(32) NOT NULL);` },
      { tableName: childTable, createSql: `CREATE TABLE ${childTable} (id INT PRIMARY KEY, parent_id INT NOT NULL, label VARCHAR(32) NOT NULL);` },
    ],
    async (connection) => {
      await query(connection, `INSERT INTO ${parentTable} (id, display_name) VALUES ?;`, [[[1, 'parent-1'], [2, 'parent-2']]]);
      await query(connection, `INSERT INTO ${childTable} (id, parent_id, label) VALUES ?;`, [[[10, 1, 'child-a'], [11, 1, 'child-b']]]);
      const { results: innerRows } = await query(
        connection,
        `SELECT p.id AS parent_id, c.id AS child_id FROM ${parentTable} p INNER JOIN ${childTable} c ON c.parent_id = p.id ORDER BY c.id;`,
      );
      assert.deepEqual(innerRows.map((row) => [row.parent_id, row.child_id]), [[1, 10], [1, 11]]);
      const { results: leftRows } = await query(
        connection,
        `SELECT p.id AS parent_id, c.id AS child_id FROM ${parentTable} p LEFT JOIN ${childTable} c ON c.parent_id = p.id ORDER BY p.id, c.id;`,
      );
      assert.deepEqual(leftRows.map((row) => [row.parent_id, row.child_id]), [[1, 10], [1, 11], [2, null]]);
    },
  );
}

async function tcQuery007AggregateAndGroupRows() {
  const tableName = 'test_mysqljs_query_007';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, category VARCHAR(8) NOT NULL, amount INT NOT NULL);`,
    async (connection) => {
      await query(connection, `INSERT INTO ${tableName} (id, category, amount) VALUES ?;`, [[
        [1, 'A', 10], [2, 'A', 20], [3, 'B', 5], [4, 'B', 15], [5, 'B', 25],
      ]]);
      const { results: rows } = await query(
        connection,
        `SELECT category, COUNT(*) AS item_count, SUM(amount) AS total, AVG(amount) AS average FROM ${tableName} GROUP BY category HAVING COUNT(*) >= ? ORDER BY category;`,
        [2],
      );
      assert.deepEqual(
        rows.map((row) => ({
          category: row.category,
          itemCount: Number(row.item_count),
          total: Number(row.total),
          average: Number(row.average),
        })),
        [
          { category: 'A', itemCount: 2, total: 30, average: 15 },
          { category: 'B', itemCount: 3, total: 45, average: 15 },
        ],
      );
    },
  );
}

async function tcQuery008InspectFieldMetadata() {
  const tableName = 'test_mysqljs_query_008';
  await withTestTable(
    tableName,
    `CREATE TABLE ${tableName} (id INT PRIMARY KEY, display_name VARCHAR(32) NOT NULL, created_at DATETIME NOT NULL);`,
    async (connection) => {
      await query(
        connection,
        `INSERT INTO ${tableName} (id, display_name, created_at) VALUES (?, ?, ?);`,
        [1, 'metadata', '2026-09-18 12:34:56'],
      );
      const { results: rows, fields } = await query(
        connection,
        `SELECT id AS item_id, display_name AS item_name, created_at AS item_created FROM ${tableName} WHERE id = ?;`,
        [1],
      );
      assert.equal(rows.length, 1);
      assert.deepEqual(fields.map((field) => field.name), ['item_id', 'item_name', 'item_created']);
      assert.equal(fields.length, 3);
      const fieldMetadata = fields.map((field) => ({
        name: field.name,
        orgName: field.orgName,
        table: field.table,
        orgTable: field.orgTable,
        db: field.db,
        catalog: field.catalog,
        type: field.type,
        length: field.length,
        charsetNr: field.charsetNr,
        flags: field.flags,
        decimals: field.decimals,
        zeroFill: field.zeroFill,
        protocol41: field.protocol41,
      }));
      for (const field of fields) {
        assert.equal(
          field.table,
          tableName,
          `Unexpected FieldPacket metadata: ${JSON.stringify(fieldMetadata)}`,
        );
        assert.equal(typeof field.type, 'number');
        assert.ok(field.length > 0);
        assert.equal(typeof field.charsetNr, 'number');
      }
    },
  );
}

module.exports = {
  tcQuery001FilterWithWhereComparisons,
  tcQuery002FilterWithLikeAndIn,
  tcQuery003CombineAndOrPredicates,
  tcQuery004OrderAndLimitRows,
  tcQuery005PaginateWithoutGaps,
  tcQuery006JoinRelatedTables,
  tcQuery007AggregateAndGroupRows,
  tcQuery008InspectFieldMetadata,
};
