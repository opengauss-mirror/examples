package org.opengauss.druid;

import com.alibaba.druid.pool.DruidDataSource;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;

import java.util.HashMap;
import java.util.Map;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNotEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

class DruidDataSourceProviderTest {
    @BeforeAll
    static void silenceDruidInternalLogs() {
        java.util.logging.Logger.getLogger("com.alibaba.druid")
                .setLevel(java.util.logging.Level.OFF);
    }

    @Test
    void refusesToEmbedOrDefaultDatabasePassword() {
        assertThrows(IllegalArgumentException.class,
                () -> DruidDataSourceProvider.create(new HashMap<String, String>()));
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_PASSWORD", "");
        assertThrows(IllegalArgumentException.class,
                () -> DruidDataSourceProvider.create(environment));
    }

    @Test
    void preservesPasswordWhitespaceWithoutOpeningAConnection() {
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_PASSWORD", " test-only-password ");
        try (DruidDataSource dataSource = DruidDataSourceProvider.create(environment)) {
            assertEquals(" test-only-password ", dataSource.getPassword());
        }
    }

    @Test
    void createsExpectedDruidConfigurationWithoutOpeningAConnection() {
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_PASSWORD", "test-only-password");
        environment.put("OPENGAUSS_MYSQL_URL", "jdbc:mysql://db.example:3308/druid_test");
        environment.put("OPENGAUSS_MYSQL_USERNAME", "druid_user");
        environment.put("DRUID_MAX_ACTIVE", "6");
        environment.put("DRUID_MAX_WAIT_MS", "2500");

        try (DruidDataSource dataSource = DruidDataSourceProvider.create(environment)) {
            assertEquals("com.mysql.cj.jdbc.Driver", dataSource.getDriverClassName());
            assertEquals("jdbc:mysql://db.example:3308/druid_test?connectTimeout=3000&socketTimeout=30000", dataSource.getUrl());
            assertEquals("druid_user", dataSource.getUsername());
            assertEquals(6, dataSource.getMaxActive());
            assertEquals(2500L, dataSource.getMaxWait());
            assertEquals("SELECT 1", dataSource.getValidationQuery());
            assertTrue(dataSource.isTestWhileIdle());
            assertFalse(dataSource.isTestOnBorrow());
            assertTrue(dataSource.isKeepAlive());
            assertEquals(120000L, dataSource.getKeepAliveBetweenTimeMillis());
            assertTrue(dataSource.isPoolPreparedStatements());
        }

        String first = DruidOpenGaussIntegrationTest.newTestTableName();
        String second = DruidOpenGaussIntegrationTest.newTestTableName();

        assertNotEquals(first, second);
        assertTrue(first.matches("druid_compat_test_[a-f0-9]{32}"));
        assertTrue(second.matches("druid_compat_test_[a-f0-9]{32}"));
    }

    @Test
    void rejectsInvalidNumericPoolConfiguration() {
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_PASSWORD", "test-only-password");
        environment.put("DRUID_MAX_ACTIVE", "zero");

        assertThrows(IllegalArgumentException.class,
                () -> DruidDataSourceProvider.create(environment));

        environment.put("DRUID_MAX_ACTIVE", "2");
        environment.put("DRUID_MIN_IDLE", "3");
        assertThrows(IllegalArgumentException.class,
                () -> DruidDataSourceProvider.create(environment));
    }

    @Test
    void providesFiniteNetworkDefaultsAndPreservesExplicitBusinessTimeouts() {
        assertTrue(DruidDataSourceProvider.DEFAULT_URL.contains("connectTimeout=3000&socketTimeout=30000"));
        assertEquals("jdbc:mysql://localhost/test?connectTimeout=3000&socketTimeout=30000",
                DruidDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test"));
        assertEquals("jdbc:mysql://localhost/test?socketTimeout=90000&connectTimeout=10000",
                DruidDataSourceProvider.withNetworkTimeouts(
                        "jdbc:mysql://localhost/test?socketTimeout=90000&connectTimeout=10000"));
        assertEquals("jdbc:mysql://localhost/test?connectTimeout=5000&socketTimeout=30000",
                DruidDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?connectTimeout=5000"));
    }

    @Test
    void rejectsUnboundedMalformedAndDuplicateNetworkTimeouts() {
        for (String query : new String[] {"connectTimeout=0", "socketTimeout=-1",
                "socketTimeout=abc", "connectTimeout=", "socketTimeout",
                "connectTimeout=100&connectTimeout=200", "SocketTimeout=100",
                "connectTimeout=2147483648"}) {
            assertThrows(IllegalArgumentException.class,
                    () -> DruidDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?" + query),
                    query);
        }
    }

    @Test
    void rejectsEncodedTimeoutAliasesAndDuplicatesAfterDecoding() {
        for (String query : new String[] {
                "connectTimeout=500&socketTimeout=750&socket%54imeout=0",
                "connectTimeout=500&socketTimeout=500&%73ocketTimeout=0",
                "connectTimeout=500&connect%54imeout=0",
                "%63onnectTimeout=0", "socket%54imeout=%30",
                "socketTimeout=500&socket%54imeout=750",
                "socketTimeout=500&SocketTimeout=750", "socketTimeout=%2B500",
                "socketTimeout=%ZZ", "socketTimeout=500&%73ocketTimeout=750"}) {
            assertThrows(IllegalArgumentException.class,
                    () -> DruidDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?" + query),
                    query);
        }
    }

    @Test
    void rejectsHostPropertyOverridesAndMultiHostFormats() {
        for (String url : new String[] {
                "jdbc:mysql://address=(host=127.0.0.1)(port=3308)(socketTimeout=0)/test?connectTimeout=500&socketTimeout=500",
                "jdbc:mysql://(host=127.0.0.1,port=3308,socketTimeout=0)/test",
                "jdbc:mysql://localhost:3308,localhost:3309/test",
                "jdbc:mysql:loadbalance://localhost/test",
                "jdbc:mysql+srv://localhost/test",
                "jdbc:mysql://user:password@localhost/test",
                "jdbc:mysql://local%68ost/test", "jdbc:mysql://localhost:0/test",
                "jdbc:mysql://localhost:65536/test"}) {
            assertThrows(IllegalArgumentException.class,
                    () -> DruidDataSourceProvider.withNetworkTimeouts(url), url);
        }
    }

    @Test
    void rejectsAlternatePropertySourcesAndMalformedQueries() {
        for (String query : new String[] {
                "propertiesTransform=example.UncheckedTransform", "useConfigs=maxPerformance",
                "socketFactory=example.CustomSocketFactory", "%75seConfigs=maxPerformance",
                "profileSQL=true", "socketTimeout=500#ignored", "socketTimeout=500;socketTimeout=0",
                "characterEncoding=UTF-8&characterEncoding=ASCII"}) {
            assertThrows(IllegalArgumentException.class,
                    () -> DruidDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?" + query),
                    query);
        }
    }

    @Test
    void acceptedEncodedParametersHaveTheSameEffectiveTimeoutsInConnectorJ() {
        for (String base : new String[] {"jdbc:mysql://localhost:3308/test",
                "jdbc:mysql://127.0.0.1/test", "jdbc:mysql://[::1]:3308/test"}) {
            String bounded = DruidDataSourceProvider.withNetworkTimeouts(
                    base + "?connect%54imeout=%35%30%30&%73ocketTimeout=750&serverTimezone=UTC");
            com.mysql.cj.conf.ConnectionUrl parsed =
                    com.mysql.cj.conf.ConnectionUrl.getConnectionUrlInstance(bounded, null);
            assertEquals(1, parsed.hostsCount());
            assertEquals("500", parsed.getMainHost().getHostProperties().get("connectTimeout"));
            assertEquals("750", parsed.getMainHost().getHostProperties().get("socketTimeout"));
            String defaults = DruidDataSourceProvider.withNetworkTimeouts(base);
            com.mysql.cj.conf.HostInfo host =
                    com.mysql.cj.conf.ConnectionUrl.getConnectionUrlInstance(defaults, null).getMainHost();
            assertEquals("3000", host.getHostProperties().get("connectTimeout"));
            assertEquals("30000", host.getHostProperties().get("socketTimeout"));
        }
    }
}
