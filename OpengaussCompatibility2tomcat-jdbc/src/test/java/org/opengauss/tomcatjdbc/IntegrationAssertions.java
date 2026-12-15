package org.opengauss.tomcatjdbc;

import org.junit.jupiter.api.function.Executable;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayDeque;
import java.util.Collections;
import java.util.IdentityHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Set;

import static org.junit.jupiter.api.Assertions.*;

/** Assertions shared by the live database tests and isolated failure regressions. */
final class IntegrationAssertions {
    private IntegrationAssertions() { }


    @FunctionalInterface
    interface Cleanup {
        void run() throws Exception;
    }

    static void runWithCleanup(Cleanup work, Cleanup cleanup) throws Exception {
        Throwable failure = null;
        try {
            work.run();
        } catch (Exception | AssertionError exception) {
            failure = exception;
            throw exception;
        } finally {
            finishCleanup(failure, cleanup);
        }
    }

    static void finishCleanup(Throwable failure, Cleanup cleanup) throws Exception {
        try {
            cleanup.run();
        } catch (Exception | AssertionError cleanupFailure) {
            if (failure == null) {
                throw cleanupFailure;
            }
            failure.addSuppressed(cleanupFailure);
        }
    }

    static void createTestTable(Connection connection, String table, Runnable registerCleanup)
            throws SQLException {
        try (Statement statement = connection.createStatement()) {
            // The server may create the table before the client receives an error.
            registerCleanup.run();
            statement.execute("CREATE TABLE " + table + " ("
                    + "id BIGINT PRIMARY KEY, worker_no INT NOT NULL, content VARCHAR(128) NOT NULL)");
        }
    }

    static void dropTestTable(Connection connection, String table) throws SQLException {
        try (Statement statement = connection.createStatement()) {
            statement.execute("DROP TABLE IF EXISTS " + table);
        }
    }

    static void verifyGrantAndRevoke(Connection connection, String table) throws Exception {
        try (Statement statement = connection.createStatement()) {
            statement.execute("REVOKE SELECT ON " + table + " FROM PUBLIC");
            assertEquals(0, countPublicSelectGrant(connection, table));
            Throwable failure = null;
            try {
                statement.execute("GRANT SELECT ON " + table + " TO PUBLIC");
                assertEquals(1, countPublicSelectGrant(connection, table));
            } catch (Exception | AssertionError exception) {
                failure = exception;
                throw exception;
            } finally {
                finishCleanup(failure, () -> {
                    statement.execute("REVOKE SELECT ON " + table + " FROM PUBLIC");
                    assertEquals(0, countPublicSelectGrant(connection, table));
                });
            }
        }
    }

    private static int countPublicSelectGrant(Connection connection, String table) throws SQLException {
        try (PreparedStatement query = connection.prepareStatement(
                "SELECT COUNT(*) FROM information_schema.table_privileges "
                        + "WHERE table_schema = ? AND LOWER(table_name) = LOWER(?) AND grantee = 'PUBLIC' "
                        + "AND privilege_type = 'SELECT'")) {
            query.setString(1, metadataSchema(connection));
            query.setString(2, table);
            try (ResultSet resultSet = query.executeQuery()) {
                assertTrue(resultSet.next());
                return resultSet.getInt(1);
            }
        }
    }

    static int runCrudTransaction(javax.sql.DataSource pool, String table, int workerNo) throws Exception {
        long id = 1000L + workerNo;
        try (Connection connection = pool.getConnection()) {
            boolean originalAutoCommit = connection.getAutoCommit();
            Throwable failure = null;
            try {
                connection.setAutoCommit(false);
                String initialContent = "worker-" + workerNo;
                String updatedContent = initialContent + "-updated";
                try (PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO " + table + "(id, worker_no, content) VALUES (?, ?, ?)")) {
                    insert.setLong(1, id);
                    insert.setInt(2, workerNo);
                    insert.setString(3, initialContent);
                    assertEquals(1, insert.executeUpdate());
                }
                assertEquals(initialContent, workerContent(connection, table, id));
                try (PreparedStatement update = connection.prepareStatement(
                        "UPDATE " + table + " SET content = ? WHERE id = ?")) {
                    update.setString(1, updatedContent);
                    update.setLong(2, id);
                    assertEquals(1, update.executeUpdate());
                }
                assertEquals(updatedContent, workerContent(connection, table, id));
                try (PreparedStatement delete = connection.prepareStatement(
                        "DELETE FROM " + table + " WHERE id = ?")) {
                    delete.setLong(1, id);
                    assertEquals(1, delete.executeUpdate());
                }
                connection.commit();
                return workerNo;
            } catch (Exception | AssertionError exception) {
                failure = exception;
                throw exception;
            } finally {
                rollbackAndRestore(connection, originalAutoCommit, failure);
            }
        }
    }

    private static String workerContent(Connection connection, String table, long id) throws SQLException {
        try (PreparedStatement query = connection.prepareStatement(
                "SELECT content FROM " + table + " WHERE id = ?")) {
            query.setLong(1, id);
            try (ResultSet rows = query.executeQuery()) {
                assertTrue(rows.next());
                return rows.getString(1);
            }
        }
    }

    static SQLException verifyAuthenticationRejected(Executable connect) {
        SQLException failure = assertThrows(SQLException.class, connect);
        SQLException authentication = null;
        StringBuilder observed = new StringBuilder();
        ArrayDeque<Throwable> pending = new ArrayDeque<Throwable>();
        Set<Throwable> seen = Collections.newSetFromMap(new IdentityHashMap<Throwable, Boolean>());
        pending.add(failure);
        while (!pending.isEmpty()) {
            Throwable current = pending.removeFirst();
            if (!seen.add(current)) {
                continue;
            }
            String type = current.getClass().getSimpleName().toLowerCase(Locale.ROOT);
            assertFalse(type.contains("communications") || type.contains("timeout")
                            || current instanceof java.io.IOException,
                    "communication/pool timeout is not proof of rejected credentials");
            if (current instanceof SQLException) {
                SQLException sql = (SQLException) current;
                String state = sql.getSQLState();
                assertFalse(state != null && state.startsWith("08"),
                        "connection failure is not proof of rejected credentials");
                String message = sql.getMessage();
                boolean dolphinRejection = message != null
                        && message.matches("(?i)^failed in auth check, role:[^\\r\\n,]+$");
                observed.append('[').append(sql.getClass().getSimpleName())
                        .append(" SQLState=").append(state).append(" errorCode=").append(sql.getErrorCode())
                        .append(" dolphinRejection=").append(dolphinRejection).append(']');
                if (("28000".equals(state) && sql.getErrorCode() == 1045) || dolphinRejection) {
                    authentication = sql;
                }
                if (sql.getNextException() != null) {
                    pending.add(sql.getNextException());
                }
            }
            if (current.getCause() != null) {
                pending.add(current.getCause());
            }
        }
        assertNotNull(authentication,
                "expected a specific MySQL/Dolphin authentication rejection, not a generic connection failure: " + observed);
        return authentication;
    }

    static void verifyDdl(Connection connection, String table, String index) throws Exception {
        Throwable failure = null;
        try (Statement statement = connection.createStatement()) {
            statement.execute("CREATE TABLE " + table
                    + " (id BIGINT PRIMARY KEY, category VARCHAR(32), amount INT)");
            assertNotNull(findTable(connection, table), "CREATE TABLE must create the test table");
            statement.execute("CREATE INDEX " + index + " ON " + table + " (category)");
            assertTrue(indexExists(connection, table, index), "CREATE INDEX must create the specified index");
            statement.execute("ALTER TABLE " + table + " ADD COLUMN note VARCHAR(64)");
            assertTrue(columnExists(connection, table, "note"), "ALTER TABLE must add note");
            statement.execute("DROP TABLE " + table);
            assertNull(findTable(connection, table), "DROP TABLE must remove the test table");
        } catch (Exception | AssertionError exception) {
            failure = exception;
            throw exception;
        } finally {
            try (Statement cleanup = connection.createStatement()) {
                cleanup.execute("DROP TABLE IF EXISTS " + table);
                assertNull(findTable(connection, table), "DDL cleanup must leave no test table");
            } catch (Exception | AssertionError cleanupFailure) {
                if (failure == null) {
                    throw cleanupFailure;
                }
                failure.addSuppressed(cleanupFailure);
            }
        }
    }

    private static String findTable(Connection connection, String table) throws SQLException {
        // Connector/J getTables emits information_schema.TABLES, which Dolphin treats case-sensitively.
        try (PreparedStatement query = connection.prepareStatement(
                "SELECT table_name FROM information_schema.tables "
                        + "WHERE table_schema = ? AND LOWER(table_name) = LOWER(?)")) {
            query.setString(1, metadataSchema(connection));
            query.setString(2, table);
            try (ResultSet tables = query.executeQuery()) {
                return tables.next() ? tables.getString(1) : null;
            }
        }
    }

    private static boolean indexExists(Connection connection, String table, String index) throws SQLException {
        assertNotNull(findTable(connection, table));
        // Query openGauss's own catalog rather than MySQL-only information_schema.STATISTICS.
        try (PreparedStatement query = connection.prepareStatement(
                "SELECT COUNT(*) FROM pg_catalog.pg_indexes "
                        + "WHERE schemaname = ? AND LOWER(tablename) = LOWER(?) AND LOWER(indexname) = LOWER(?)")) {
            query.setString(1, metadataSchema(connection));
            query.setString(2, table);
            query.setString(3, index);
            try (ResultSet indexes = query.executeQuery()) {
                assertTrue(indexes.next());
                return indexes.getInt(1) == 1;
            }
        }
    }

    private static boolean columnExists(Connection connection, String table, String column) throws SQLException {
        try (PreparedStatement query = connection.prepareStatement(
                "SELECT COUNT(*) FROM information_schema.columns "
                        + "WHERE table_schema = ? AND LOWER(table_name) = LOWER(?) "
                        + "AND LOWER(column_name) = LOWER(?)")) {
            query.setString(1, metadataSchema(connection));
            query.setString(2, table);
            query.setString(3, column);
            try (ResultSet columns = query.executeQuery()) {
                assertTrue(columns.next());
                return columns.getInt(1) == 1;
            }
        }
    }

    private static String metadataSchema(Connection connection) throws SQLException {
        // Dolphin maps the MySQL URL's catalog/database component to the selected openGauss schema.
        String schema = "H2".equals(connection.getMetaData().getDatabaseProductName())
                ? connection.getSchema() : connection.getCatalog();
        assertNotNull(schema, "metadata checks need an explicitly selected schema");
        return schema;
    }

    static void closeAll(List<Connection> connections, Throwable failure) throws SQLException {
        SQLException cleanupFailure = null;
        for (Connection connection : connections) {
            try {
                connection.close();
            } catch (SQLException exception) {
                if (cleanupFailure == null) {
                    cleanupFailure = exception;
                } else {
                    cleanupFailure.addSuppressed(exception);
                }
            }
        }
        connections.clear();
        if (cleanupFailure != null) {
            if (failure == null) {
                throw cleanupFailure;
            }
            failure.addSuppressed(cleanupFailure);
        }
    }

    static void finishTransaction(Connection writer, Connection observer, String table,
            long firstId, long lastId, boolean originalAutoCommit, Throwable failure) throws Exception {
        rollbackAndRestore(writer, originalAutoCommit, failure);
        try (PreparedStatement cleanup = observer.prepareStatement(
                "DELETE FROM " + table + " WHERE id BETWEEN ? AND ?")) {
            cleanup.setLong(1, firstId);
            cleanup.setLong(2, lastId);
            cleanup.executeUpdate();
            try (PreparedStatement query = observer.prepareStatement(
                    "SELECT COUNT(*) FROM " + table + " WHERE id BETWEEN ? AND ?")) {
                query.setLong(1, firstId);
                query.setLong(2, lastId);
                try (ResultSet rows = query.executeQuery()) {
                    assertTrue(rows.next());
                    assertEquals(0, rows.getInt(1), "transaction cleanup must remove this test's rows");
                }
            }
        } catch (Exception | AssertionError cleanupFailure) {
            if (failure == null) {
                throw cleanupFailure;
            }
            failure.addSuppressed(cleanupFailure);
        }
    }

    private static void rollbackAndRestore(Connection writer, boolean originalAutoCommit, Throwable failure)
            throws Exception {
        TomcatJdbcExample.finishTransaction(writer, originalAutoCommit, failure);
    }
}
