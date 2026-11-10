package org.opengauss.tomcatjdbc;

import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.Timeout;

import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Proxy;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.Statement;
import java.util.Arrays;
import java.util.Collections;
import java.util.UUID;
import java.util.concurrent.Callable;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

/** Verifies the test assertions themselves. H2 results are not openGauss compatibility results. */
@Timeout(15)
class TomcatJdbcReviewRegressionTest {
    @Test
    void genuineCommitAndSavepointPassAcrossIndependentConnections() throws Exception {
        try (Fixture fixture = new Fixture()) {
            TomcatJdbcOpenGaussIntegrationTest.verifyCommitAndRollback(
                    fixture.writer, fixture.observer, "review_test");
            TomcatJdbcOpenGaussIntegrationTest.verifySavepointAndPartialRollback(
                    fixture.writer, fixture.observer, "review_test");
            assertEquals(0, fixture.visibleRows());
        }
        TomcatJdbcOpenGaussIntegrationTest.runConcurrentWorkers(
                Arrays.<Callable<Integer>>asList(() -> 0, () -> 1), 2L, TimeUnit.SECONDS);
        ExecutionException workerFailure = assertThrows(ExecutionException.class,
                () -> TomcatJdbcOpenGaussIntegrationTest.runConcurrentWorkers(
                        Collections.<Callable<Integer>>singletonList(() -> {
                            throw new IllegalStateException("injected worker failure");
                        }), 2L, TimeUnit.SECONDS));
        assertTrue(workerFailure.getCause() instanceof IllegalStateException);
    }

    @Test
    void skippedCommitIsRejectedBeforeAutoCommitCanRescueIt() throws Exception {
        try (Fixture fixture = new Fixture()) {
            AtomicInteger commits = new AtomicInteger();
            Connection broken = withoutCommit(fixture.writer, commits);
            AssertionError failure = assertThrows(AssertionError.class,
                    () -> TomcatJdbcOpenGaussIntegrationTest.verifyCommitAndRollback(
                            broken, fixture.observer, "review_test"));
            assertTrue(failure.getMessage().contains("explicit commit"));
            assertEquals(1, commits.get());
            assertTrue(fixture.writer.getAutoCommit());
            assertEquals(0, fixture.visibleRows(), "failed assertion must roll back before restoring autoCommit");
        }
    }

    @Test
    void skippedSavepointCommitIsAlsoRejected() throws Exception {
        try (Fixture fixture = new Fixture()) {
            AtomicInteger commits = new AtomicInteger();
            AssertionError failure = assertThrows(AssertionError.class,
                    () -> TomcatJdbcOpenGaussIntegrationTest.verifySavepointAndPartialRollback(
                            withoutCommit(fixture.writer, commits), fixture.observer, "review_test"));
            assertTrue(failure.getMessage().contains("explicit commit"));
            assertEquals(1, commits.get());
            assertEquals(0, fixture.visibleRows());
        }
    }

    @Test
    void stalledWorkerTimesOutAndExitsBeforeFailureReturns() throws Exception {
        CountDownLatch started = new CountDownLatch(1);
        CountDownLatch neverReleased = new CountDownLatch(1);
        AtomicBoolean stopped = new AtomicBoolean();
        Callable<Integer> stalled = () -> {
            started.countDown();
            try {
                neverReleased.await();
                return 0;
            } finally {
                stopped.set(true);
            }
        };
        long start = System.nanoTime();
        AssertionError failure = assertThrows(AssertionError.class,
                () -> TomcatJdbcOpenGaussIntegrationTest.runConcurrentWorkers(
                        Collections.singletonList(stalled), 500L, TimeUnit.MILLISECONDS));
        assertTrue(System.nanoTime() - start < TimeUnit.SECONDS.toNanos(5L),
                "stalled-worker failure must return within a bounded time");
        assertTrue(failure.getMessage().contains("concurrency deadline"));
        assertEquals(0L, started.getCount());
        assertTrue(stopped.get(), "cancelled worker must finish its cleanup before this method returns");

        String url = TomcatJdbcOpenGaussIntegrationTest.withTestTimeouts(
                "jdbc:mysql://localhost/test?socketTimeout=0&connectTimeout=0&characterEncoding=UTF-8");
        assertTrue(url.contains("connectTimeout=3000&socketTimeout=5000"));
        assertTrue(url.contains("characterEncoding=UTF-8"));
        assertFalse(url.contains("socketTimeout=0"));

        // An interrupted caller must still clean up and retain its interrupt status.
        Thread.currentThread().interrupt();
        try {
            assertThrows(InterruptedException.class,
                    () -> TomcatJdbcOpenGaussIntegrationTest.runConcurrentWorkers(
                            Collections.<Callable<Integer>>singletonList(() -> 0),
                            2L, TimeUnit.SECONDS));
            assertTrue(Thread.currentThread().isInterrupted());
        } finally {
            Thread.interrupted();
        }
    }


    @Test
    void workerFailureSurvivesExecutorCleanupFailure() throws Exception {
        IllegalStateException original = new IllegalStateException("injected worker failure");
        ExecutionException failure = assertThrows(ExecutionException.class,
                () -> TomcatJdbcOpenGaussIntegrationTest.runConcurrentWorkers(
                        Collections.<Callable<Integer>>singletonList(() -> { throw original; }),
                        2L, TimeUnit.SECONDS, new NonTerminatingExecutor(), 1L, TimeUnit.MILLISECONDS));
        org.junit.jupiter.api.Assertions.assertSame(original, failure.getCause());
        assertEquals(1, failure.getSuppressed().length);
        assertTrue(failure.getSuppressed()[0].getMessage().contains("cleanup deadline"));

        IllegalStateException workerFailure = new IllegalStateException("injected worker SQL failure");
        AssertionError activeFailure = new AssertionError("injected active connection leak");
        IllegalStateException observed = assertThrows(IllegalStateException.class,
                () -> IntegrationAssertions.runWithCleanup(
                        () -> { throw workerFailure; }, () -> { throw activeFailure; }));
        org.junit.jupiter.api.Assertions.assertSame(workerFailure, observed);
        assertEquals(1, observed.getSuppressed().length);
        org.junit.jupiter.api.Assertions.assertSame(activeFailure, observed.getSuppressed()[0]);
    }

    @Test
    void executorCleanupFailureIsReportedAfterSuccessfulWorker() throws Exception {
        AssertionError failure = assertThrows(AssertionError.class,
                () -> TomcatJdbcOpenGaussIntegrationTest.runConcurrentWorkers(
                        Collections.<Callable<Integer>>singletonList(() -> 0),
                        2L, TimeUnit.SECONDS, new NonTerminatingExecutor(), 1L, TimeUnit.MILLISECONDS));
        assertTrue(failure.getMessage().contains("cleanup deadline"));
        assertEquals(0, failure.getSuppressed().length);
        AssertionError activeFailure = new AssertionError("injected active connection leak");
        AssertionError observed = assertThrows(AssertionError.class,
                () -> IntegrationAssertions.runWithCleanup(() -> { }, () -> { throw activeFailure; }));
        org.junit.jupiter.api.Assertions.assertSame(activeFailure, observed);
    }

    /** Runs tasks inline so the shutdown failure is deterministic and creates no leaked thread. */
    private static final class NonTerminatingExecutor extends java.util.concurrent.AbstractExecutorService {
        private boolean shutdown;
        @Override public void execute(Runnable command) { command.run(); }
        @Override public void shutdown() { shutdown = true; }
        @Override public java.util.List<Runnable> shutdownNow() {
            shutdown = true;
            return Collections.emptyList();
        }
        @Override public boolean isShutdown() { return shutdown; }
        @Override public boolean isTerminated() { return false; }
        @Override public boolean awaitTermination(long timeout, TimeUnit unit) { return false; }
    }

    private static Connection withoutCommit(Connection delegate, AtomicInteger commits) {
        return (Connection) Proxy.newProxyInstance(Connection.class.getClassLoader(),
                new Class<?>[] {Connection.class}, (proxy, method, arguments) -> {
                    if ("commit".equals(method.getName())) {
                        commits.incrementAndGet();
                        return null; // Fault injection: accept the call but leave the transaction uncommitted.
                    }
                    try {
                        return method.invoke(delegate, arguments);
                    } catch (InvocationTargetException exception) {
                        throw exception.getCause();
                    }
                });
    }

    private static final class Fixture implements AutoCloseable {
        private final Connection writer;
        private final Connection observer;

        private Fixture() throws Exception {
            String url = "jdbc:h2:mem:review_" + UUID.randomUUID().toString().replace("-", "");
            writer = DriverManager.getConnection(url);
            observer = DriverManager.getConnection(url);
            try (Statement statement = writer.createStatement()) {
                statement.execute("CREATE TABLE review_test (id BIGINT PRIMARY KEY, "
                        + "worker_no INT NOT NULL, content VARCHAR(128) NOT NULL)");
            }
        }

        private int visibleRows() throws Exception {
            try (Statement statement = observer.createStatement();
                 ResultSet rows = statement.executeQuery("SELECT COUNT(*) FROM review_test")) {
                assertTrue(rows.next());
                return rows.getInt(1);
            }
        }

        @Override
        public void close() throws Exception {
            try {
                writer.close();
            } finally {
                observer.close();
            }
        }
    }
}
