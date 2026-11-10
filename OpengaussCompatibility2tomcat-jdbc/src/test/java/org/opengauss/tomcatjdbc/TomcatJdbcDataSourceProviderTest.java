package org.opengauss.tomcatjdbc;

import org.apache.tomcat.jdbc.pool.DataSource;
import org.apache.tomcat.jdbc.pool.PoolConfiguration;
import org.junit.jupiter.api.Test;

import java.util.HashMap;
import java.util.Map;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

class TomcatJdbcDataSourceProviderTest {
    @Test
    void rejectsMissingPasswordBeforeOpeningPool() {
        assertThrows(IllegalArgumentException.class,
                () -> TomcatJdbcDataSourceProvider.create(new HashMap<String, String>()));
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_PASSWORD", "");
        assertThrows(IllegalArgumentException.class,
                () -> TomcatJdbcDataSourceProvider.create(environment));
    }

    @Test
    void preservesPasswordWhitespaceWithoutOpeningAConnection() {
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_PASSWORD", " test-only-password ");
        DataSource dataSource = TomcatJdbcDataSourceProvider.create(environment);
        try {
            assertEquals(" test-only-password ", dataSource.getPoolProperties().getPassword());
        } finally {
            dataSource.close(true);
        }
    }

    @Test
    void mapsEnvironmentToTomcatSpecificPoolProperties() {
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_URL", "jdbc:mysql://db.example:3308/sample");
        environment.put("OPENGAUSS_MYSQL_USERNAME", "sample_user");
        environment.put("OPENGAUSS_MYSQL_PASSWORD", "not-a-real-password");
        environment.put("TOMCAT_JDBC_INITIAL_SIZE", "2");
        environment.put("TOMCAT_JDBC_MIN_IDLE", "2");
        environment.put("TOMCAT_JDBC_MAX_IDLE", "5");
        environment.put("TOMCAT_JDBC_MAX_ACTIVE", "7");
        environment.put("TOMCAT_JDBC_MAX_WAIT_MS", "900");
        environment.put("TOMCAT_JDBC_MAX_AGE_MS", "120000");

        DataSource dataSource = TomcatJdbcDataSourceProvider.create(environment);
        try {
            PoolConfiguration properties = dataSource.getPoolProperties();
            assertEquals("com.mysql.cj.jdbc.Driver", properties.getDriverClassName());
            assertEquals("jdbc:mysql://db.example:3308/sample?connectTimeout=3000&socketTimeout=30000", properties.getUrl());
            assertEquals("sample_user", properties.getUsername());
            assertEquals(2, properties.getInitialSize());
            assertEquals(2, properties.getMinIdle());
            assertEquals(5, properties.getMaxIdle());
            assertEquals(7, properties.getMaxActive());
            assertEquals(900L, properties.getMaxWait());
            assertEquals(120000L, properties.getMaxAge());
            assertEquals("SELECT 1", properties.getValidationQuery());
            assertTrue(properties.isTestOnBorrow());
            assertTrue(properties.isTestWhileIdle());
            assertTrue(properties.getJdbcInterceptors().contains("ConnectionState"));
            assertTrue(properties.getJdbcInterceptors().contains("StatementFinalizer"));
        } finally {
            dataSource.close(true);
        }
    }

    @Test
    void rejectsInvalidNumericPoolConfiguration() {
        Map<String, String> environment = new HashMap<String, String>();
        environment.put("OPENGAUSS_MYSQL_PASSWORD", "not-a-real-password");
        environment.put("TOMCAT_JDBC_MAX_ACTIVE", "zero");

        assertThrows(IllegalArgumentException.class,
                () -> TomcatJdbcDataSourceProvider.create(environment));
    }

    @Test
    void providesFiniteNetworkDefaultsAndPreservesExplicitBusinessTimeouts() {
        assertTrue(TomcatJdbcDataSourceProvider.DEFAULT_URL.contains("connectTimeout=3000&socketTimeout=30000"));
        assertEquals("jdbc:mysql://localhost/test?connectTimeout=3000&socketTimeout=30000",
                TomcatJdbcDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test"));
        assertEquals("jdbc:mysql://localhost/test?socketTimeout=90000&connectTimeout=10000",
                TomcatJdbcDataSourceProvider.withNetworkTimeouts(
                        "jdbc:mysql://localhost/test?socketTimeout=90000&connectTimeout=10000"));
        assertEquals("jdbc:mysql://localhost/test?connectTimeout=5000&socketTimeout=30000",
                TomcatJdbcDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?connectTimeout=5000"));
    }

    @Test
    void rejectsUnboundedMalformedAndDuplicateNetworkTimeouts() {
        for (String query : new String[] {"connectTimeout=0", "socketTimeout=-1",
                "socketTimeout=abc", "connectTimeout=", "socketTimeout",
                "connectTimeout=100&connectTimeout=200", "SocketTimeout=100",
                "connectTimeout=2147483648"}) {
            assertThrows(IllegalArgumentException.class,
                    () -> TomcatJdbcDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?" + query),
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
                    () -> TomcatJdbcDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?" + query),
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
                    () -> TomcatJdbcDataSourceProvider.withNetworkTimeouts(url), url);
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
                    () -> TomcatJdbcDataSourceProvider.withNetworkTimeouts("jdbc:mysql://localhost/test?" + query),
                    query);
        }
    }

    @Test
    void acceptedEncodedParametersHaveTheSameEffectiveTimeoutsInConnectorJ() {
        for (String base : new String[] {"jdbc:mysql://localhost:3308/test",
                "jdbc:mysql://127.0.0.1/test", "jdbc:mysql://[::1]:3308/test"}) {
            String bounded = TomcatJdbcDataSourceProvider.withNetworkTimeouts(
                    base + "?connect%54imeout=%35%30%30&%73ocketTimeout=750&serverTimezone=UTC");
            com.mysql.cj.conf.ConnectionUrl parsed =
                    com.mysql.cj.conf.ConnectionUrl.getConnectionUrlInstance(bounded, null);
            assertEquals(1, parsed.hostsCount());
            assertEquals("500", parsed.getMainHost().getHostProperties().get("connectTimeout"));
            assertEquals("750", parsed.getMainHost().getHostProperties().get("socketTimeout"));
            String defaults = TomcatJdbcDataSourceProvider.withNetworkTimeouts(base);
            com.mysql.cj.conf.HostInfo host =
                    com.mysql.cj.conf.ConnectionUrl.getConnectionUrlInstance(defaults, null).getMainHost();
            assertEquals("3000", host.getHostProperties().get("connectTimeout"));
            assertEquals("30000", host.getHostProperties().get("socketTimeout"));
        }
    }
}
