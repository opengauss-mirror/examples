package org.opengauss.tomcatjdbc;

import org.apache.tomcat.jdbc.pool.DataSource;

import java.util.Map;

/** Creates a Tomcat JDBC Pool configured for the openGauss Dolphin MySQL endpoint. */
public final class TomcatJdbcDataSourceProvider {
    static final String DEFAULT_URL = "jdbc:mysql://127.0.0.1:3308/tomcat_jdbc_test"
            + "?useSSL=false&allowPublicKeyRetrieval=true&serverTimezone=UTC"
            + "&characterEncoding=UTF-8&useServerPrepStmts=true&cachePrepStmts=true"
            + "&connectTimeout=3000&socketTimeout=30000";

    private TomcatJdbcDataSourceProvider() {
    }

    public static DataSource fromEnvironment() {
        return create(System.getenv());
    }

    static DataSource create(Map<String, String> environment) {
        String password = environment.get("OPENGAUSS_MYSQL_PASSWORD");
        if (password == null || password.isEmpty()) {
            throw new IllegalArgumentException(
                    "Environment variable OPENGAUSS_MYSQL_PASSWORD must be set");
        }

        int initialSize = integer(environment, "TOMCAT_JDBC_INITIAL_SIZE", 1);
        int minIdle = integer(environment, "TOMCAT_JDBC_MIN_IDLE", 1);
        int maxIdle = integer(environment, "TOMCAT_JDBC_MAX_IDLE", 4);
        int maxActive = integer(environment, "TOMCAT_JDBC_MAX_ACTIVE", 8);
        int maxWait = integer(environment, "TOMCAT_JDBC_MAX_WAIT_MS", 3000);
        long maxAge = longValue(environment, "TOMCAT_JDBC_MAX_AGE_MS", 540000L);
        validatePoolSizes(initialSize, minIdle, maxIdle, maxActive, maxWait);
        if (maxAge <= 0) {
            throw new IllegalArgumentException("TOMCAT_JDBC_MAX_AGE_MS must be positive");
        }

        DataSource dataSource = new DataSource();
        dataSource.setName("openGaussDolphinTomcatJdbcPool"); // 用于区分连接池的名称。
        dataSource.setDriverClassName("com.mysql.cj.jdbc.Driver"); // MySQL Connector/J 驱动。
        // URL 指向 Dolphin 端口，路径部分是目标 B 库中的 schema。
        dataSource.setUrl(withNetworkTimeouts(value(environment, "OPENGAUSS_MYSQL_URL", DEFAULT_URL)));
        dataSource.setUsername(value(
                environment, "OPENGAUSS_MYSQL_USERNAME", "tomcat_jdbc_test"));
        dataSource.setPassword(password);

        dataSource.setInitialSize(initialSize); // 启动时创建的物理连接数，默认 1。
        dataSource.setMinIdle(minIdle); // 最小空闲连接数，默认 1。
        dataSource.setMaxIdle(maxIdle); // 最大空闲连接数，默认 4。
        dataSource.setMaxActive(maxActive); // 同时借出的连接上限，默认 8。
        dataSource.setMaxWait(maxWait); // 池满时最长等待时间，默认 3000 毫秒。
        dataSource.setMaxAge(maxAge); // 物理连接最大年龄，默认 540000 毫秒。
        dataSource.setValidationQuery("SELECT 1"); // 有效性探测 SQL。
        dataSource.setValidationQueryTimeout(3); // 探测查询超时，单位为秒。
        dataSource.setValidationInterval(30000); // 校验间隔，单位为毫秒。
        dataSource.setTestOnBorrow(true); // 借出前校验，受 validationInterval 限制。
        dataSource.setTestOnReturn(false); // 不在每次归还时校验。
        dataSource.setTestWhileIdle(true); // 后台检查空闲连接。
        dataSource.setTimeBetweenEvictionRunsMillis(60000); // 后台检查周期，单位为毫秒。
        dataSource.setMinEvictableIdleTimeMillis(300000); // 空闲回收阈值，单位为毫秒。
        dataSource.setRemoveAbandoned(false); // 不按借用时长回收正常长事务。
        // ConnectionState 缓存连接状态；StatementFinalizer 关闭归还时遗留的语句。
        // 事务代码仍须显式恢复 autoCommit，不能把状态缓存当作自动事务清理。
        dataSource.setJdbcInterceptors(
                "org.apache.tomcat.jdbc.pool.interceptor.ConnectionState;"
                        + "org.apache.tomcat.jdbc.pool.interceptor.StatementFinalizer");
        return dataSource;
    }

    private static void validatePoolSizes(
            int initialSize, int minIdle, int maxIdle, int maxActive, int maxWait) {
        if (initialSize < 0 || minIdle < 0 || maxIdle < 0 || maxActive <= 0 || maxWait <= 0) {
            throw new IllegalArgumentException("Pool sizes must be non-negative and limits positive");
        }
        if (minIdle > maxIdle || maxIdle > maxActive || initialSize > maxActive) {
            throw new IllegalArgumentException(
                    "Expected minIdle <= maxIdle <= maxActive and initialSize <= maxActive");
        }
    }

    static String withNetworkTimeouts(String url) {
        if (url == null) {
            throw new IllegalArgumentException("MySQL JDBC URL is required");
        }
        int queryStart = url.indexOf('?');
        String base = queryStart < 0 ? url : url.substring(0, queryStart);
        // This example supports one ordinary TCP endpoint, not host-property or failover syntax.
        if (!base.matches("jdbc:mysql://(?:[A-Za-z0-9_.-]+|\\[[0-9A-Fa-f:]+\\])"
                + "(?::[0-9]{1,5})?/[A-Za-z0-9_]+")) {
            throw new IllegalArgumentException("Expected jdbc:mysql://host[:port]/schema (one TCP endpoint)");
        }
        java.util.Set<String> supported = new java.util.HashSet<String>(java.util.Arrays.asList(
                "useSSL", "sslMode", "allowPublicKeyRetrieval", "serverTimezone", "characterEncoding",
                "useServerPrepStmts", "cachePrepStmts", "connectTimeout", "socketTimeout"));
        java.util.Set<String> names = new java.util.HashSet<String>();
        java.util.Map<String, String> timeouts = new java.util.HashMap<String, String>();
        if (queryStart >= 0) {
            for (String parameter : url.substring(queryStart + 1).split("&", -1)) {
                if (parameter.isEmpty()) {
                    continue;
                }
                String[] pair = parameter.split("=", 2);
                String name = decodeUrlPart(pair[0]);
                if (!supported.contains(name) || pair.length != 2) {
                    throw new IllegalArgumentException("Unsupported JDBC URL parameter: " + name);
                }
                if (!names.add(name)) {
                    throw new IllegalArgumentException("Duplicate JDBC URL parameter: " + name);
                }
                String value = decodeUrlPart(pair[1]);
                if ("connectTimeout".equals(name) || "socketTimeout".equals(name)) {
                    positiveTimeout(value);
                    timeouts.put(name, value);
                }
            }
        }
        String bounded = url;
        for (String name : new String[] {"connectTimeout", "socketTimeout"}) {
            if (!timeouts.containsKey(name)) {
                String value = "connectTimeout".equals(name) ? "3000" : "30000";
                bounded += (bounded.contains("?")
                        ? (bounded.endsWith("?") || bounded.endsWith("&") ? "" : "&") : "?")
                        + name + "=" + value;
                timeouts.put(name, value);
            }
        }
        // Verify the driver's effective properties, rather than only our view of the query string.
        com.mysql.cj.conf.ConnectionUrl parsed =
                com.mysql.cj.conf.ConnectionUrl.getConnectionUrlInstance(bounded, null);
        if (parsed.hostsCount() != 1) {
            throw new IllegalArgumentException("Only one MySQL TCP endpoint is supported");
        }
        com.mysql.cj.conf.HostInfo host = parsed.getMainHost();
        if (host.getPort() < 1 || host.getPort() > 65535) {
            throw new IllegalArgumentException("MySQL TCP port must be between 1 and 65535");
        }
        for (String name : timeouts.keySet()) {
            if (positiveTimeout(host.getHostProperties().get(name)) != positiveTimeout(timeouts.get(name))) {
                throw new IllegalArgumentException("Driver network timeout differs from validated value: " + name);
            }
        }
        return bounded;
    }

    private static String decodeUrlPart(String text) {
        try {
            return java.net.URLDecoder.decode(text, "UTF-8");
        } catch (java.io.UnsupportedEncodingException exception) {
            throw new IllegalStateException("UTF-8 is unavailable", exception);
        } catch (IllegalArgumentException exception) {
            throw new IllegalArgumentException("Malformed JDBC URL encoding", exception);
        }
    }

    private static int positiveTimeout(String value) {
        if (value == null || !value.matches("[0-9]+")) {
            throw new IllegalArgumentException("Network timeouts must be positive integer milliseconds");
        }
        try {
            int milliseconds = Integer.parseInt(value);
            if (milliseconds > 0) {
                return milliseconds;
            }
        } catch (NumberFormatException exception) {
            throw new IllegalArgumentException("Network timeout exceeds the integer range", exception);
        }
        throw new IllegalArgumentException("Network timeouts must be positive integer milliseconds");
    }

    private static String value(Map<String, String> environment, String name, String fallback) {
        String configured = environment.get(name);
        return configured == null || configured.trim().isEmpty() ? fallback : configured.trim();
    }

    private static int integer(Map<String, String> environment, String name, int fallback) {
        String configured = value(environment, name, Integer.toString(fallback));
        try {
            return Integer.parseInt(configured);
        } catch (NumberFormatException exception) {
            throw new IllegalArgumentException(name + " must be an integer", exception);
        }
    }

    private static long longValue(Map<String, String> environment, String name, long fallback) {
        String configured = value(environment, name, Long.toString(fallback));
        try {
            return Long.parseLong(configured);
        } catch (NumberFormatException exception) {
            throw new IllegalArgumentException(name + " must be an integer", exception);
        }
    }
}
