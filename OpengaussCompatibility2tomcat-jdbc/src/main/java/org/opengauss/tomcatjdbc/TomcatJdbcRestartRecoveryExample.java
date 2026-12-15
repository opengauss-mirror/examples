package org.opengauss.tomcatjdbc;

import com.mysql.cj.jdbc.AbandonedConnectionCleanupThread;
import org.apache.tomcat.jdbc.pool.DataSource;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.sql.Connection;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;

/** Human-operated database restart recovery verification for Tomcat JDBC Pool. */
public final class TomcatJdbcRestartRecoveryExample {
    private static final long RECOVERY_TIMEOUT_MILLIS = 60_000L;

    private TomcatJdbcRestartRecoveryExample() {
    }

    public static void main(String[] args) throws Exception {
        DataSource dataSource = TomcatJdbcDataSourceProvider.fromEnvironment();
        dataSource.setInitialSize(1);
        dataSource.setMinIdle(1);
        dataSource.setMaxIdle(2);
        dataSource.setMaxActive(2);
        dataSource.setMaxWait(3000);
        dataSource.setTestOnBorrow(true);
        dataSource.setValidationQuery("SELECT 1");
        Connection staleConnection = null;
        try {
            dataSource.createPool();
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
            if (dataSource.getActive() != 0 || dataSource.getIdle() < 1) {
                throw new IllegalStateException("Unexpected pool state after restart recovery");
            }
            System.out.printf("[RESTART] 4/4 PASS active=%d idle=%d size=%d%n",
                    dataSource.getActive(), dataSource.getIdle(), dataSource.getSize());
        } finally {
            closeQuietly(staleConnection);
            try {
                dataSource.close(true);
            } finally {
                shutdownMysqlCleanupThread();
            }
        }
        System.out.println("[PASS] Tomcat JDBC Pool database restart recovery completed.");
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

    private static void waitForFreshConnection(DataSource dataSource) throws Exception {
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
