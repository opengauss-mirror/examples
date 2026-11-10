package org.opengauss.tomcatjdbc;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.Timeout;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.net.ServerSocket;
import java.net.Socket;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;
import static org.junit.jupiter.api.Assertions.*;

/** H2 and local sockets test the assertions/failure paths, not openGauss compatibility. */
@Timeout(15)
class TomcatJdbcPoolFailureRegressionTest {

    @Test
    void setupRegistersCleanupBeforeServerCreatesTableAndClientFails() throws Exception {
        verifySetupFailure(Fault.FAIL_CREATE_AFTER_EXECUTE, true);
    }

    @Test
    void setupCleanupAlsoHandlesCreateRejectedBeforeExecution() throws Exception {
        verifySetupFailure(Fault.FAIL_CREATE_BEFORE_EXECUTE, false);
    }

    private static void verifySetupFailure(Fault fault, boolean created) throws Exception {
        try (Fixture fixture = new Fixture(fault)) {
            java.util.concurrent.atomic.AtomicBoolean cleanup = new java.util.concurrent.atomic.AtomicBoolean();
            try (Connection connection = fixture.pool.getConnection()) {
                SQLException failure = assertThrows(SQLException.class,
                        () -> IntegrationAssertions.createTestTable(connection, "SETUP_REVIEW",
                                () -> cleanup.set(true)));
                assertSame(fixture.workerFault.setupFailure, failure);
                assertTrue(cleanup.get(), "cleanup responsibility must precede CREATE execution");
                assertEquals(created, fixture.tableExists("SETUP_REVIEW"));
                IntegrationAssertions.dropTestTable(connection, "SETUP_REVIEW");
                assertFalse(fixture.tableExists("SETUP_REVIEW"));
            }
            assertEquals(0, fixture.active());
        }
    }

    @Test
    void dclKeepsGrantFailureWhenRevokeAlsoFails() throws Exception {
        try (Fixture fixture = new Fixture(Fault.FAIL_GRANT_AND_REVOKE)) {
            try (Connection connection = fixture.pool.getConnection()) {
                SQLException failure = assertThrows(SQLException.class,
                        () -> IntegrationAssertions.verifyGrantAndRevoke(connection, "review_test"));
                assertSame(fixture.workerFault.grantFailure, failure);
                assertEquals(1, failure.getSuppressed().length);
                assertSame(fixture.workerFault.revokeFailure, failure.getSuppressed()[0]);
            }
            assertEquals(0, fixture.active());
        }
    }

    @Test
    void dclReportsRevokeFailureAfterSuccessfulGrant() throws Exception {
        try (Fixture fixture = new Fixture(Fault.FAIL_REVOKE)) {
            try (Connection connection = fixture.pool.getConnection()) {
                SQLException failure = assertThrows(SQLException.class,
                        () -> IntegrationAssertions.verifyGrantAndRevoke(connection, "review_test"));
                assertSame(fixture.workerFault.revokeFailure, failure);
                assertEquals(0, failure.getSuppressed().length);
            }
            assertEquals(0, fixture.active());
        }
    }

    private enum Fault {
        FAIL_CREATE_BEFORE_EXECUTE, FAIL_CREATE_AFTER_EXECUTE, FAIL_GRANT_AND_REVOKE, FAIL_REVOKE,
        NONE, SKIP_COMMIT, SKIP_INDEX, SKIP_DROP, FAIL_SELECT,
        FAIL_WORKER_UPDATE, FAIL_WORKER_UPDATE_AND_ROLLBACK,
        FAIL_WORKER_ASSERTION_AND_ROLLBACK, FAIL_WORKER_RESTORE,
        FAIL_TUTORIAL_UPDATE_AND_RESTORE, FAIL_TUTORIAL_INSERT_AND_RESTORE,
        FAIL_TUTORIAL_UPDATE_AND_ROLLBACK, FAIL_TUTORIAL_INSERT_AND_ROLLBACK,
        FAIL_TUTORIAL_RESTORE, FAIL_TUTORIAL_ASSERTION_AND_RESTORE, FAIL_TUTORIAL_BEGIN,
        FAIL_TUTORIAL_COMMIT_AND_RESTORE, FAIL_TUTORIAL_ROLLBACK
    }

    @Test
    void concurrentWorkerCompletesCrudAndReturnsItsConnection() throws Exception {
        try (Fixture fixture = new Fixture(Fault.NONE)) {
            assertEquals(3, IntegrationAssertions.runCrudTransaction(fixture.pool, "review_test", 3));
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows());
        }
    }

    @Test
    void concurrentWorkerRollsBackSqlFailureWithoutPublishingPartialInsert() throws Exception {
        try (Fixture fixture = new Fixture(Fault.FAIL_WORKER_UPDATE)) {
            SQLException failure = assertThrows(SQLException.class,
                    () -> IntegrationAssertions.runCrudTransaction(fixture.pool, "review_test", 3));
            assertSame(fixture.workerFault.sqlFailure, failure);
            assertEquals(0, failure.getSuppressed().length);
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows());
            assertEquals(1, fixture.workerFault.restores.get());
            assertEquals(0, fixture.workerFault.closes.get(), "healthy rollback should retain the physical connection");
        }
    }

    @Test
    void concurrentWorkerKeepsSqlFailureWhenRollbackFails() throws Exception {
        verifyWorkerRollbackFailure(Fault.FAIL_WORKER_UPDATE_AND_ROLLBACK, SQLException.class);
    }

    @Test
    void concurrentWorkerKeepsAssertionWhenRollbackFails() throws Exception {
        verifyWorkerRollbackFailure(Fault.FAIL_WORKER_ASSERTION_AND_ROLLBACK, AssertionError.class);
    }

    private static <T extends Throwable> void verifyWorkerRollbackFailure(Fault fault, Class<T> type)
            throws Exception {
        try (Fixture fixture = new Fixture(fault)) {
            T failure = assertThrows(type,
                    () -> IntegrationAssertions.runCrudTransaction(fixture.pool, "review_test", 3));
            if (type == SQLException.class) {
                assertSame(fixture.workerFault.sqlFailure, failure);
            } else {
                assertTrue(failure.getMessage().contains("expected: <1> but was: <0>"));
            }
            assertEquals(1, failure.getSuppressed().length);
            assertEquals("injected worker rollback failure", failure.getSuppressed()[0].getMessage());
            assertEquals(0, fixture.workerFault.restores.get(),
                    "uncertain transaction must never switch autoCommit back on");
            assertEquals(1, fixture.workerFault.closes.get(), "uncertain physical connection must close");
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows(), "failed rollback must not publish the partial INSERT");
            try (Connection replacement = fixture.pool.getConnection();
                 Statement query = replacement.createStatement();
                 ResultSet rows = query.executeQuery("SELECT 1")) {
                assertTrue(rows.next());
                assertEquals(1, rows.getInt(1));
            }
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows(), "borrowing a replacement must not publish residual data");
        }
    }

    @Test
    void concurrentWorkerDiscardsConnectionWhenAutoCommitRestoreFails() throws Exception {
        try (Fixture fixture = new Fixture(Fault.FAIL_WORKER_RESTORE)) {
            SQLException failure = assertThrows(SQLException.class,
                    () -> IntegrationAssertions.runCrudTransaction(fixture.pool, "review_test", 3));
            assertSame(fixture.workerFault.restoreFailure, failure);
            assertEquals(1, fixture.workerFault.closes.get());
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows());
        }
    }

    @Test
    void normalTransactionsPassThroughTheActualConnectionPool() throws Exception {
        try (Fixture fixture = new Fixture(Fault.NONE);
             Connection writer = fixture.pool.getConnection()) {
            TomcatJdbcOpenGaussIntegrationTest.verifyCommitAndRollback(writer, fixture.observer, "review_test");
            TomcatJdbcOpenGaussIntegrationTest.verifySavepointAndPartialRollback(writer, fixture.observer, "review_test");
            assertEquals(0, fixture.visibleRows());
        }
    }

    @Test
    void noOpPhysicalCommitIsRejectedAndCleanedThroughTheActualPool() throws Exception {
        try (Fixture fixture = new Fixture(Fault.SKIP_COMMIT)) {
            try (Connection writer = fixture.pool.getConnection()) {
                AssertionError failure = assertThrows(AssertionError.class,
                        () -> TomcatJdbcOpenGaussIntegrationTest.verifyCommitAndRollback(
                                writer, fixture.observer, "review_test"));
                assertTrue(failure.getMessage().contains("explicit commit"));
                assertEquals(0, fixture.visibleRows(), "failed commit must not leave published rows");
                assertTrue(writer.getAutoCommit());
                AssertionError savepointFailure = assertThrows(AssertionError.class,
                        () -> TomcatJdbcOpenGaussIntegrationTest.verifySavepointAndPartialRollback(
                                writer, fixture.observer, "review_test"));
                assertTrue(savepointFailure.getMessage().contains("explicit commit"));
                assertEquals(0, fixture.visibleRows(), "savepoint failure must not leave published rows");
            }
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows(), "returning the logical connection must not publish residual rows");
        }
    }

    @Test
    void normalDdlVerifiesActualMetadataAndLeavesNoTable() throws Exception {
        try (Fixture fixture = new Fixture(Fault.NONE);
             Connection connection = fixture.pool.getConnection()) {
            IntegrationAssertions.verifyDdl(connection, "review_ddl", "review_index");
            assertFalse(fixture.tableExists("REVIEW_DDL"));
        }
    }

    @Test
    void skippedIndexCreationCannotPass() throws Exception {
        try (Fixture fixture = new Fixture(Fault.SKIP_INDEX);
             Connection connection = fixture.pool.getConnection()) {
            AssertionError failure = assertThrows(AssertionError.class,
                    () -> IntegrationAssertions.verifyDdl(connection, "review_ddl", "review_index"));
            assertTrue(failure.getMessage().contains("CREATE INDEX"));
            assertFalse(fixture.tableExists("REVIEW_DDL"));
        }
    }

    @Test
    void skippedDropCannotPass() throws Exception {
        try (Fixture fixture = new Fixture(Fault.SKIP_DROP);
             Connection connection = fixture.pool.getConnection()) {
            AssertionError failure = assertThrows(AssertionError.class,
                    () -> IntegrationAssertions.verifyDdl(connection, "review_ddl", "review_index"));
            assertTrue(failure.getMessage().contains("DROP TABLE"));
            assertTrue(fixture.tableExists("REVIEW_DDL"), "injected DROP must really be a no-op");
            try (Statement cleanup = fixture.observer.createStatement()) {
                cleanup.execute("DROP TABLE review_ddl");
            }
            assertFalse(fixture.tableExists("REVIEW_DDL"));
        }
    }

    @Test
    void queryFailureReturnsAllBorrowedConnections() throws Exception {
        try (Fixture fixture = new Fixture(Fault.FAIL_SELECT)) {
            SQLException failure = assertThrows(SQLException.class,
                    () -> TomcatJdbcOpenGaussIntegrationTest.verifyPoolSaturation(fixture.pool));
            assertEquals("injected SELECT failure", failure.getMessage());
            assertEquals(0, fixture.active(), "the failed query must not leave any borrowed connection");
        }
    }

    @Test
    void closeFailureStillAttemptsEveryOtherLoanAndKeepsOriginalFailure() throws Exception {
        AtomicInteger closes = new AtomicInteger();
        Connection broken = fakeClose(closes, true);
        Connection healthy = fakeClose(closes, false);
        SQLException failure = assertThrows(SQLException.class, () -> IntegrationAssertions.closeAll(
                new ArrayList<Connection>(Arrays.asList(broken, healthy, healthy)), null));
        assertEquals("injected close failure", failure.getMessage());
        assertEquals(3, closes.get());
        AssertionError primary = new AssertionError("original assertion");
        IntegrationAssertions.closeAll(new ArrayList<Connection>(Arrays.asList(broken, healthy)), primary);
        assertEquals(5, closes.get());
        assertEquals(1, primary.getSuppressed().length);
    }

    @Test
    void authenticationRequiresTheExpectedStateAndCodeAndRejectsCommunicationCauses() {
        SQLException rejection = new SQLException("authentication refused", "28000", 1045);
        assertSame(rejection, IntegrationAssertions.verifyAuthenticationRejected(() -> { throw rejection; }));
        SQLException dolphin = new SQLException("failed in auth check, role:druid_test", "HY000", 1);
        assertSame(dolphin, IntegrationAssertions.verifyAuthenticationRejected(() -> { throw dolphin; }));
        SQLException wrapped = new SQLException("pool wrapper", rejection);
        assertSame(rejection, IntegrationAssertions.verifyAuthenticationRejected(() -> { throw wrapped; }));
        SQLException next = new SQLException("wrapper");
        next.setNextException(rejection);
        assertSame(rejection, IntegrationAssertions.verifyAuthenticationRejected(() -> { throw next; }));
        for (SQLException failure : new SQLException[] {
                new SQLException("unknown failure"),
                new SQLException("connection lost", "08S01", 0),
                new SQLException("not authentication", "42000", 1045),
                new SQLException("wrong vendor code", "28000", 999),
                new SQLException("failed in auth check, role:druid_test", "08S01", 1),
                new SQLException("authentication-ish but unrelated", "HY000", 1),
                new SQLException("failed in auth check, role:druid_test", "HY000", 1,
                        new java.net.SocketException("injected network failure")),
                new java.sql.SQLTimeoutException("pool wait", "28000", 1045),
                new SQLException("connection lost", "08S01", 0, rejection)}) {
            assertThrows(AssertionError.class,
                    () -> IntegrationAssertions.verifyAuthenticationRejected(() -> { throw failure; }));
        }
        assertThrows(AssertionError.class,
                () -> IntegrationAssertions.verifyAuthenticationRejected(() -> { }));
    }

    @Test
    void tcpWithoutMysqlGreetingCannotPassTheInvalidPasswordTest() throws Exception {
        try (SilentEndpoint endpoint = new SilentEndpoint()) {
            Map<String, String> environment = new HashMap<String, String>();
            environment.put("OPENGAUSS_MYSQL_PASSWORD", "test-only-invalid");
            environment.put("OPENGAUSS_MYSQL_URL", endpoint.url());
            environment.put("TOMCAT_JDBC_INITIAL_SIZE", "0");
            environment.put("TOMCAT_JDBC_MIN_IDLE", "0");
        org.apache.tomcat.jdbc.pool.DataSource pool = TomcatJdbcDataSourceProvider.create(environment);
        pool.setTestOnBorrow(false);
        pool.setTestWhileIdle(false);
            try {
                long start = System.nanoTime();
                assertThrows(AssertionError.class,
                        () -> TomcatJdbcOpenGaussIntegrationTest.verifyInvalidCredentials(pool));
                assertTrue(System.nanoTime() - start < TimeUnit.SECONDS.toNanos(5),
                        "network failure must terminate and fail the negative test");
                assertTrue(endpoint.accepted.get() > 0, "fixture must actually accept a TCP connection");
            } finally {
                pool.close(true);
            }
        }
    }

    @Test
    void tutorialMainExitsWithFailureInsteadOfHangingOnMissingGreeting() throws Exception {
        try (SilentEndpoint endpoint = new SilentEndpoint()) {
            String javaExecutable = System.getProperty("java.home") + java.io.File.separator + "bin"
                    + java.io.File.separator + "java";
            ProcessBuilder builder = new ProcessBuilder(javaExecutable, "-cp",
                    System.getProperty("surefire.test.class.path", System.getProperty("java.class.path")),
                    "org.opengauss.tomcatjdbc.TomcatJdbcExample");
            builder.environment().put("OPENGAUSS_MYSQL_PASSWORD", "test-only-invalid");
            builder.environment().put("OPENGAUSS_MYSQL_URL", endpoint.url());
            builder.redirectErrorStream(true);
            Process process = builder.start();
            java.util.concurrent.ExecutorService reader = java.util.concurrent.Executors.newSingleThreadExecutor();
            java.util.concurrent.Future<String> captured = reader.submit(() -> {
                ByteArrayOutputStream bytes = new ByteArrayOutputStream();
                try (InputStream output = process.getInputStream()) {
                    byte[] buffer = new byte[4096];
                    int read;
                    while ((read = output.read(buffer)) != -1) { bytes.write(buffer, 0, read); }
                }
                return bytes.toString("UTF-8");
            });
            try {
                boolean exited = process.waitFor(8, TimeUnit.SECONDS);
                if (!exited) {
                    process.destroyForcibly();
                    assertTrue(process.waitFor(2, TimeUnit.SECONDS));
                }
                String output = captured.get(2, TimeUnit.SECONDS);
                assertTrue(exited, "tutorial main must stop on handshake timeout: " + output);
                assertNotEquals(0, process.exitValue(), output);
                assertTrue(output.contains("[E2E] 1/7"), output);
                assertFalse(output.contains("[E2E] 7/7 PASS:"), output);
                assertTrue(endpoint.accepted.get() > 0);
            } finally {
                try {
                    if (process.isAlive()) {
                        process.destroyForcibly();
                        assertTrue(process.waitFor(2, TimeUnit.SECONDS));
                    }
                } finally {
                    reader.shutdownNow();
                    assertTrue(reader.awaitTermination(2, TimeUnit.SECONDS), "output reader must terminate");
                }
            }
        }
    }


    @Test
    void tutorialTransactionsVerifyCommitAndRollbackBeforeRestoringAutoCommit() throws Exception {
        verifyTutorialTransactions(Fault.NONE);
    }

    @Test
    void tutorialNoOpPhysicalCommitFailsAndLeavesNoPublishedData() throws Exception {
        verifyTutorialTransactions(Fault.SKIP_COMMIT);
    }

    private static void verifyTutorialTransactions(Fault fault) throws Exception {
        try (Fixture fixture = new Fixture(fault)) {
            try (Statement setup = fixture.observer.createStatement()) {
                setup.execute("CREATE TABLE tutorial_test (id BIGINT PRIMARY KEY, content VARCHAR(128) NOT NULL)");
            }
            Method commit = TomcatJdbcExample.class.getDeclaredMethod(
                    "runCommittedTransaction", org.apache.tomcat.jdbc.pool.DataSource.class, String.class);
            commit.setAccessible(true);
            if (fault == Fault.SKIP_COMMIT) {
                InvocationTargetException failure = assertThrows(InvocationTargetException.class,
                        () -> commit.invoke(null, fixture.pool, "tutorial_test"));
                assertTrue(failure.getCause() instanceof IllegalStateException);
                assertTrue(failure.getCause().getMessage().contains("explicit COMMIT"));
            } else {
                commit.invoke(null, fixture.pool, "tutorial_test");
            }
            try (Statement query = fixture.observer.createStatement();
                 ResultSet rows = query.executeQuery("SELECT COUNT(*) FROM tutorial_test")) {
                assertTrue(rows.next());
                assertEquals(fault == Fault.SKIP_COMMIT ? 0 : 2, rows.getInt(1));
            }
            Method rollback = TomcatJdbcExample.class.getDeclaredMethod(
                    "runRolledBackTransaction", org.apache.tomcat.jdbc.pool.DataSource.class, String.class);
            rollback.setAccessible(true);
            rollback.invoke(null, fixture.pool, "tutorial_test");
            try (Statement query = fixture.observer.createStatement();
                 ResultSet rows = query.executeQuery("SELECT COUNT(*) FROM tutorial_test WHERE id=3")) {
                assertTrue(rows.next());
                assertEquals(0, rows.getInt(1));
            }
            assertEquals(0, fixture.active());
        }
    }


    @Test
    void tutorialCommitPreservesSqlFailureWhenRestoreAlsoFails() throws Exception {
        verifyTutorialCleanup("runCommittedTransaction", Fault.FAIL_TUTORIAL_UPDATE_AND_RESTORE, 0, "sql");
    }

    @Test
    void tutorialRollbackPreservesSqlFailureWhenRestoreAlsoFails() throws Exception {
        verifyTutorialCleanup("runRolledBackTransaction", Fault.FAIL_TUTORIAL_INSERT_AND_RESTORE, 0, "sql");
    }

    @Test
    void tutorialCommitDiscardsConnectionWhenRestoreFailsAfterSuccess() throws Exception {
        verifyTutorialCleanup("runCommittedTransaction", Fault.FAIL_TUTORIAL_RESTORE, 2, "restore");
    }

    @Test
    void tutorialRollbackDiscardsConnectionWhenRestoreFailsAfterSuccess() throws Exception {
        verifyTutorialCleanup("runRolledBackTransaction", Fault.FAIL_TUTORIAL_RESTORE, 0, "restore");
    }

    @Test
    void tutorialCommitKeepsPrimaryWhenRollbackFails() throws Exception {
        verifyTutorialCleanup("runCommittedTransaction", Fault.FAIL_TUTORIAL_UPDATE_AND_ROLLBACK, 0, "sql");
    }

    @Test
    void tutorialRollbackKeepsPrimaryWhenCleanupRollbackFails() throws Exception {
        verifyTutorialCleanup("runRolledBackTransaction", Fault.FAIL_TUTORIAL_INSERT_AND_ROLLBACK, 0, "sql");
    }

    @Test
    void tutorialAssertionSurvivesRestoreFailure() throws Exception {
        verifyTutorialCleanup("runCommittedTransaction", Fault.FAIL_TUTORIAL_ASSERTION_AND_RESTORE, 0, "assertion");
    }

    @Test
    void tutorialTransactionModeFailureDoesNotRecycleUncertainConnection() throws Exception {
        for (String method : new String[] {"runCommittedTransaction", "runRolledBackTransaction"}) {
            verifyTutorialCleanup(method, Fault.FAIL_TUTORIAL_BEGIN, 0, "sql");
        }
        try (Fixture fixture = new Fixture(Fault.FAIL_TUTORIAL_BEGIN)) {
            SQLException failure = assertThrows(SQLException.class,
                    () -> IntegrationAssertions.runCrudTransaction(fixture.pool, "review_test", 3));
            assertSame(fixture.workerFault.sqlFailure, failure);
            assertEquals(1, failure.getSuppressed().length);
            assertSame(fixture.workerFault.restoreFailure, failure.getSuppressed()[0]);
            assertTrue(fixture.workerFault.damagedPhysical.isClosed());
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows());
        }
        for (boolean savepoint : new boolean[] {false, true}) {
            verifyIntegrationTransactionModeFailure(savepoint);
        }
    }

    private static void verifyIntegrationTransactionModeFailure(boolean savepoint) throws Exception {
        try (Fixture fixture = new Fixture(Fault.FAIL_TUTORIAL_BEGIN)) {
            try (Connection writer = fixture.pool.getConnection();
                 Connection observer = fixture.pool.getConnection()) {
                SQLException failure = assertThrows(SQLException.class, () -> {
                    if (savepoint) {
                        TomcatJdbcOpenGaussIntegrationTest.verifySavepointAndPartialRollback(
                                writer, observer, "review_test");
                    } else {
                        TomcatJdbcOpenGaussIntegrationTest.verifyCommitAndRollback(
                                writer, observer, "review_test");
                    }
                });
                assertSame(fixture.workerFault.sqlFailure, failure);
                assertEquals(1, failure.getSuppressed().length,
                        "failed transaction setup must enter cleanup");
                assertSame(fixture.workerFault.restoreFailure, failure.getSuppressed()[0]);
                assertTrue(fixture.workerFault.damagedPhysical.isClosed());
            }
            assertEquals(0, fixture.active());
            assertEquals(0, fixture.visibleRows());
        }
    }

    @Test
    void tutorialCommitFailureSurvivesRestoreFailure() throws Exception {
        verifyTutorialCleanup("runCommittedTransaction", Fault.FAIL_TUTORIAL_COMMIT_AND_RESTORE, 0, "sql");
    }

    @Test
    void tutorialExplicitRollbackFailureDiscardsTheConnection() throws Exception {
        verifyTutorialCleanup("runRolledBackTransaction", Fault.FAIL_TUTORIAL_ROLLBACK, 0, "rollback");
    }

    private static void verifyTutorialCleanup(String methodName, Fault fault, int expectedRows, String primary)
            throws Exception {
        try (Fixture fixture = new Fixture(fault)) {
            try (Statement setup = fixture.observer.createStatement()) {
                setup.execute("CREATE TABLE tutorial_test (id BIGINT PRIMARY KEY, content VARCHAR(128) NOT NULL)");
            }
            Method operation = TomcatJdbcExample.class.getDeclaredMethod(
                    methodName, org.apache.tomcat.jdbc.pool.DataSource.class, String.class);
            operation.setAccessible(true);
            InvocationTargetException wrapper = assertThrows(InvocationTargetException.class,
                    () -> operation.invoke(null, fixture.pool, "tutorial_test"));
            Throwable failure = wrapper.getCause();
            if ("sql".equals(primary)) {
                assertSame(fixture.workerFault.sqlFailure, failure, "business error must remain primary");
            } else if ("restore".equals(primary)) {
                assertSame(fixture.workerFault.restoreFailure, failure);
            } else if ("rollback".equals(primary)) {
                assertSame(fixture.workerFault.rollbackFailure, failure);
            } else {
                assertTrue(failure instanceof IllegalStateException, failure.toString());
                assertTrue(failure.getMessage().contains("Expected one updated row"));
            }
            if (!"restore".equals(primary) && !"rollback".equals(primary)) {
                assertTrue(failure.getSuppressed().length > 0, "cleanup error must be retained as suppressed");
            }
            if (fault == Fault.FAIL_TUTORIAL_UPDATE_AND_ROLLBACK
                    || fault == Fault.FAIL_TUTORIAL_INSERT_AND_ROLLBACK
                    || fault == Fault.FAIL_TUTORIAL_ROLLBACK) {
                assertEquals(0, fixture.workerFault.restores.get(),
                        "failed rollback must never be followed by autoCommit=true");
            }
            assertNotNull(fixture.workerFault.damagedPhysical);
            assertTrue(fixture.workerFault.damagedPhysical.isClosed(), "bad physical connection must close");
            assertEquals(0, fixture.active());
            assertTutorialRows(fixture.observer, expectedRows);
            // Borrow the entire pool, not just the first idle loan: the failed writer must not hide behind
            // the healthy observer. Every replacement must be in the default auto-commit state.
            List<Connection> loans = new ArrayList<Connection>();
            try {
                for (int index = 0; index < 4; index++) {
                    Connection loan = fixture.pool.getConnection();
                    loans.add(loan);
                    assertTrue(loan.getAutoCommit(), "unrestored transaction must not be recycled");
                    Connection physical = loan.unwrap(Connection.class);
                    assertNotSame(fixture.workerFault.damagedPhysical, physical);
                    try (Statement query = loan.createStatement(); ResultSet rows = query.executeQuery("SELECT 1")) {
                        assertTrue(rows.next());
                        assertEquals(1, rows.getInt(1));
                    }
                }
            } finally {
                IntegrationAssertions.closeAll(loans, null);
            }
            assertEquals(0, fixture.active());
            assertTutorialRows(fixture.observer, expectedRows);
        }
    }

    private static void assertTutorialRows(Connection observer, int expected) throws Exception {
        try (Statement query = observer.createStatement();
             ResultSet rows = query.executeQuery("SELECT COUNT(*) FROM tutorial_test")) {
            assertTrue(rows.next());
            assertEquals(expected, rows.getInt(1));
        }
    }


    @Test
    void tutorialExitCleanupKeepsOriginalErrorAndStillClosesThePool() throws Exception {
        verifyExitCleanup(true);
    }

    @Test
    void tutorialExitCleanupReportsItsOwnFailureWhenNoBusinessErrorExists() throws Exception {
        verifyExitCleanup(false);
    }

    private static void verifyExitCleanup(boolean hasPrimary) throws Exception {
        AtomicInteger closes = new AtomicInteger();
        SQLException dropFailure = new SQLException("injected cleanup connection failure");
        IllegalStateException closeFailure = new IllegalStateException("injected pool close failure");
        org.apache.tomcat.jdbc.pool.DataSource pool = new org.apache.tomcat.jdbc.pool.DataSource() {
            @Override
            public Connection getConnection() throws SQLException {
                throw dropFailure;
            }

            @Override
            public void close(boolean all) {
                closes.incrementAndGet();
                throw closeFailure;
            }
        };
        Method cleanup = TomcatJdbcExample.class.getDeclaredMethod("cleanupExample",
                org.apache.tomcat.jdbc.pool.DataSource.class, String.class, boolean.class, Throwable.class);
        cleanup.setAccessible(true);
        SQLException primary = new SQLException("original business error");
        if (hasPrimary) {
            cleanup.invoke(null, pool, "tutorial_test", true, primary);
            assertEquals(2, primary.getSuppressed().length);
            assertSame(dropFailure, primary.getSuppressed()[0].getCause());
            assertSame(closeFailure, primary.getSuppressed()[1]);
        } else {
            InvocationTargetException wrapper = assertThrows(InvocationTargetException.class,
                    () -> cleanup.invoke(null, pool, "tutorial_test", true, null));
            assertSame(dropFailure, wrapper.getCause().getCause());
            assertEquals(1, wrapper.getCause().getSuppressed().length);
            assertSame(closeFailure, wrapper.getCause().getSuppressed()[0]);
        }
        assertEquals(1, closes.get(), "pool close must run even after table cleanup fails");
    }

    private static Connection fakeClose(AtomicInteger closes, boolean fails) {
        return (Connection) Proxy.newProxyInstance(Connection.class.getClassLoader(),
                new Class<?>[] {Connection.class}, (proxy, method, arguments) -> {
                    if ("close".equals(method.getName())) {
                        closes.incrementAndGet();
                        if (fails) { throw new SQLException("injected close failure"); }
                        return null;
                    }
                    throw new UnsupportedOperationException(method.getName());
                });
    }

    private static Object invoke(Object delegate, Method method, Object[] arguments) throws Throwable {
        try { return method.invoke(delegate, arguments); }
        catch (InvocationTargetException exception) { throw exception.getCause(); }
    }

    private static final class WorkerFault {
        private final SQLException setupFailure = new SQLException("injected CREATE response failure", "HY000");
        private final SQLException grantFailure = new SQLException("injected GRANT failure", "42000");
        private final SQLException revokeFailure = new SQLException("injected REVOKE failure", "42000");
        private final AtomicInteger revokes = new AtomicInteger();
        private final SQLException sqlFailure = new SQLException("injected worker UPDATE failure", "42000");
        private final SQLException restoreFailure = new SQLException("injected worker restore failure", "HY000");
        private final SQLException rollbackFailure = new SQLException("injected tutorial rollback failure", "HY000");
        private Connection damagedPhysical;
        private final AtomicInteger failures = new AtomicInteger();
        private final AtomicInteger restores = new AtomicInteger();
        private final AtomicInteger closes = new AtomicInteger();
    }

    private static Connection wrapConnection(Connection physical, Fault fault, WorkerFault workerFault) {
        return (Connection) Proxy.newProxyInstance(Connection.class.getClassLoader(),
                new Class<?>[] {Connection.class}, (proxy, method, arguments) -> {
                    if ("setAutoCommit".equals(method.getName()) && Boolean.FALSE.equals(arguments[0])
                            && fault == Fault.FAIL_TUTORIAL_BEGIN) {
                        workerFault.damagedPhysical = physical;
                        workerFault.failures.incrementAndGet();
                        physical.setAutoCommit(false);
                        throw workerFault.sqlFailure;
                    }
                    if ("commit".equals(method.getName()) && fault == Fault.FAIL_TUTORIAL_COMMIT_AND_RESTORE) {
                        workerFault.damagedPhysical = physical;
                        workerFault.failures.incrementAndGet();
                        throw workerFault.sqlFailure;
                    }
                    if ("rollback".equals(method.getName())
                            && (fault == Fault.FAIL_TUTORIAL_ROLLBACK
                            || (workerFault.failures.get() > 0
                            && (fault == Fault.FAIL_TUTORIAL_UPDATE_AND_ROLLBACK
                            || fault == Fault.FAIL_TUTORIAL_INSERT_AND_ROLLBACK)))) {
                        workerFault.damagedPhysical = physical;
                        throw workerFault.rollbackFailure;
                    }
                    if ("rollback".equals(method.getName()) && workerFault.failures.get() > 0
                            && (fault == Fault.FAIL_WORKER_UPDATE_AND_ROLLBACK
                            || fault == Fault.FAIL_WORKER_ASSERTION_AND_ROLLBACK)) {
                        throw new SQLException("injected worker rollback failure", "HY000");
                    }
                    if ("setAutoCommit".equals(method.getName()) && Boolean.TRUE.equals(arguments[0])
                            && !physical.getAutoCommit()) {
                        workerFault.restores.incrementAndGet();
                        if (fault == Fault.FAIL_WORKER_RESTORE || fault == Fault.FAIL_TUTORIAL_RESTORE
                                || fault == Fault.FAIL_TUTORIAL_UPDATE_AND_RESTORE
                                || fault == Fault.FAIL_TUTORIAL_INSERT_AND_RESTORE
                                || fault == Fault.FAIL_TUTORIAL_ASSERTION_AND_RESTORE
                                || fault == Fault.FAIL_TUTORIAL_BEGIN
                                || fault == Fault.FAIL_TUTORIAL_COMMIT_AND_RESTORE) {
                            workerFault.damagedPhysical = physical;
                            throw workerFault.restoreFailure;
                        }
                    }
                    if ("close".equals(method.getName()) && !physical.isClosed()) {
                        workerFault.closes.incrementAndGet();
                    }
                    if (fault == Fault.SKIP_COMMIT && "commit".equals(method.getName())) { return null; }
                    Object result = invoke(physical, method, arguments);
                    if (result instanceof java.sql.PreparedStatement && "prepareStatement".equals(method.getName())
                            && (((String) arguments[0]).startsWith("UPDATE ")
                            || ((String) arguments[0]).startsWith("INSERT INTO tutorial_test"))) {
                        return Proxy.newProxyInstance(java.sql.PreparedStatement.class.getClassLoader(),
                                new Class<?>[] {java.sql.PreparedStatement.class}, (statementProxy, operation, values) -> {
                                    if ("executeUpdate".equals(operation.getName())) {
                                        String sql = (String) arguments[0];
                                        boolean failedUpdate = sql.startsWith("UPDATE ")
                                                && (fault == Fault.FAIL_TUTORIAL_UPDATE_AND_RESTORE
                                                || fault == Fault.FAIL_TUTORIAL_UPDATE_AND_ROLLBACK);
                                        boolean failedInsert = sql.startsWith("INSERT INTO tutorial_test")
                                                && (fault == Fault.FAIL_TUTORIAL_INSERT_AND_RESTORE
                                                || fault == Fault.FAIL_TUTORIAL_INSERT_AND_ROLLBACK);
                                        if (failedUpdate || failedInsert) {
                                            workerFault.damagedPhysical = physical;
                                            workerFault.failures.incrementAndGet();
                                            throw workerFault.sqlFailure;
                                        }
                                        if (sql.startsWith("UPDATE ") && fault == Fault.FAIL_TUTORIAL_ASSERTION_AND_RESTORE) {
                                            workerFault.damagedPhysical = physical;
                                            workerFault.failures.incrementAndGet();
                                            return 0;
                                        }
                                        if (fault == Fault.FAIL_WORKER_UPDATE
                                                || fault == Fault.FAIL_WORKER_UPDATE_AND_ROLLBACK) {
                                            workerFault.failures.incrementAndGet();
                                            throw workerFault.sqlFailure;
                                        }
                                        if (fault == Fault.FAIL_WORKER_ASSERTION_AND_ROLLBACK) {
                                            workerFault.failures.incrementAndGet();
                                            return 0; // Fail the worker's own row-count assertion, outside the driver.
                                        }
                                    }
                                    return invoke(result, operation, values);
                                });
                    }
                    if (result instanceof java.sql.DatabaseMetaData && "getMetaData".equals(method.getName())) {
                        return Proxy.newProxyInstance(java.sql.DatabaseMetaData.class.getClassLoader(),
                                new Class<?>[] {java.sql.DatabaseMetaData.class}, (metadataProxy, operation, values) -> {
                                    if (Arrays.asList("getTables", "getColumns", "getIndexInfo")
                                            .contains(operation.getName())) {
                                        throw new SQLException("unsupported MySQL metadata query in Dolphin fixture");
                                    }
                                    return invoke(result, operation, values);
                                });
                    }
                    if (result instanceof Statement && "createStatement".equals(method.getName())) {
                        Statement statement = (Statement) result;
                        return Proxy.newProxyInstance(Statement.class.getClassLoader(),
                                new Class<?>[] {Statement.class}, (statementProxy, operation, values) -> {
                                    if (values != null && values.length > 0 && values[0] instanceof String) {
                                        String sql = ((String) values[0]).trim().toUpperCase(Locale.ROOT);
                                        if ("execute".equals(operation.getName())
                                                && ((fault == Fault.SKIP_INDEX && sql.startsWith("CREATE INDEX"))
                                                || (fault == Fault.SKIP_DROP && sql.startsWith("DROP TABLE")))) {
                                            return false;
                                        }
                                        if ("execute".equals(operation.getName())) {
                                            if (sql.startsWith("CREATE TABLE SETUP_REVIEW")
                                                    && (fault == Fault.FAIL_CREATE_BEFORE_EXECUTE
                                                    || fault == Fault.FAIL_CREATE_AFTER_EXECUTE)) {
                                                if (fault == Fault.FAIL_CREATE_AFTER_EXECUTE) {
                                                    invoke(statement, operation, values);
                                                }
                                                throw workerFault.setupFailure;
                                            }
                                            if (sql.startsWith("GRANT SELECT") && fault == Fault.FAIL_GRANT_AND_REVOKE) {
                                                throw workerFault.grantFailure;
                                            }
                                            if (sql.startsWith("REVOKE SELECT")
                                                    && (fault == Fault.FAIL_GRANT_AND_REVOKE || fault == Fault.FAIL_REVOKE)
                                                    && workerFault.revokes.incrementAndGet() > 1) {
                                                throw workerFault.revokeFailure;
                                            }
                                        }
                                        if (fault == Fault.FAIL_SELECT && sql.equals("SELECT 1")) {
                                            throw new SQLException("injected SELECT failure");
                                        }
                                    }
                                    return invoke(statement, operation, values);
                                });
                    }
                    return result;
                });
    }

    private static final class Fixture implements AutoCloseable {
        private final WorkerFault workerFault = new WorkerFault();
        private final Connection observer;
        private final org.apache.tomcat.jdbc.pool.DataSource pool;
        private Fixture(Fault fault) throws Exception {
            String url = "jdbc:h2:mem:pool_review_" + UUID.randomUUID().toString().replace("-", "");
            observer = DriverManager.getConnection(url);
            try (Statement statement = observer.createStatement()) {
                // Test-only projection of openGauss's catalog, backed by H2's actual index state.
                statement.execute("CREATE SCHEMA IF NOT EXISTS pg_catalog");
                statement.execute("CREATE VIEW pg_catalog.pg_indexes AS "
                        + "SELECT index_schema AS schemaname, table_name AS tablename, index_name AS indexname "
                        + "FROM information_schema.indexes");
                statement.execute("CREATE TABLE review_test (id BIGINT PRIMARY KEY, worker_no INT NOT NULL, content VARCHAR(128) NOT NULL)");
            }
            Map<String, String> configuration = new HashMap<String, String>();
            configuration.put("OPENGAUSS_MYSQL_PASSWORD", "test-only");
            pool = TomcatJdbcDataSourceProvider.create(configuration);
            pool.setUsername("");
            pool.setPassword("");
            assertTrue(pool.getJdbcInterceptors().contains("ConnectionState"));
            assertTrue(pool.getJdbcInterceptors().contains("StatementFinalizer"));
            org.h2.jdbcx.JdbcDataSource physicalSource = new org.h2.jdbcx.JdbcDataSource();
            physicalSource.setURL(url);
            javax.sql.DataSource faultySource = (javax.sql.DataSource) Proxy.newProxyInstance(
                    javax.sql.DataSource.class.getClassLoader(), new Class<?>[] {javax.sql.DataSource.class},
                    (proxy, method, arguments) -> {
                        Object result = invoke(physicalSource, method, arguments);
                        return result instanceof Connection ? wrapConnection((Connection) result, fault, workerFault) : result;
                    });
            pool.setDataSource(faultySource);
            pool.setInitialSize(1);
            pool.setMinIdle(0);
            pool.setMaxIdle(4);
            pool.setMaxActive(4);
            pool.setMaxWait(800);
            pool.setTestOnBorrow(false);
            pool.setTestWhileIdle(false);
            pool.createPool();
        }
        private int active() { return pool.getActive(); }
        private int visibleRows() throws Exception {
            try (Statement statement = observer.createStatement();
                 ResultSet rows = statement.executeQuery("SELECT COUNT(*) FROM review_test")) {
                assertTrue(rows.next());
                return rows.getInt(1);
            }
        }
        private boolean tableExists(String table) throws Exception {
            try (ResultSet rows = observer.getMetaData().getTables(null, null, table, null)) {
                return rows.next();
            }
        }
        public void close() throws Exception {
            try { pool.close(true); } finally { observer.close(); }
        }
    }

    private static final class SilentEndpoint implements AutoCloseable {
        private final ServerSocket server = new ServerSocket(0, 8, java.net.InetAddress.getByName("127.0.0.1"));
        private final List<Socket> sockets = new ArrayList<Socket>();
        private final AtomicInteger accepted = new AtomicInteger();
        private final Thread acceptor;
        private SilentEndpoint() throws Exception {
            acceptor = new Thread(() -> {
                try {
                    while (!server.isClosed()) {
                        Socket socket = server.accept();
                        synchronized (sockets) { sockets.add(socket); }
                        accepted.incrementAndGet();
                    }
                } catch (java.io.IOException exception) {
                    if (!server.isClosed()) { throw new RuntimeException(exception); }
                }
            }, "silent-mysql-endpoint");
            acceptor.setDaemon(true);
            acceptor.start();
        }
        private String url() {
            return "jdbc:mysql://127.0.0.1:" + server.getLocalPort()
                    + "/test?useSSL=false&connectTimeout=500&socketTimeout=250";
        }
        public void close() throws Exception {
            server.close();
            acceptor.join(2000);
            synchronized (sockets) { for (Socket socket : sockets) { socket.close(); } }
            assertFalse(acceptor.isAlive(), "local socket fixture must terminate");
        }
    }
}
