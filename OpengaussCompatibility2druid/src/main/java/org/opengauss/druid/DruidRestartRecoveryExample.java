package org.opengauss.druid;

import com.alibaba.druid.pool.DruidDataSource;
import com.mysql.cj.jdbc.AbandonedConnectionCleanupThread;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.sql.Connection;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;

/** Human-operated database restart recovery verification for Druid. */
public final class DruidRestartRecoveryExample {
    private static final long RECOVERY_TIMEOUT_MILLIS = 60_000L;

    private DruidRestartRecoveryExample() {
    }

    public static void main(String[] args) throws Exception {
        java.util.logging.Logger.getLogger("com.alibaba.druid")
                .setLevel(java.util.logging.Level.OFF);
        Connection staleConnection = null;
        try {
            try (DruidDataSource dataSource = DruidDataSourceProvider.fromEnvironment()) {
                // Start with one connection to verify the pre-restart baseline.
                dataSource.setInitialSize(1);
                // Do not replenish idle connections while the database is deliberately offline.
                dataSource.setMinIdle(0);
                // Bound this manual scenario to two simultaneous connections.
                dataSource.setMaxActive(2);
                // Wait at most three seconds for each borrow attempt during recovery polling.
                dataSource.setMaxWait(3000L);
                // Disable idle keep-alive retries while the database is deliberately offline.
                dataSource.setKeepAlive(false);
                // Check borrowed connections so a stale physical connection is not reused.
                dataSource.setTestOnBorrow(true);
                // Let the outer recovery loop control retries instead of Druid's create retries.
                dataSource.setConnectionErrorRetryAttempts(0);
                dataSource.init();

                staleConnection = dataSource.getConnection();
                assertSelectOne(staleConnection);
                System.out.println("[RESTART] 1/4 PASS baseline connection and SELECT 1");

                waitForEnter("[MANUAL] Stop openGauss in the VM, wait until it is fully stopped, "
                        + "then press ENTER here.");
                assertConnectionBecameInvalid(staleConnection);
                System.out.println("[RESTART] 2/4 PASS pre-restart physical connection became invalid");
                closeQuietly(staleConnection);
                staleConnection = null;

                waitForEnter("[MANUAL] Start openGauss in the VM, wait until db_state is Normal, "
                        + "then press ENTER here.");
                waitForFreshConnection(dataSource);
                System.out.println("[RESTART] 3/4 PASS fresh pooled connection executed SELECT 1");
                if (dataSource.getActiveCount() != 0 || dataSource.getPoolingCount() < 1) {
                    throw new IllegalStateException("Unexpected pool state after restart recovery");
                }
                System.out.printf("[RESTART] 4/4 PASS active=%d idle=%d createCount=%d%n",
                        dataSource.getActiveCount(), dataSource.getPoolingCount(),
                        dataSource.getCreateCount());
            }
        } finally {
            closeQuietly(staleConnection);
            shutdownMysqlCleanupThread();
        }
        System.out.println("[PASS] Druid database restart recovery completed.");
    }

    private static void assertConnectionBecameInvalid(Connection connection) throws Exception {
        try {
            assertSelectOne(connection);
        } catch (SQLException expected) {
            System.out.println("[RESTART] Expected stale-connection failure: "
                    + expected.getClass().getSimpleName());
            return;
        }
        throw new IllegalStateException(
                "The original physical connection still worked; verify that openGauss was stopped");
    }

    private static void waitForFreshConnection(DruidDataSource dataSource) throws Exception {
        long deadline = System.nanoTime() + RECOVERY_TIMEOUT_MILLIS * 1_000_000L;
        SQLException lastFailure = null;
        while (System.nanoTime() < deadline) {
            try (Connection connection = dataSource.getConnection()) {
                assertSelectOne(connection);
                return;
            } catch (SQLException exception) {
                lastFailure = exception;
                Thread.sleep(1000L);
            }
        }
        throw new SQLException("No valid connection was obtained within the recovery timeout",
                lastFailure);
    }

    private static void assertSelectOne(Connection connection) throws SQLException {
        try (Statement statement = connection.createStatement();
             ResultSet resultSet = statement.executeQuery("SELECT 1")) {
            if (!resultSet.next() || resultSet.getInt(1) != 1) {
                throw new SQLException("SELECT 1 returned an unexpected result");
            }
        }
    }

    private static void waitForEnter(String message) throws Exception {
        System.out.println(message);
        BufferedReader reader = new BufferedReader(new InputStreamReader(System.in));
        if (reader.readLine() == null) {
            throw new IllegalStateException("Standard input was closed before confirmation");
        }
    }

    private static void closeQuietly(Connection connection) {
        if (connection == null) {
            return;
        }
        try {
            connection.close();
        } catch (SQLException ignored) {
            // The database is deliberately unavailable at this point.
        }
    }

    private static void shutdownMysqlCleanupThread() throws InterruptedException {
        AbandonedConnectionCleanupThread.uncheckedShutdown();
        long deadline = System.nanoTime() + 2_000_000_000L;
        while (AbandonedConnectionCleanupThread.isAlive() && System.nanoTime() < deadline) {
            Thread.sleep(50L);
        }
        if (AbandonedConnectionCleanupThread.isAlive()) {
            throw new IllegalStateException("MySQL Connector/J cleanup thread did not stop");
        }
    }
}
