# openGauss B 模式适配 Tomcat JDBC Pool 示例

本工程验证 Apache Tomcat JDBC Pool 通过 MySQL Connector/J 和 Dolphin MySQL 协议访问 openGauss B 兼容数据库。连接池作为独立依赖使用，不要求安装 Tomcat 服务器。工程不保存数据库密码，连接参数通过环境变量提供。

## 功能与验证结果

自定义 URL 仅接受单个普通 TCP 端点，按 UTF-8 解码参数后检查重复项和正整数超时，并核对 Connector/J 最终生效的属性；不支持主机属性块、多主机、配置预设或属性转换器。

2026-11-11，在 openEuler 20.03 LTS-SP4 x86_64、openGauss 7.0.0-LTS 企业版（build 2397a86f）、Dolphin 5.3 环境完成基线验证。61 项自动化测试全部通过，其中 12 项连接真实数据库。从指南提取 POM 和两个 Java 文件建立的独立工程编译通过，端到端示例 7/7 通过。

集成测试切换事务模式失败时同样进入清理；撤权、并发线程收尾及连接归还检查失败时保留原始错误并附加清理错误。教程示例和集成测试均在尝试建表前登记清理责任，使用 DROP TABLE IF EXISTS 清理可能已创建的随机表。

测试环境和运行日志见本工程的 `doc/自测报告.md`。

## 测试基线与参考资料

### 兼容性验证矩阵

| 状态 | openEuler | openGauss | Dolphin | Tomcat JDBC Pool | MySQL Connector/J | JDK / Maven | 验证结论 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 20.03 基线验证 | 20.03 LTS-SP4（x86_64） | 7.0.0-LTS 企业版（build 2397a86f） | 5.3 | 10.1.59 | 8.0.33 | OpenJDK 17.0.10 / Maven 3.8.1 | 2026-11-11 自动化测试 61/61、指南示例 7/7 通过 |

早期历史验证记录与数据库停启恢复专项记录保存在 `doc/自测报告.md`。

Tomcat 10.1.x 要求 Java 11 及以上；如必须使用 Java 8，应选择 Tomcat 9.0.x 并重新执行全部测试。

### 参考资料

- [开源实习任务 #48：openGauss B 库 B 协议适配连接池 tomcat-jdbc](https://gitcode.com/opengauss/opensource-intership/issues/48)
- [MySQL 协议兼容配置](https://gitcode.com/opengauss/docs/blob/master/docs/zh/mysql_compatibility_developer_guide/mysql_protocol_compatibility_config.md)
- [MyBatis 开发参考](https://gitcode.com/opengauss/docs/blob/master/docs/zh/mysql_compatibility_developer_guide/mybatis_development.md)
- [HikariCP 连接池开发参考](https://gitcode.com/opengauss/docs/blob/master/docs/zh/mysql_compatibility_developer_guide/hikaricp_development.md)
- [Apache Tomcat 10.1 JDBC Pool](https://tomcat.apache.org/tomcat-10.1-doc/jdbc-pool.html)
- [Apache Tomcat 版本与 Java 要求](https://tomcat.apache.org/whichversion.html)
- [MySQL Connector/J Developer Guide](https://dev.mysql.com/doc/connector-j/en/)

## 服务端准备

按 openGauss 文档启用 Dolphin MySQL 协议，创建 B 兼容数据库 `tomcat_jdbc_test`、同名 schema 和用户，并通过 `set_native_password` 设置 MySQL 协议密码。示例默认端口为 `3308`，不得与 openGauss 原生协议端口相同。

## 运行

在包含本工程的 examples 仓库中，先进入项目目录，再使用安全验证入口。脚本隐藏密码输入，依次运行 JUnit 断言测试和真实示例入口：

```powershell
Set-Location .\OpengaussCompatibility2tomcat-jdbc
powershell -ExecutionPolicy Bypass -File .\run-integration-tests.ps1
```

数据库位于虚拟机时可指定连接参数；例如复用已有验证库：

```powershell
powershell -ExecutionPolicy Bypass -File .\run-integration-tests.ps1 `
  -DatabaseHost 192.168.84.131 `
  -DatabasePort 13308 `
  -DatabaseName druid_test `
  -DatabaseUser druid_test
```

也可手工配置环境变量后执行：

```powershell
$env:OPENGAUSS_MYSQL_URL="jdbc:mysql://127.0.0.1:3308/tomcat_jdbc_test?useSSL=false&allowPublicKeyRetrieval=true&serverTimezone=UTC&characterEncoding=UTF-8&useServerPrepStmts=true&cachePrepStmts=true&connectTimeout=3000&socketTimeout=30000"
$env:OPENGAUSS_MYSQL_USERNAME="tomcat_jdbc_test"
$env:OPENGAUSS_MYSQL_PASSWORD="请替换为实际密码"
mvn clean test
mvn exec:java
Remove-Item Env:OPENGAUSS_MYSQL_PASSWORD
```

手动执行 `mvn clean test` 时，若未设置 `OPENGAUSS_MYSQL_PASSWORD`，12 项真实数据库集成测试会跳过，10 项配置测试、6 项断言与并发回归和 33 项实际连接池/入口回归仍会执行。完整验证请使用上面的脚本入口并提供密码。

### 数据库重启恢复验证

`-RestartRecovery` 单独验证数据库停启后的连接恢复。运行下面的命令后，按提示在数据库所在虚拟机中停止并启动 openGauss。程序会检查原连接是否失效，以及连接池能否取得新连接并执行 `SELECT 1`。

```powershell
powershell -ExecutionPolicy Bypass -File .\run-integration-tests.ps1 `
  -DatabaseHost "<database-host>" `
  -DatabaseName tomcat_jdbc_test `
  -DatabaseUser tomcat_jdbc_test `
  -RestartRecovery
```

该模式需要人工按提示完成两次确认。全部检查通过后，程序输出 `[PASS] Tomcat JDBC Pool database restart recovery completed.`。

### 自定义 JDBC URL

支持 `jdbc:mysql://host[:port]/schema`，IPv6 地址用方括号，schema 使用字母、数字或下划线。查询参数限于 `useSSL`、`sslMode`、`allowPublicKeyRetrieval`、`serverTimezone`、`characterEncoding`、`useServerPrepStmts`、`cachePrepStmts`、`connectTimeout`、`socketTimeout`。参数名区分大小写，解码后不得重复，两个超时均须为正整数。其他格式或参数会在建池前明确拒绝；用户和密码由独立环境变量提供。

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGAUSS_MYSQL_URL` | `jdbc:mysql://127.0.0.1:3308/tomcat_jdbc_test?...` | Dolphin MySQL 协议 JDBC URL |
| `OPENGAUSS_MYSQL_USERNAME` | `tomcat_jdbc_test` | 数据库用户 |
| `OPENGAUSS_MYSQL_PASSWORD` | 无 | 必填，不写入代码或配置文件 |
| `TOMCAT_JDBC_INITIAL_SIZE` | `1` | 初始连接数 |
| `TOMCAT_JDBC_MIN_IDLE` | `1` | 最小空闲连接数 |
| `TOMCAT_JDBC_MAX_IDLE` | `4` | 最大空闲连接数 |
| `TOMCAT_JDBC_MAX_ACTIVE` | `8` | 最大活动连接数 |
| `TOMCAT_JDBC_MAX_WAIT_MS` | `3000` | 池满时获取连接最长等待时间（毫秒） |
| `TOMCAT_JDBC_MAX_AGE_MS` | `540000` | 物理连接最大年龄（毫秒），应小于服务端会话超时 |

默认启用 `SELECT 1`、`testOnBorrow`、`testWhileIdle`、`ConnectionState` 和 `StatementFinalizer`。`ConnectionState` 缓存 autoCommit 等连接状态，事务代码在归还前显式恢复 autoCommit；`StatementFinalizer` 在归还连接时关闭遗留语句。`removeAbandoned` 默认关闭。

## 验证范围

- Tomcat JDBC Pool 参数加载、密码缺失/空值保护、密码前后空格保留及非法数值保护；
- MySQL 协议握手、native password 认证、`Connection.isValid`、服务器版本；
- 事务隔离级别读取，以及 SQL 异常后同一连接继续执行查询；
- PreparedStatement、Batch、CRUD；
- DDL 建表、建索引、增列及元数据查询；
- 聚合、分组、HAVING、DISTINCT 和子查询；
- 事务提交、完整回滚及 SAVEPOINT 部分回滚；
- `maxActive` 上限、`maxWait` 超时，以及释放连接后的恢复和 SQL 执行；
- 4 个工作线程执行 12 个事务任务，每次借用连接均执行完整 CRUD 事务；
- 无效密码拒绝；
- 连接借出、归还和池内活动/空闲指标；
- 通过缩短 maxAge 和 session_timeout 验证连接年龄轮换及超时失效后的新连接恢复；
- 对本次随机测试表执行 GRANT/REVOKE，并查询权限视图确认变化；
- 人工停止和启动数据库后的旧连接失效与新连接恢复（独立交互入口）。

每次测试创建名称形如 `tomcat_jdbc_test_<随机标识>` 的独立表；演示程序也使用带随机标识的独立表。两者都只清理本次创建的对象，避免覆盖已有业务表。

连接超时用例使用秒级参数加速验证；数据库停启恢复另用上述交互入口测试。完整运行日志与历史验证记录保存在 `doc/自测报告.md`。
