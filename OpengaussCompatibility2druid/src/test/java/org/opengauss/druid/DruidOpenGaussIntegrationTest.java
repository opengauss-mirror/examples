package org.opengauss.druid;

import com.alibaba.druid.pool.DruidDataSource;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.MethodOrderer;
import org.junit.jupiter.api.Order;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestMethodOrder;
import org.junit.jupiter.api.Timeout;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;

import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Savepoint;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.Callable;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

@EnabledIfEnvironmentVariable(named = "OPENGAUSS_MYSQL_PASSWORD", matches = ".+")
@TestMethodOrder(MethodOrderer.OrderAnnotation.class)
class DruidOpenGaussIntegrationTest {
    private static final String TEST_TABLE = newTestTableName();
    private static DruidDataSource dataSource;
    private static boolean testTableMayExist;

    static String newTestTableName() {
        return "druid_compat_test_" + UUID.randomUUID().toString().replace("-", "");
    }

    @BeforeAll
    static void setUp() throws Exception {
        java.util.logging.Logger.getLogger("com.alibaba.druid")
                .setLevel(java.util.logging.Level.OFF);
        dataSource = DruidDataSourceProvider.fromEnvironment();
        // Bound JDBC connect/read waits in this test suite; maxWait only covers pool borrowing.
        dataSource.setUrl(withTestTimeouts(dataSource.getUrl()));
        dataSource.setInitialSize(1);
        dataSource.setMinIdle(1);
        dataSource.setMaxActive(4);
        dataSource.setMaxWait(800L);
        dataSource.init();
        try (Connection connection = dataSource.getConnection()) {
            IntegrationAssertions.createTestTable(connection, TEST_TABLE, () -> testTableMayExist = true);
        }
    }

    @AfterAll
    static void tearDown() throws Exception {
        if (dataSource == null) {
            return;
        }
        Throwable failure = null;
        try {
            if (testTableMayExist) {
                try (Connection connection = dataSource.getConnection()) {
                    IntegrationAssertions.dropTestTable(connection, TEST_TABLE);
                }
            }
        } catch (Exception | AssertionError exception) {
            failure = exception;
            throw exception;
        } finally {
            IntegrationAssertions.finishCleanup(failure, () -> { dataSource.close(); });
        }
    }

    @Test
    @Order(1)
    void connectsThroughMysqlProtocolAndReportsServerMetadata() throws Exception {
        try (Connection connection = dataSource.getConnection();
             Statement statement = connection.createStatement();
             ResultSet resultSet = statement.executeQuery("SELECT version(), current_user, 1 + 1")) {
            assertTrue(connection.isValid(3));
            assertTrue(resultSet.next());
            String serverVersion = resultSet.getString(1);
            String currentUser = resultSet.getString(2);
            assertTrue(serverVersion.toLowerCase().contains("opengauss"));
            assertFalse(currentUser.isEmpty());
            assertEquals(2, resultSet.getInt(3));
            System.out.printf("[ASSERT] connection PASS server=%s user=%s%n",
                    serverVersion, currentUser);
        }
    }

    @Test
    @Order(2)
    void reportsTransactionIsolationAndRemainsUsableAfterSqlError() throws Exception {
        String isolation;
        try (Connection connection = dataSource.getConnection();
            Statement statement = connection.createStatement()) {
            try (ResultSet resultSet = statement.executeQuery("SELECT @@session.transaction_isolation")) {
                assertTrue(resultSet.next());
                isolation = resultSet.getString(1);
                assertFalse(isolation.isEmpty());
                assertFalse("default".equalsIgnoreCase(isolation),
                        "Dolphin must return a concrete MySQL isolation level");
            }

            String missingTable = "druid_missing_"
                    + UUID.randomUUID().toString().replace("-", "");
            assertThrows(SQLException.class,
                    () -> statement.executeQuery("SELECT * FROM " + missingTable));
            try (ResultSet resultSet = statement.executeQuery("SELECT 1")) {
                assertTrue(resultSet.next());
                assertEquals(1, resultSet.getInt(1));
            }
        }
        System.out.printf("[ASSERT] isolation/error recovery PASS isolation=%s%n", isolation);
    }

    @Test
    @Order(3)
    void supportsPreparedStatementsBatchAndCrud() throws Exception {
        try (Connection connection = dataSource.getConnection()) {
            try (PreparedStatement insert = connection.prepareStatement(
                    "INSERT INTO " + TEST_TABLE + "(id, worker_no, content) VALUES (?, ?, ?)")) {
                for (int index = 1; index <= 3; index++) {
                    insert.setLong(1, index);
                    insert.setInt(2, index);
                    insert.setString(3, "batch-" + index);
                    insert.addBatch();
                }
                assertEquals(3, insert.executeBatch().length);
            }
            try (PreparedStatement update = connection.prepareStatement(
                    "UPDATE " + TEST_TABLE + " SET content = ? WHERE id = ?")) {
                update.setString(1, "updated");
                update.setLong(2, 2L);
                assertEquals(1, update.executeUpdate());
            }
            try (PreparedStatement query = connection.prepareStatement(
                    "SELECT content FROM " + TEST_TABLE + " WHERE id = ?")) {
                query.setLong(1, 2L);
                try (ResultSet resultSet = query.executeQuery()) {
                    assertTrue(resultSet.next());
                    assertEquals("updated", resultSet.getString(1));
                }
            }
            try (PreparedStatement delete = connection.prepareStatement(
                    "DELETE FROM " + TEST_TABLE + " WHERE id IN (?, ?, ?)")) {
                delete.setLong(1, 1L);
                delete.setLong(2, 2L);
                delete.setLong(3, 3L);
                assertEquals(3, delete.executeUpdate());
            }
        }
        System.out.println("[ASSERT] prepared statement/batch/CRUD PASS rows=3");
    }

    @Test
    @Order(4)
    void supportsCommitAndRollback() throws Exception {
        // Holding both loans simultaneously guarantees distinct physical connections.
        try (Connection writer = dataSource.getConnection();
             Connection observer = dataSource.getConnection()) {
            verifyCommitAndRollback(writer, observer, TEST_TABLE);
        }
        System.out.println("[ASSERT] transaction PASS rollbackRows=0 commitRows=1");
    }

    static void verifyCommitAndRollback(Connection writer, Connection observer, String table)
            throws Exception {
        boolean originalAutoCommit = writer.getAutoCommit();
        observer.setAutoCommit(true);
        observer.setTransactionIsolation(Connection.TRANSACTION_READ_COMMITTED);
        Throwable failure = null;
        try {
            writer.setAutoCommit(false);
            insertInto(writer, table, 100L, 100, "rollback-me");
            assertEquals(1, countRowsById(writer, table, 100L));
            assertEquals(0, countRowsById(observer, table, 100L), "uncommitted row must be invisible");
            writer.rollback();
            assertEquals(0, countRowsById(writer, table, 100L), "rollback must remove the writer's row");
            assertEquals(0, countRowsById(observer, table, 100L));

            insertInto(writer, table, 101L, 101, "commit-me");
            assertEquals(0, countRowsById(observer, table, 101L), "row must be invisible before commit");
            writer.commit();
            // This assertion must run before restoring autoCommit or returning the writer.
            assertEquals(1, countRowsById(observer, table, 101L), "explicit commit must publish the row");
            assertFalse(writer.getAutoCommit());
        } catch (Exception | AssertionError exception) {
            failure = exception;
            throw exception;
        } finally {
            IntegrationAssertions.finishTransaction(writer, observer, table,
                    100L, 101L, originalAutoCommit, failure);
        }
    }

    @Test
    @Order(5)
    @Timeout(5)
    void enforcesMaxActiveAndMaxWait() throws Exception {
        verifyPoolSaturation(dataSource);
    }

    static void verifyPoolSaturation(DruidDataSource dataSource) throws Exception {
        Throwable failure = null;
        List<Connection> heldConnections = new ArrayList<Connection>();
        long elapsedMillis;
        try {
            for (int index = 0; index < dataSource.getMaxActive(); index++) {
                heldConnections.add(dataSource.getConnection());
            }
            long start = System.nanoTime();
            assertThrows(SQLException.class, () -> dataSource.getConnection());
            elapsedMillis = (System.nanoTime() - start) / 1_000_000L;
            assertTrue(elapsedMillis >= 500L, "pool should wait before timing out");
            assertTrue(elapsedMillis < 3000L, "pool wait should remain bounded");
            assertEquals(dataSource.getMaxActive(), dataSource.getActiveCount());

            heldConnections.get(0).close();
            heldConnections.remove(0);
            try (Connection recoveredConnection = dataSource.getConnection();
                 Statement statement = recoveredConnection.createStatement();
                 ResultSet resultSet = statement.executeQuery("SELECT 1")) {
                assertTrue(resultSet.next());
                assertEquals(1, resultSet.getInt(1));
                assertEquals(dataSource.getMaxActive(), dataSource.getActiveCount());
            }
        } catch (Exception | AssertionError exception) {
            failure = exception;
            throw exception;
        } finally {
            IntegrationAssertions.closeAll(heldConnections, failure);
        }
        assertEquals(0, dataSource.getActiveCount());
        assertTrue(dataSource.getPoolingCount() >= 1);
        System.out.printf("[ASSERT] pool saturation/recovery PASS maxActive=%d waitMs=%d idle=%d%n",
                dataSource.getMaxActive(), elapsedMillis, dataSource.getPoolingCount());
    }

    @Test
    @Order(6)
    @Timeout(50)
    void reusesConnectionsUnderConcurrentTransactions() throws Exception {
        List<Callable<Integer>> workers = new ArrayList<Callable<Integer>>();
        for (int worker = 0; worker < 12; worker++) {
            final int workerNo = worker;
            workers.add(() -> IntegrationAssertions.runCrudTransaction(dataSource, TEST_TABLE, workerNo));
        }
        IntegrationAssertions.runWithCleanup(
                () -> runConcurrentWorkers(workers, 30L, TimeUnit.SECONDS),
                () -> assertEquals(0, dataSource.getActiveCount(),
                        "workers must return every borrowed connection"));

        try (Connection connection = dataSource.getConnection();
             Statement statement = connection.createStatement();
             ResultSet resultSet = statement.executeQuery(
                     "SELECT COUNT(*) FROM " + TEST_TABLE + " WHERE id BETWEEN 1000 AND 1011")) {
            resultSet.next();
            assertEquals(0, resultSet.getInt(1));
            assertTrue(dataSource.getConnectCount() >= 12L);
        }
        assertEquals(0, dataSource.getActiveCount());
        assertTrue(dataSource.getCloseCount() >= 12L);
        assertTrue(dataSource.getCreateCount() >= 1L);
        assertTrue(dataSource.getCreateCount() < dataSource.getConnectCount());
        assertTrue(dataSource.getPoolingCount() >= 1);
        System.out.printf("[ASSERT] concurrency PASS tasks=12 threads=4 active=%d idle=%d physicalCreated=%d%n",
                dataSource.getActiveCount(), dataSource.getPoolingCount(),
                dataSource.getCreateCount());
    }

    @Test
    @Order(7)
    void rejectsInvalidCredentials() {
        Map<String, String> environment = new HashMap<String, String>(System.getenv());
        environment.put("OPENGAUSS_MYSQL_PASSWORD", "invalid-" + UUID.randomUUID());
        environment.put("DRUID_INITIAL_SIZE", "1");
        environment.put("DRUID_MIN_IDLE", "0");
        environment.put("DRUID_MAX_ACTIVE", "1");
        environment.put("DRUID_MAX_WAIT_MS", "1000");
        try (DruidDataSource invalidDataSource = DruidDataSourceProvider.create(environment)) {
            invalidDataSource.setUrl(withTestTimeouts(invalidDataSource.getUrl()));
            invalidDataSource.setName("openGaussDolphinInvalidCredentialsPool-" + UUID.randomUUID());
            invalidDataSource.setConnectionErrorRetryAttempts(0);
            invalidDataSource.setBreakAfterAcquireFailure(true);
            invalidDataSource.setInitialSize(1);
            invalidDataSource.setInitExceptionThrow(true);
            SQLException rejection = verifyInvalidCredentials(invalidDataSource);
            System.out.printf("[ASSERT] invalid credentials PASS SQLState=%s errorCode=%d%n",
                    rejection.getSQLState(), rejection.getErrorCode());
        }
    }

    static SQLException verifyInvalidCredentials(DruidDataSource invalidDataSource) {
        return IntegrationAssertions.verifyAuthenticationRejected(() -> {
            invalidDataSource.init();
            try (Connection ignored = invalidDataSource.getConnection()) {
                // A successful connection is a failed negative test.
            }
        });
    }

    @Test
    @Order(8)
    void supportsDdlAndMetadataChanges() throws Exception {
        String ddlTable = "druid_ddl_" + UUID.randomUUID().toString().replace("-", "");
        String indexName = "idx_druid_" + UUID.randomUUID().toString().replace("-", "");
        try (Connection connection = dataSource.getConnection()) {
            IntegrationAssertions.verifyDdl(connection, ddlTable, indexName);
        }
        System.out.println("[ASSERT] DDL/metadata PASS table-created=true index-exists=true "
                + "column-added=true table-dropped=true");
    }

    @Test
    @Order(9)
    void supportsAggregatesGroupingDistinctAndSubquery() throws Exception {
        try (Connection connection = dataSource.getConnection()) {
            try {
                try (PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO " + TEST_TABLE
                                + "(id, worker_no, content) VALUES (?, ?, ?)")) {
                    for (int index = 0; index < 4; index++) {
                        insert.setLong(1, 200L + index);
                        insert.setInt(2, index < 2 ? 1 : 2);
                        insert.setString(3, index % 2 == 0 ? "alpha" : "beta");
                        insert.addBatch();
                    }
                    assertEquals(4, insert.executeBatch().length);
                }

                try (Statement statement = connection.createStatement();
                     ResultSet resultSet = statement.executeQuery(
                             "SELECT COUNT(*), SUM(worker_no), MIN(worker_no), MAX(worker_no) "
                                     + "FROM " + TEST_TABLE + " WHERE id BETWEEN 200 AND 203")) {
                    assertTrue(resultSet.next());
                    assertEquals(4, resultSet.getInt(1));
                    assertEquals(6, resultSet.getInt(2));
                    assertEquals(1, resultSet.getInt(3));
                    assertEquals(2, resultSet.getInt(4));
                }

                try (Statement statement = connection.createStatement();
                     ResultSet resultSet = statement.executeQuery(
                             "SELECT worker_no, COUNT(*) FROM " + TEST_TABLE
                                     + " WHERE id BETWEEN 200 AND 203 GROUP BY worker_no "
                                     + "HAVING COUNT(*) = 2 ORDER BY worker_no")) {
                    assertTrue(resultSet.next());
                    assertEquals(1, resultSet.getInt(1));
                    assertEquals(2, resultSet.getInt(2));
                    assertTrue(resultSet.next());
                    assertEquals(2, resultSet.getInt(1));
                    assertEquals(2, resultSet.getInt(2));
                    assertFalse(resultSet.next());
                }

                try (Statement statement = connection.createStatement();
                     ResultSet resultSet = statement.executeQuery(
                             "SELECT COUNT(DISTINCT content), COUNT(*) FROM " + TEST_TABLE
                                     + " WHERE id BETWEEN 200 AND 203 AND worker_no > "
                                     + "(SELECT AVG(worker_no) FROM " + TEST_TABLE
                                     + " WHERE id BETWEEN 200 AND 203)")) {
                    assertTrue(resultSet.next());
                    assertEquals(2, resultSet.getInt(1));
                    assertEquals(2, resultSet.getInt(2));
                }
            } finally {
                deleteIdRange(connection, 200L, 203L);
            }
        }
        System.out.println("[ASSERT] DQL PASS aggregate-group-distinct-subquery=true");
    }

    @Test
    @Order(10)
    void supportsSavepointAndPartialRollback() throws Exception {
        try (Connection writer = dataSource.getConnection();
             Connection observer = dataSource.getConnection()) {
            verifySavepointAndPartialRollback(writer, observer, TEST_TABLE);
        }
        System.out.println("[ASSERT] savepoint PASS keptRows=1 rolledBackRows=0");
    }

    static void verifySavepointAndPartialRollback(Connection writer, Connection observer, String table)
            throws Exception {
        boolean originalAutoCommit = writer.getAutoCommit();
        observer.setAutoCommit(true);
        observer.setTransactionIsolation(Connection.TRANSACTION_READ_COMMITTED);
        Throwable failure = null;
        try {
            writer.setAutoCommit(false);
            insertInto(writer, table, 300L, 300, "keep-before-savepoint");
            Savepoint savepoint = writer.setSavepoint("discard_after_this_point");
            insertInto(writer, table, 301L, 301, "discard-after-savepoint");
            writer.rollback(savepoint);
            assertEquals(1, countRowsById(writer, table, 300L));
            assertEquals(0, countRowsById(writer, table, 301L));
            assertEquals(0, countRowsById(observer, table, 300L), "retained row is still uncommitted");
            assertEquals(0, countRowsById(observer, table, 301L));
            writer.commit();
            assertEquals(1, countRowsById(observer, table, 300L), "explicit commit must publish retained row");
            assertEquals(0, countRowsById(observer, table, 301L));
            assertFalse(writer.getAutoCommit());
        } catch (Exception | AssertionError exception) {
            failure = exception;
            throw exception;
        } finally {
            IntegrationAssertions.finishTransaction(writer, observer, table,
                    300L, 301L, originalAutoCommit, failure);
        }
    }

    static void runConcurrentWorkers(List<Callable<Integer>> workers, long timeout, TimeUnit unit)
            throws Exception {
        runConcurrentWorkers(workers, timeout, unit, Executors.newFixedThreadPool(4),
                10L, TimeUnit.SECONDS);
    }

    static void runConcurrentWorkers(List<Callable<Integer>> workers, long timeout, TimeUnit unit,
            ExecutorService executor, long cleanupTimeout, TimeUnit cleanupUnit) throws Exception {
        Throwable failure = null;
        List<Future<Integer>> results = new ArrayList<Future<Integer>>();
        try {
            results = executor.invokeAll(workers, timeout, unit);
            for (int index = 0; index < results.size(); index++) {
                Future<Integer> result = results.get(index);
                assertFalse(result.isCancelled(), "worker " + index + " exceeded the concurrency deadline");
                assertEquals(index, result.get(1L, TimeUnit.SECONDS).intValue());
            }
        } catch (Exception | AssertionError exception) {
            failure = exception;
            if (exception instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
            throw exception;
        } finally {
            final List<Future<Integer>> pending = results;
            IntegrationAssertions.finishCleanup(failure, () -> {
                for (Future<Integer> result : pending) {
                    result.cancel(true);
                }
                executor.shutdownNow();
                // Clear an incoming interrupt only while waiting for cleanup, then restore it.
                boolean interrupted = Thread.interrupted();
                long cleanupDeadline = System.nanoTime() + cleanupUnit.toNanos(cleanupTimeout);
                boolean terminated = false;
                try {
                    while (!terminated) {
                        long remaining = cleanupDeadline - System.nanoTime();
                        if (remaining <= 0L) {
                            break;
                        }
                        try {
                            terminated = executor.awaitTermination(remaining, TimeUnit.NANOSECONDS);
                        } catch (InterruptedException exception) {
                            // Complete bounded cleanup even if the test thread is interrupted again.
                            interrupted = true;
                        }
                    }
                    assertTrue(terminated,
                            "workers did not terminate within the cleanup deadline");
                } finally {
                    if (interrupted) {
                        Thread.currentThread().interrupt();
                    }
                }
            });
        }
    }

    static String withTestTimeouts(String url) {
        int queryStart = url.indexOf('?');
        StringBuilder bounded = new StringBuilder(queryStart < 0 ? url : url.substring(0, queryStart));
        bounded.append('?');
        if (queryStart >= 0) {
            for (String parameter : url.substring(queryStart + 1).split("&")) {
                String key = parameter.split("=", 2)[0];
                if (!parameter.isEmpty() && !"connectTimeout".equalsIgnoreCase(key)
                        && !"socketTimeout".equalsIgnoreCase(key)) {
                    bounded.append(parameter).append('&');
                }
            }
        }
        // milliseconds; apply only to test connections, not the documented business defaults.
        return bounded.append("connectTimeout=3000&socketTimeout=5000").toString();
    }

    @Test
    @Order(11)
    @Timeout(30)
    void keepsIdleConnectionAliveAndRecoversAfterSessionTimeout() throws Exception {
        long keptAliveBackend;
        long keptAliveCreateCount;
        try (DruidDataSource keepAlivePool = newIsolatedPool("keepAlive", true, true)) {
            try (Connection connection = keepAlivePool.getConnection();
                 Statement statement = connection.createStatement()) {
                keptAliveBackend = queryBackendPid(statement);
                statement.execute("SET session_timeout = '4s'");
                assertEquals(4, querySessionTimeoutSeconds(statement));
            }

            Thread.sleep(7000L);

            try (Connection connection = keepAlivePool.getConnection();
                 Statement statement = connection.createStatement()) {
                assertEquals(keptAliveBackend, queryBackendPid(statement),
                        "keepAlive should preserve the physical session past session_timeout");
                assertEquals(4, querySessionTimeoutSeconds(statement));
                assertSelectOne(statement);
            }
            keptAliveCreateCount = keepAlivePool.getCreateCount();
            assertEquals(1L, keptAliveCreateCount,
                    "keepAlive should not replace a healthy physical connection");
        }

        long expiredBackend;
        long recoveredBackend;
        long recoveryCreateCount;
        try (DruidDataSource recoveryPool = newIsolatedPool("timeoutRecovery", false, true)) {
            Connection expiredConnection = recoveryPool.getConnection();
            try {
                try (Statement statement = expiredConnection.createStatement()) {
                    expiredBackend = queryBackendPid(statement);
                    statement.execute("SET session_timeout = '3s'");
                    assertEquals(3, querySessionTimeoutSeconds(statement));
                }

                Thread.sleep(7000L);

                assertThrows(SQLException.class, () -> {
                    try (Statement statement = expiredConnection.createStatement()) {
                        assertSelectOne(statement);
                    }
                }, "an active but idle connection should be closed by session_timeout");
            } finally {
                closeQuietly(expiredConnection);
            }

            try (Connection connection = recoveryPool.getConnection();
                 Statement statement = connection.createStatement()) {
                recoveredBackend = queryBackendPid(statement);
                assertSelectOne(statement);
            }
            recoveryCreateCount = recoveryPool.getCreateCount();
            assertTrue(recoveryCreateCount >= 2L,
                    "a fresh physical connection should be created after timeout recovery");
        }

        System.out.printf("[ASSERT] idle/session_timeout PASS keptBackend=%d "
                        + "keptCreateCount=%d expiredBackend=%d recoveredBackend=%d "
                        + "recoveryCreateCount=%d%n",
                keptAliveBackend, keptAliveCreateCount, expiredBackend, recoveredBackend,
                recoveryCreateCount);
    }

    @Test
    @Order(12)
    void supportsGrantAndRevokeOnOwnedTable() throws Exception {
        try (Connection connection = dataSource.getConnection()) {
            IntegrationAssertions.verifyGrantAndRevoke(connection, TEST_TABLE);
        }
        System.out.println("[ASSERT] DCL PASS grant-select=true revoke-select=true");
    }

    private static DruidDataSource newIsolatedPool(
            String suffix, boolean keepAlive, boolean testOnBorrow) throws Exception {
        DruidDataSource isolatedPool = DruidDataSourceProvider.fromEnvironment();
        isolatedPool.setUrl(withTestTimeouts(isolatedPool.getUrl()));
        isolatedPool.setName("openGaussDolphinDruid-" + suffix + "-" + UUID.randomUUID());
        isolatedPool.setInitialSize(1);
        isolatedPool.setMinIdle(1);
        isolatedPool.setMaxActive(1);
        isolatedPool.setMaxWait(3000L);
        isolatedPool.setKeepAlive(keepAlive);
        isolatedPool.setTestWhileIdle(keepAlive);
        isolatedPool.setTestOnBorrow(testOnBorrow);
        isolatedPool.setTimeBetweenEvictionRunsMillis(1000L);
        isolatedPool.setMinEvictableIdleTimeMillis(60000L);
        isolatedPool.setKeepAliveBetweenTimeMillis(2000L);
        isolatedPool.init();
        return isolatedPool;
    }

    private static long queryBackendPid(Statement statement) throws SQLException {
        try (ResultSet resultSet = statement.executeQuery("SELECT pg_backend_pid()")) {
            assertTrue(resultSet.next());
            return resultSet.getLong(1);
        }
    }

    private static int querySessionTimeoutSeconds(Statement statement) throws SQLException {
        try (ResultSet resultSet = statement.executeQuery(
                "SELECT setting FROM pg_settings WHERE name = 'session_timeout'")) {
            assertTrue(resultSet.next());
            return Integer.parseInt(resultSet.getString(1));
        }
    }

    private static void assertSelectOne(Statement statement) throws SQLException {
        try (ResultSet resultSet = statement.executeQuery("SELECT 1")) {
            assertTrue(resultSet.next());
            assertEquals(1, resultSet.getInt(1));
        }
    }

    private static void closeQuietly(Connection connection) {
        try {
            connection.close();
        } catch (SQLException ignored) {
            // The server deliberately closed this connection after session_timeout.
        }
    }

    private static void insert(Connection connection, long id, int workerNo, String content)
            throws SQLException {
        insertInto(connection, TEST_TABLE, id, workerNo, content);
    }

    private static void insertInto(Connection connection, String table, long id, int workerNo, String content)
            throws SQLException {
        try (PreparedStatement insert = connection.prepareStatement(
                "INSERT INTO " + table + "(id, worker_no, content) VALUES (?, ?, ?)")) {
            insert.setLong(1, id);
            insert.setInt(2, workerNo);
            insert.setString(3, content);
            assertEquals(1, insert.executeUpdate());
        }
    }

    private static int countRowsById(Connection connection, long id) throws SQLException {
        return countRowsById(connection, TEST_TABLE, id);
    }

    private static int countRowsById(Connection connection, String table, long id) throws SQLException {
        try (PreparedStatement query = connection.prepareStatement(
                "SELECT COUNT(*) FROM " + table + " WHERE id = ?")) {
            query.setLong(1, id);
            try (ResultSet resultSet = query.executeQuery()) {
                assertTrue(resultSet.next());
                return resultSet.getInt(1);
            }
        }
    }

    private static void deleteIdRange(Connection connection, long firstId, long lastId)
            throws SQLException {
        try (PreparedStatement delete = connection.prepareStatement(
                "DELETE FROM " + TEST_TABLE + " WHERE id BETWEEN ? AND ?")) {
            delete.setLong(1, firstId);
            delete.setLong(2, lastId);
            delete.executeUpdate();
        }
    }

}
