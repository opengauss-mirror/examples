package org.opengauss.druid;

import com.alibaba.druid.pool.DruidDataSource;

import java.util.Map;

/** Creates a Druid pool configured for the openGauss Dolphin MySQL endpoint. */
public final class DruidDataSourceProvider {
    static final String DEFAULT_URL = "jdbc:mysql://127.0.0.1:3308/druid_test"
            + "?useSSL=false&allowPublicKeyRetrieval=true&serverTimezone=UTC"
            + "&characterEncoding=UTF-8&useServerPrepStmts=true&cachePrepStmts=true"
            + "&connectTimeout=3000&socketTimeout=30000";

    private DruidDataSourceProvider() {
    }

    public static DruidDataSource fromEnvironment() {
        return create(System.getenv());
    }

    static DruidDataSource create(Map<String, String> environment) {
        // 原样读取运行时输入的 MySQL native 密码。
        String password = environment.get("OPENGAUSS_MYSQL_PASSWORD");
        if (password == null || password.isEmpty()) {
            throw new IllegalArgumentException(
                    "Environment variable OPENGAUSS_MYSQL_PASSWORD must be set");
        }

        int initialSize = integer(environment, "DRUID_INITIAL_SIZE", 1);
        int minIdle = integer(environment, "DRUID_MIN_IDLE", 1);
        int maxActive = integer(environment, "DRUID_MAX_ACTIVE", 8);
        long maxWait = longValue(environment, "DRUID_MAX_WAIT_MS", 3000L);
        validatePoolConfiguration(initialSize, minIdle, maxActive, maxWait);

        DruidDataSource dataSource = new DruidDataSource();
        dataSource.setName("openGaussDolphinDruidPool"); // 用于区分连接池的名称。
        dataSource.setDriverClassName("com.mysql.cj.jdbc.Driver"); // MySQL Connector/J 驱动。
        // URL 指向 Dolphin 端口，路径部分是目标 B 库中的 schema。
        dataSource.setUrl(withNetworkTimeouts(value(environment, "OPENGAUSS_MYSQL_URL", DEFAULT_URL)));
        dataSource.setUsername(value(environment, "OPENGAUSS_MYSQL_USERNAME", "druid_test"));
        dataSource.setPassword(password);

        // 启动时创建的物理连接数，默认 1。
        dataSource.setInitialSize(initialSize);
        // 最小空闲连接数，默认 1。
        dataSource.setMinIdle(minIdle);
        // 同时借出的连接上限，默认 8。
        dataSource.setMaxActive(maxActive);
        // 池满时最长等待时间，默认 3000 毫秒。
        dataSource.setMaxWait(maxWait);
        // 连接有效性探测 SQL。
        dataSource.setValidationQuery("SELECT 1");
        // 探测查询超时，单位为秒。
        dataSource.setValidationQueryTimeout(3);
        // 不在每次借出时执行探测，由下面的空闲校验判断是否需要检查。
        dataSource.setTestOnBorrow(false);
        // 不在每次归还时执行探测。
        dataSource.setTestOnReturn(false);
        // 借出时按空闲时长进行条件校验。
        dataSource.setTestWhileIdle(true);
        // 后台回收周期，也是本例借出时空闲校验的阈值，单位为毫秒。
        dataSource.setTimeBetweenEvictionRunsMillis(60000L);
        // 空闲连接回收阈值，单位为毫秒。
        dataSource.setMinEvictableIdleTimeMillis(300000L);
        // 对保留的空闲连接进行保活。
        dataSource.setKeepAlive(true);
        // 保活间隔为 120000 毫秒，应小于服务端的空闲超时。
        dataSource.setKeepAliveBetweenTimeMillis(120000L);
        // 在每条物理连接上缓存预编译语句。
        dataSource.setPoolPreparedStatements(true);
        // 每条物理连接最多缓存 20 个预编译语句。
        dataSource.setMaxPoolPreparedStatementPerConnectionSize(20);
        // 不按借用时长回收正常长事务，业务通过 try-with-resources 归还连接。
        dataSource.setRemoveAbandoned(false);
        return dataSource;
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
        String value = environment.get(name);
        return value == null || value.trim().isEmpty() ? fallback : value.trim();
    }

    private static int integer(Map<String, String> environment, String name, int fallback) {
        try {
            return Integer.parseInt(value(environment, name, Integer.toString(fallback)));
        } catch (NumberFormatException exception) {
            throw new IllegalArgumentException(name + " must be an integer", exception);
        }
    }

    private static long longValue(Map<String, String> environment, String name, long fallback) {
        try {
            return Long.parseLong(value(environment, name, Long.toString(fallback)));
        } catch (NumberFormatException exception) {
            throw new IllegalArgumentException(name + " must be an integer", exception);
        }
    }

    private static void validatePoolConfiguration(
            int initialSize, int minIdle, int maxActive, long maxWait) {
        if (initialSize < 0 || minIdle < 0 || maxActive <= 0 || maxWait <= 0) {
            throw new IllegalArgumentException(
                    "initialSize and minIdle must be non-negative; maxActive and maxWait positive");
        }
        if (initialSize > maxActive || minIdle > maxActive) {
            throw new IllegalArgumentException(
                    "initialSize and minIdle must not exceed maxActive");
        }
    }
}
