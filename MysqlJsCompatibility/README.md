# mysqljs/mysql × openGauss Dolphin 兼容性测试

使用 `mysql@2.18.1` 通过 Dolphin 的 MySQL 协议测试 openGauss B 兼容库。 [开源实习 Issue #40](https://gitcode.com/opengauss/opensource-intership/issues/40)

2026-11-07 在 openEuler 24.03 LTS x86_64、openGauss 8.0.0-RC1、Dolphin 6.0 和 Node.js v24.14.1 上完成回归，**66 条中 63 通过、3 失败**。 [自测报告](docs/自测报告.md) · [已知问题](docs/已知问题.md)

## 运行测试

仅在独立测试 schema 中运行。用例会创建和删除测试表，请勿使用生产环境或与其他任务共用同一 schema。运行前请确认目标主机的端口 1 未监听，且 `test_mysqljs_missing_schema` 和 `test_mysqljs_missing_table` 不存在。

准备 UTF8 编码的 B 兼容库并启用 Dolphin MySQL 协议。测试账号需设置 MySQL native password、拥有测试 schema，并设置 `standard_conforming_strings=off`。`OG_MYSQL_DATABASE` 填 B 库内的 schema 名。 [环境记录](docs/环境记录.md)

在本目录的 Bash 终端设置连接参数。

```bash
export OG_MYSQL_HOST=127.0.0.1 OG_MYSQL_PORT=3308
export OG_MYSQL_USER=app_user OG_MYSQL_DATABASE=b_database OG_MYSQL_PASSWORD
```

单独执行密码输入命令。

```bash
IFS= read -r -s -p '测试数据库密码：' OG_MYSQL_PASSWORD </dev/tty
```

回到提示符后安装依赖并运行测试。

```bash
npm ci
npm test
```

使用 `npm run test:case -- POOL` 运行连接池分组，或用 `npm run test:case -- TC-QUERY-008` 运行单条用例。测试结束后执行 `unset OG_MYSQL_PASSWORD` 清除密码变量。详见[用例清单](docs/用例清单.md)。
