# openGauss B 模式适配 Druid 连接池示例

本工程验证 Druid 通过 MySQL Connector/J 和 Dolphin MySQL 协议访问 openGauss B 兼容数据库。工程不保存数据库密码，连接参数通过环境变量提供。

## 功能与验证结果

自定义 URL 仅接受单个普通 TCP 端点，按 UTF-8 解码参数后检查重复项和正整数超时，并核对 Connector/J 最终生效的属性；不支持主机属性块、多主机、配置预设或属性转换器。

2026-11-11，在 openEuler 20.03 LTS-SP4 x86_64、openGauss 7.0.0-LTS 企业版（build 2397a86f）、Dolphin 5.3 环境完成基线验证。61 项自动化测试全部通过，其中 12 项连接真实数据库。从指南提取 POM 和两个 Java 文件建立的独立工程编译通过，端到端示例 7/7 通过。

集成测试切换事务模式失败时同样进入清理；撤权、并发线程收尾及连接归还检查失败时保留原始错误并附加清理错误。教程示例和集成测试均在尝试建表前登记清理责任，使用 DROP TABLE IF EXISTS 清理可能已创建的随机表。

测试环境和运行日志见本工程的 `doc/自测报告.md`。

## 测试基线与参考资料

### 兼容性验证矩阵

| 状态 | openEuler | openGauss | Dolphin | Druid | MySQL Connector/J | 验证结论 |
| --- | --- | --- | --- | --- | --- | --- |
| 20.03 基线验证 | 20.03 LTS-SP4（x86_64） | 7.0.0-LTS 企业版（build 2397a86f） | 5.3 | 1.2.28 | 8.0.33 | 2026-11-11 自动化测试 61/61、指南示例 7/7 通过 |
| 历史完整版验证 | 24.03 LTS-SP4（x86_64） | 7.0.0-RC3 | 5.2 | 1.2.28 | 8.0.33 | 2026-09-21：JUnit 自动化测试 15/15、端到端流程 7/7 均通过；数据库重启恢复 4/4 通过 |
| 历史 Lite 验证 | 24.03 LTS-SP4（x86_64） | Lite 7.0.0 B025（build 2397a86f） | 5.3 | 1.2.28 | 8.0.33 | 2026-11-04 17:07 自动化测试 61/61、教程独立工程 7/7 通过 |
| 2026-10-23 历史 Lite 验证 | 24.03 LTS-SP4（x86_64） | Lite 7.0.0 B025（build 2397a86f） | 5.3 | 1.2.28 | 8.0.33 | 2026-10-23 自动化测试 39/39、教程空项目示例 7/7 通过 |
| 2026-10-14 历史 Lite 验证 | 24.03 LTS-SP4（x86_64） | Lite 7.0.0 B025（build 2397a86f） | 5.3 | 1.2.28 | 8.0.33 | 2026-10-14 自动化测试 20/20、教程空项目示例 7/7 通过 |
| 历史 Lite 验证 | 24.03 LTS-SP4（x86_64） | Lite 7.0.0 B025（build 2397a86f） | 5.3 | 1.2.28 | 8.0.33 | 2026-10-08：上一修订版 16/16、教程空项目端到端示例 7/7 通过；重启恢复 4/4 为 2026-09-22 的独立记录 |

示例要求 JDK 8 及以上、Maven 3.6 及以上；本次实际使用 OpenJDK 17.0.10 和 Maven 3.8.1。

### 参考资料

- [开源实习任务 #49：openGauss B 库 B 协议适配连接池 Druid](https://gitcode.com/opengauss/opensource-intership/issues/49)
- [MySQL 协议兼容配置](https://gitcode.com/opengauss/docs/blob/master/docs/zh/mysql_compatibility_developer_guide/mysql_protocol_compatibility_config.md)
- [MyBatis 开发参考](https://gitcode.com/opengauss/docs/blob/master/docs/zh/mysql_compatibility_developer_guide/mybatis_development.md)（用于对照 openGauss MySQL 兼容开发文档结构）
- [HikariCP 连接池开发参考](https://gitcode.com/opengauss/docs/blob/master/docs/zh/mysql_compatibility_developer_guide/hikaricp_development.md)（对照项目结构、参数说明、完整 CRUD/事务入口及运行输出）
- [Druid Wiki](https://github.com/alibaba/druid/wiki)
- [MySQL Connector/J Developer Guide](https://dev.mysql.com/doc/connector-j/en/)

## 服务端准备

> [!NOTE]
> 本工程已在包含 Dolphin 5.3 的 openGauss Lite 7.0.0 B025 x86_64 安装包完成验证。Lite 安装包会随构建号和架构变化，部署前应选择与系统架构匹配且实际包含 Dolphin 的安装包。

下面以 B 兼容数据库、schema 和用户均命名为 `druid_test`，Dolphin 端口为 `3308` 为例。请使用高强度密码替换 `<strong-password>`；Dolphin 端口不得与 openGauss 原生协议端口相同。

1. 使用 `gsql` 连接 `postgres` 数据库，创建 B 兼容数据库。

   ```sql
   CREATE DATABASE druid_test WITH DBCOMPATIBILITY 'B' ENCODING 'UTF8';
   ```

2. 进入目标数据库并创建 Dolphin 扩展和同名 schema。

   ```sql
   \c druid_test
   CREATE EXTENSION IF NOT EXISTS dolphin;
   CREATE SCHEMA IF NOT EXISTS druid_test;
   ```

3. 回到 `postgres` 数据库创建连接用户。不要在同名 schema 所在的 B 库中创建该用户。

   ```sql
   \c postgres
   CREATE USER druid_test WITH PASSWORD '<strong-password>';
   ```

4. 返回 B 库，设置 MySQL 协议原生密码、schema 所有者和对象权限。

   ```sql
   \c druid_test
   SELECT set_native_password('druid_test', '<strong-password>', '');
   ALTER SCHEMA druid_test OWNER TO druid_test;
   GRANT ALL ON ALL TABLES IN SCHEMA druid_test TO druid_test;
   GRANT ALL ON ALL SEQUENCES IN SCHEMA druid_test TO druid_test;
   ```

5. 开启 Dolphin MySQL 协议并设置端口。这两个参数在重启后生效。

   ```sql
   ALTER SYSTEM SET enable_dolphin_proto TO on;
   ALTER SYSTEM SET dolphin_server_port TO 3308;
   ```

6. 按客户端实际网段配置 `pg_hba.conf`，并确保 `listen_addresses` 和防火墙允许客户端访问。认证规则示例：

   ```text
   host all druid_test 192.168.84.0/24 sha256
   ```

   不建议在生产环境使用 `0.0.0.0/0` 放开全部地址。完成后重启 openGauss。

7. 重启后重新连接 `druid_test`，设置 Dolphin 默认数据库。该参数在 Dolphin 协议首次加载前尚未注册，因此不能放在首次重启之前设置。

   ```sql
   ALTER SYSTEM SET dolphin.default_database_name TO 'druid_test';
   ```

8. 检查参数和扩展。

   ```sql
   SHOW enable_dolphin_proto;
   SHOW dolphin_server_port;
   SHOW dolphin.default_database_name;
   SELECT extname, extversion FROM pg_extension WHERE extname = 'dolphin';
   ```

相关限制和协议说明：

- [openGauss 7.0.0 B025 测试归档](https://download-opengauss.osinfra.cn/archive_test/7.0.0/openGauss7.0.0.B025/)
- [MySQL 协议兼容配置](https://gitcode.com/opengauss/docs/blob/master/docs/zh/mysql_compatibility_developer_guide/mysql_protocol_compatibility_config.md)

## 运行

在包含本工程的 examples 仓库中，先进入项目目录，再使用安全验证入口。脚本隐藏密码输入，依次运行 JUnit 断言测试和真实示例入口：

```powershell
Set-Location .\OpengaussCompatibility2druid
powershell -ExecutionPolicy Bypass -File .\run-integration-tests.ps1
```

数据库位于其他主机或虚拟机时，通过参数指定地址，例如：

```powershell
powershell -ExecutionPolicy Bypass -File .\run-integration-tests.ps1 `
  -DatabaseHost 192.168.84.131 `
  -DatabasePort 13308 `
  -DatabaseName druid_test `
  -DatabaseUser druid_test
```

也可以手动配置环境变量后运行：

PowerShell：

```powershell
$env:OPENGAUSS_MYSQL_URL="jdbc:mysql://127.0.0.1:3308/druid_test?useSSL=false&allowPublicKeyRetrieval=true&serverTimezone=UTC&characterEncoding=UTF-8&useServerPrepStmts=true&cachePrepStmts=true&connectTimeout=3000&socketTimeout=30000"
$env:OPENGAUSS_MYSQL_USERNAME="druid_test"
$env:OPENGAUSS_MYSQL_PASSWORD="请替换为实际密码"
mvn clean test
mvn exec:java
Remove-Item Env:OPENGAUSS_MYSQL_PASSWORD
```

Linux：

```bash
export OPENGAUSS_MYSQL_URL='jdbc:mysql://127.0.0.1:3308/druid_test?useSSL=false&allowPublicKeyRetrieval=true&serverTimezone=UTC&characterEncoding=UTF-8&useServerPrepStmts=true&cachePrepStmts=true&connectTimeout=3000&socketTimeout=30000'
export OPENGAUSS_MYSQL_USERNAME='druid_test'
export OPENGAUSS_MYSQL_PASSWORD='请替换为实际密码'
mvn clean test
mvn exec:java
unset OPENGAUSS_MYSQL_PASSWORD
```

手动执行 `mvn clean test` 时，若未设置 `OPENGAUSS_MYSQL_PASSWORD`，12 项真实数据库集成测试会跳过，10 项配置测试、6 项断言与并发回归和 33 项实际连接池/入口回归仍会执行。完整验证请使用上面的脚本入口并提供密码。

### 数据库重启恢复验证

`-RestartRecovery` 会运行独立的人工交互验证。程序先建立并保留一条物理连接，然后依次提示操作者停止和启动 openGauss，验证旧连接失效、数据库恢复后 Druid 能够取得新连接并执行 `SELECT 1`：

```powershell
powershell -ExecutionPolicy Bypass -File .\run-integration-tests.ps1 `
  -DatabaseHost "<database-host>" `
  -DatabaseName druid_test `
  -DatabaseUser druid_test `
  -RestartRecovery
```

该模式需要人工按提示完成两次确认。全部检查通过后，程序输出 `[PASS] Druid database restart recovery completed.`。

恢复测试会在计划停库期间将测试数据源临时配置为 `minIdle=0`、`keepAlive=false`，避免连接池在数据库离线时持续补充空闲连接；数据库恢复后仍由同一个 Druid 数据源按需创建新物理连接并执行 `SELECT 1`。

### 自定义 JDBC URL

支持 `jdbc:mysql://host[:port]/schema`，IPv6 地址用方括号，schema 使用字母、数字或下划线。查询参数限于 `useSSL`、`sslMode`、`allowPublicKeyRetrieval`、`serverTimezone`、`characterEncoding`、`useServerPrepStmts`、`cachePrepStmts`、`connectTimeout`、`socketTimeout`。参数名区分大小写，解码后不得重复，两个超时均须为正整数。其他格式或参数会在建池前明确拒绝；用户和密码由独立环境变量提供。

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGAUSS_MYSQL_URL` | `jdbc:mysql://127.0.0.1:3308/druid_test?...` | Dolphin MySQL 协议 JDBC URL |
| `OPENGAUSS_MYSQL_USERNAME` | `druid_test` | 数据库用户 |
| `OPENGAUSS_MYSQL_PASSWORD` | 无 | 必填，不写入代码或配置文件 |
| `DRUID_INITIAL_SIZE` | `1` | 初始连接数 |
| `DRUID_MIN_IDLE` | `1` | 最小空闲连接数 |
| `DRUID_MAX_ACTIVE` | `8` | 最大活动连接数 |
| `DRUID_MAX_WAIT_MS` | `3000` | 获取连接最长等待时间（毫秒） |

## 验证范围

- Druid 参数加载、密码缺失/空值保护、密码前后空格保留；
- MySQL 协议握手、`Connection.isValid`、`SELECT 1` 和服务器版本；
- 事务隔离级别读取，以及 SQL 异常后同一连接继续执行查询；
- PreparedStatement、批处理、CRUD；
- DDL 建表、建索引、增列及元数据查询；
- 聚合、分组、HAVING、DISTINCT 和子查询；
- 事务提交、完整回滚及 SAVEPOINT 部分回滚；
- `maxActive`、`maxWait`，以及连接释放后的重新获取与 SQL 验证；
- 4 个工作线程执行 12 个事务任务，每个任务完成完整 CRUD 与连接池复用；
- 错误 MySQL native 密码必须被拒绝；
- 缩短 `session_timeout` 验证空闲时 `keepAlive` 与服务端超时的协同，以及超时失效连接的重新创建；
- 对测试账号自有表执行 `GRANT SELECT`、`REVOKE SELECT` 并查询权限视图确认结果；
- Druid 连接创建、借出、归还统计；
- 人工停止和启动数据库后的旧连接失效与新连接恢复（独立交互入口）。

测试为每次运行创建名称形如 `druid_compat_test_<随机标识>` 的独立表；演示程序也使用带随机标识的独立表。两者都只清理本次创建的对象，避免覆盖或遗留已有业务数据。

2026-10-08 在 `192.168.84.130:13308` 的 Lite B025 实例完成上一修订版 16/16（4 项配置测试、12 项数据库测试），并将教程的 POM 和两个完整 Java 文件提取至空目录完成示例 7/7，均为 `BUILD SUCCESS`。客户端为 Windows 11、OpenJDK 17.0.10 和 Maven 3.8.1，使用普通用户和 schema `druid_test`。历史运行记录保存在 `doc/自测报告.md`。

2026-09-21 使用虚拟机 `192.168.84.129:3308` 的 B 兼容测试库，在 Windows 11 客户端启动脚本完成验证：JUnit 自动化测试 15/15（3 项配置测试、12 项真实数据库断言）、端到端流程 7/7 均通过。新增用例通过缩短服务端 `session_timeout` 加速验证长时间空闲边界，分别断言 `keepAlive` 保持会话可用，以及未保活连接超时失效后 Druid 新建物理连接并恢复 `SELECT 1`；同时对测试账号自有表完成 DCL 授权、权限查询和撤权断言。2026-09-20 还使用 `-RestartRecovery` 完成数据库停止、旧连接失效确认、数据库启动和新连接恢复，4/4 步骤通过。这些测试未发现需要修改 Dolphin 插件的问题。

2026-09-22 使用虚拟机 `192.168.84.130:13308` 的 openGauss Lite 7.0.0 B025（build 2397a86f）和 Dolphin 5.3，再次从 Windows 11 客户端执行同一工程：JUnit 自动化测试 15/15、端到端流程 7/7、数据库重启恢复 4/4 均通过，三个入口均为 `BUILD SUCCESS`。重启后 Dolphin 使用 `dolphin.default_database_name='druid_test'` 恢复到目标 B 数据库。
