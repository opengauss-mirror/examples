package org.opengauss.druid;

import com.alibaba.druid.pool.DruidDataSource;
import com.mysql.cj.jdbc.AbandonedConnectionCleanupThread;

import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.Statement;
import java.util.Arrays;
import java.util.UUID;

/** End-to-end CRUD and transaction example using Druid over Dolphin MySQL protocol. */
public final class DruidExample {
    private DruidExample() {
    }

    public static void main(String[] args) throws Exception {
        java.util.logging.Logger.getLogger("com.alibaba.druid")
                .setLevel(java.util.logging.Level.OFF);
        String table = "druid_example_" + UUID.randomUUID().toString().replace("-", "");
        DruidDataSource dataSource = DruidDataSourceProvider.fromEnvironment();
        boolean tableMayExist = false;
        Throwable failure = null;
        try {
            System.out.println("[E2E] 1/7 Initializing Druid connection pool");
            dataSource.init();
            System.out.printf("[E2E] Pool config maxActive=%d maxWait=%d validationQuery=%s%n",
                    dataSource.getMaxActive(), dataSource.getMaxWait(),
                    dataSource.getValidationQuery());
            try (Connection connection = dataSource.getConnection()) {
                verifyConnection(connection);
            }
            System.out.println("[E2E] 2/7 Creating isolated table " + table);
            // CREATE may succeed even if closing its statement or connection subsequently fails.
            tableMayExist = true;
            createTable(dataSource, table);
            System.out.println("[E2E] 3/7 Running PreparedStatement, batch and CRUD transaction");
            runCommittedTransaction(dataSource, table);
            verifyCommittedRowsAndDelete(dataSource, table);
            System.out.println("[E2E] 4/7 Commit verified");
            runRolledBackTransaction(dataSource, table);
            verifyRolledBackRow(dataSource, table);
            System.out.println("[E2E] 5/7 Rollback verified");
            if (dataSource.getActiveCount() != 0 || dataSource.getPoolingCount() < 1) {
                throw new IllegalStateException("Unexpected pool state after returning connections");
            }
            System.out.printf("[E2E] 6/7 Pool state poolingCount=%d activeCount=%d createCount=%d%n",
                    dataSource.getPoolingCount(), dataSource.getActiveCount(),
                    dataSource.getCreateCount());
        } catch (Exception | Error exception) {
            failure = exception;
            throw exception;
        } finally {
            cleanupExample(dataSource, table, tableMayExist, failure);
        }
        System.out.println("[E2E] 7/7 PASS: Druid end-to-end flow completed");
    }

    private static void cleanupExample(
            DruidDataSource dataSource, String table, boolean tableMayExist, Throwable failure) throws Exception {
        Throwable primary = failure;
        try {
            if (tableMayExist) {
                dropTable(dataSource, table);
            }
        } catch (Exception | Error cleanupFailure) {
            primary = appendFailure(primary, cleanupFailure);
        }
        try {
            dataSource.close();
        } catch (Exception | Error closeFailure) {
            primary = appendFailure(primary, closeFailure);
        }
        try {
            shutdownMysqlCleanupThread();
        } catch (Exception | Error shutdownFailure) {
            primary = appendFailure(primary, shutdownFailure);
        }
        if (failure == null && primary != null) {
            if (primary instanceof Exception) {
                throw (Exception) primary;
            }
            throw (Error) primary;
        }
    }

    private static Throwable appendFailure(Throwable primary, Throwable additional) {
        if (primary == null) {
            return additional;
        }
        if (primary != additional) {
            primary.addSuppressed(additional);
        }
        return primary;
    }

    private static void verifyConnection(Connection connection) throws Exception {
        if (!connection.isValid(3)) {
            throw new IllegalStateException("JDBC connection is not valid");
        }
        try (Statement statement = connection.createStatement();
             ResultSet resultSet = statement.executeQuery("SELECT version(), current_user")) {
            if (!resultSet.next()) {
                throw new IllegalStateException("openGauss returned no metadata row");
            }
            String serverVersion = resultSet.getString(1);
            String currentUser = resultSet.getString(2);
            if (!serverVersion.toLowerCase().contains("opengauss")
                    || currentUser == null || currentUser.isEmpty()) {
                throw new IllegalStateException("Unexpected server metadata");
            }
            System.out.println("[E2E] Connected server=" + serverVersion);
            System.out.println("[E2E] Connected user=" + currentUser);
        }
    }

    private static void createTable(DruidDataSource dataSource, String table) throws Exception {
        try (Connection connection = dataSource.getConnection();
             Statement statement = connection.createStatement()) {
            statement.execute("CREATE TABLE " + table + " ("
                    + "id BIGINT PRIMARY KEY, name VARCHAR(64) NOT NULL, score INT NOT NULL)");
        }
    }

    private static void runCommittedTransaction(DruidDataSource dataSource, String table) throws Exception {
        try (Connection connection = dataSource.getConnection();
             Connection observer = dataSource.getConnection()) {
            observer.setAutoCommit(true);
            observer.setTransactionIsolation(Connection.TRANSACTION_READ_COMMITTED);
            boolean originalAutoCommit = connection.getAutoCommit();
            Throwable failure = null;
            try {
                connection.setAutoCommit(false);
                try (PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO " + table + "(id, name, score) VALUES (?, ?, ?)")) {
                    insert.setLong(1, 1L);
                    insert.setString(2, "openGauss");
                    insert.setInt(3, 100);
                    insert.addBatch();
                    insert.setLong(1, 2L);
                    insert.setString(2, "Druid");
                    insert.setInt(3, 95);
                    insert.addBatch();
                    int[] counts = insert.executeBatch();
                    if (counts.length != 2) {
                        throw new IllegalStateException("Expected two batch results");
                    }
                    for (int count : counts) {
                        if (count != 1 && count != Statement.SUCCESS_NO_INFO) {
                            throw new IllegalStateException("Unexpected batch update count: " + count);
                        }
                    }
                    System.out.println("[DML] Batch insert update counts=" + Arrays.toString(counts));
                }

                try (PreparedStatement update = connection.prepareStatement(
                        "UPDATE " + table + " SET score = ? WHERE id = ?")) {
                    update.setInt(1, 99);
                    update.setLong(2, 2L);
                    int updated = update.executeUpdate();
                    if (updated != 1) {
                        throw new IllegalStateException("Expected one updated row");
                    }
                    System.out.println("[DML] UPDATE id=2: affected rows=" + updated);
                }
                requireRowCount(observer, table, 0, "rows must be invisible before COMMIT");
                connection.commit();
                requireRowCount(observer, table, 2, "explicit COMMIT must publish both rows");
                System.out.println("[TCL] COMMIT completed; reading rows from a new borrowed connection");
            } catch (Exception | Error exception) {
                failure = exception;
                throw exception;
            } finally {
                finishTransaction(connection, originalAutoCommit, failure);
            }
        }
    }

    private static void verifyCommittedRowsAndDelete(DruidDataSource dataSource, String table) throws Exception {
        try (Connection connection = dataSource.getConnection()) {
            try (PreparedStatement query = connection.prepareStatement(
                    "SELECT id, name, score FROM " + table + " WHERE id IN (?, ?) ORDER BY id")) {
                query.setLong(1, 1L);
                query.setLong(2, 2L);
                try (ResultSet resultSet = query.executeQuery()) {
                    int rows = 0;
                    int totalScore = 0;
                    while (resultSet.next()) {
                        rows++;
                        long id = resultSet.getLong("id");
                        String name = resultSet.getString("name");
                        int score = resultSet.getInt("score");
                        String expectedName = rows == 1 ? "openGauss" : "Druid";
                        int expectedScore = rows == 1 ? 100 : 99;
                        if (id != rows || !expectedName.equals(name) || score != expectedScore) {
                            throw new IllegalStateException("Unexpected committed row");
                        }
                        totalScore += score;
                        System.out.printf("[DQL] id=%d, name=%s, score=%d%n", id, name, score);
                    }
                    if (rows != 2 || totalScore != 199) {
                        throw new IllegalStateException("Unexpected CRUD verification result");
                    }
                    System.out.printf("[DQL] Committed rows=%d, total score=%d%n", rows, totalScore);
                }
            }
            try (PreparedStatement delete = connection.prepareStatement(
                    "DELETE FROM " + table + " WHERE id = ?")) {
                delete.setLong(1, 1L);
                int deleted = delete.executeUpdate();
                if (deleted != 1) {
                    throw new IllegalStateException("Expected one deleted row");
                }
                System.out.println("[DML] DELETE id=1: affected rows=" + deleted);
            }
            try (Statement statement = connection.createStatement();
                 ResultSet resultSet = statement.executeQuery(
                         "SELECT COUNT(*), MIN(id) FROM " + table)) {
                if (!resultSet.next() || resultSet.getInt(1) != 1 || resultSet.getLong(2) != 2L) {
                    throw new IllegalStateException("Unexpected rows after DELETE");
                }
                System.out.println("[DQL] After DELETE: remaining rows=1, remaining id=2");
            }
        }
    }

    private static void runRolledBackTransaction(DruidDataSource dataSource, String table) throws Exception {
        try (Connection connection = dataSource.getConnection();
             Connection observer = dataSource.getConnection()) {
            observer.setAutoCommit(true);
            observer.setTransactionIsolation(Connection.TRANSACTION_READ_COMMITTED);
            boolean originalAutoCommit = connection.getAutoCommit();
            Throwable failure = null;
            try {
                connection.setAutoCommit(false);
                try (PreparedStatement insert = connection.prepareStatement(
                        "INSERT INTO " + table + "(id, name, score) VALUES (?, ?, ?)")) {
                    insert.setLong(1, 3L);
                    insert.setString(2, "must be rolled back");
                    insert.setInt(3, 0);
                    if (insert.executeUpdate() != 1) {
                        throw new IllegalStateException("Expected one row before rollback");
                    }
                }
                connection.rollback();
                try (Statement check = connection.createStatement();
                     ResultSet rows = check.executeQuery("SELECT COUNT(*) FROM " + table + " WHERE id = 3")) {
                    if (!rows.next() || rows.getInt(1) != 0) {
                        throw new IllegalStateException("ROLLBACK must remove id=3 from the writer");
                    }
                }
                try (Statement check = observer.createStatement();
                     ResultSet rows = check.executeQuery("SELECT COUNT(*) FROM " + table + " WHERE id = 3")) {
                    if (!rows.next() || rows.getInt(1) != 0) {
                        throw new IllegalStateException("explicit ROLLBACK must remove id=3");
                    }
                }
                System.out.println("[TCL] ROLLBACK completed for inserted id=3");
            } catch (Exception | Error exception) {
                failure = exception;
                throw exception;
            } finally {
                finishTransaction(connection, originalAutoCommit, failure);
            }
        }
    }

    private static void verifyRolledBackRow(DruidDataSource dataSource, String table) throws Exception {
        try (Connection connection = dataSource.getConnection();
             Statement statement = connection.createStatement();
             ResultSet resultSet = statement.executeQuery("SELECT COUNT(*) FROM " + table + " WHERE id = 3")) {
            if (!resultSet.next() || resultSet.getInt(1) != 0) {
                throw new IllegalStateException("Rolled-back row is still visible");
            }
            System.out.println("[DQL] After ROLLBACK: rows with id=3=" + resultSet.getInt(1));
        }
    }

    private static void dropTable(DruidDataSource dataSource, String table) throws Exception {
        try (Connection connection = dataSource.getConnection();
             Statement statement = connection.createStatement()) {
            statement.execute("DROP TABLE IF EXISTS " + table);
            try (PreparedStatement query = connection.prepareStatement(
                    "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?")) {
                query.setString(1, table);
                try (ResultSet rows = query.executeQuery()) {
                    if (!rows.next() || rows.getInt(1) != 0) {
                        throw new IllegalStateException("Test table still exists after DROP TABLE");
                    }
                }
            }
            System.out.println("[E2E] Cleanup completed for " + table);
        }
    }

    private static void requireRowCount(Connection observer, String table, int expected, String message)
            throws Exception {
        try (Statement check = observer.createStatement();
             ResultSet rows = check.executeQuery("SELECT COUNT(*) FROM " + table)) {
            if (!rows.next() || rows.getInt(1) != expected) {
                throw new IllegalStateException(message);
            }
        }
    }

    static void finishTransaction(
            Connection connection, boolean originalAutoCommit, Throwable failure) throws Exception {
        try {
            // Resolve the physical transaction even if the pool wrapper lost its transaction state.
            Connection physical = connection instanceof com.alibaba.druid.pool.DruidPooledConnection
                    ? ((com.alibaba.druid.pool.DruidPooledConnection) connection).getConnection() : connection;
            physical.rollback();
            connection.rollback();
            physical.setAutoCommit(originalAutoCommit);
            connection.setAutoCommit(originalAutoCommit);
        } catch (Exception cleanupFailure) {
            discardConnection(connection, cleanupFailure);
            if (failure != null) {
                if (cleanupFailure != failure) {
                    failure.addSuppressed(cleanupFailure);
                }
            } else {
                throw cleanupFailure;
            }
        }
    }

    private static void discardConnection(Connection connection, Throwable failure) {
        if (!(connection instanceof com.alibaba.druid.pool.DruidPooledConnection)) {
            try {
                connection.close();
            } catch (Exception closeFailure) {
                failure.addSuppressed(closeFailure);
            }
            return;
        }
        com.alibaba.druid.pool.DruidPooledConnection pooled =
                (com.alibaba.druid.pool.DruidPooledConnection) connection;
        com.alibaba.druid.pool.DruidConnectionHolder holder = pooled.getConnectionHolder();
        try {
            if (holder != null) {
                ((DruidDataSource) holder.getDataSource()).discardConnection(holder);
            }
        } catch (Exception discardFailure) {
            failure.addSuppressed(discardFailure);
            try {
                pooled.getConnection().close();
            } catch (Exception closeFailure) {
                failure.addSuppressed(closeFailure);
            }
        } finally {
            pooled.disable(failure);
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
        System.out.println("[E2E] MySQL Connector/J cleanup thread stopped");
    }
}
