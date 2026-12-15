# 使用 Go-MySQL-Driver 连接 openGauss B 库

本示例使用 Go 标准库 `database/sql` 和 `go-sql-driver/mysql`，通过 Dolphin 的 MySQL 协议端口验证连接、读写、事务和预处理语句。

## 准备测试库

准备启用了 Dolphin MySQL 协议的 UTF8 B 兼容库。使用独立测试 schema 和同名用户，为用户设置 native password，并授予在该 schema 中建表、读写和删表的权限。用例会创建和清理测试表。数据库端配置和业务代码示例见 [Go-MySQL-Driver 开发指导](https://gitcode.com/opengauss/docs/pull/8925)。

## 跑通第一个用例

安装 Go 1.27.1，在 Bash 中从 examples 仓库根目录执行以下命令。示例默认连接 `127.0.0.1:3308`，用户名和 schema 均为 `gotest`。如需更改，在加载脚本前设置 `OG_HOST`、`OG_PORT`、`OG_USER` 和 `OG_DB`。

```bash
cd GoMySQLDriverCompatibility
source scripts/env.sh
export CGO_ENABLED=0              # 此示例使用纯 Go 驱动
go mod download
bash scripts/run_tests.sh '^TestConn_NativePassword$'
```

按提示输入数据库密码。日志将显示连接目标、数据库版本和测试结果。看到 `TestConn_NativePassword` 通过且退出码为 0，表示驱动已经通过 Dolphin 完成认证和连接。用例源码见 [tests/conn_test.go](tests/conn_test.go)，连接参数见 [tests/config.go](tests/config.go)。

## 选择测试范围

```bash
bash scripts/run_tests.sh '^TestCRUD'         # 增删改查
bash scripts/run_tests.sh '^TestRegression'   # TIME 编码、执行失败后同连接读写 ENUM/SET
bash scripts/run_tests.sh                    # 运行全部测试
```

完整日志在 `results/` 下。双协议用例分别运行服务端预处理（二进制协议）和客户端参数插值（文本协议）。`[KNOWN-…]` 是已记录的差异，`[OBSERVE]` 是观察值，`[DIFF]` 会导致用例失败。使用目标版本 7.0.0-LTS 或其他构建时，请按日志中的实际版本解读结果，严格回归用例要求服务端已包含相应修复。

需要测试 SHA-2 认证时，另建配置了 `caching_sha2_password` 的用户，并通过 `OG_SHA2_USER`、`OG_SHA2_PASS` 传入凭据。测试范围见[测试思维导图](docs/测试思维导图.md)。
