package gausstest

import (
	"database/sql"
	"fmt"
	"testing"
)

// ============================================================
// 阶段 2：连接与认证测试（开发方案 3.3 测试矩阵第一行）
//
// 覆盖：
//   - mysql_native_password 认证（默认用户）
//   - caching_sha2_password 认证（需另建用户，见操作文档）
//   - SSL / 非 SSL
//   - 异常场景：错误密码、不存在的用户、不存在的库
//   - 不带库名连接、USE 切库
//   - 常用 DSN 参数是否被 dolphin 接受
//
// 判定口径：
//   正常通过           —— 行为与 MySQL 一致
//   [OBSERVE]（不失败）—— 依赖服务端配置或官方文档已说明的行为，只记录
//   [DIFF]（失败）     —— 与 MySQL 行为不一致，需要在报告中分析
// ============================================================

// TestConn_NativePassword 基础连接：mysql_native_password + 双协议路径
//使用最基础的mysql_native_password认证方式进行连接，并测试不同的协议路径
//连接成功后执行select语句，正常返回1则说明基础连接和查询功能正常
func TestConn_NativePassword(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		var one int
		if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
			t.Fatalf("SELECT 1 失败: %v", err)
		}
		assertEq(t, "SELECT 1", one, 1)
	})//带协议轮询，实现测试不同的协议路径
}

// TestConn_PingRepeated 多次 Ping（COM_PING）应稳定
//连接稳定性测试，5次调用db.ping(),确保多次心跳检测都不出错
func TestConn_PingRepeated(t *testing.T) {
	db := openDB(t, cfg.DSN(ProtoBinary))
	for i := 0; i < 5; i++ {
		if err := db.Ping(); err != nil {
			t.Fatalf("第 %d 次 Ping 失败: %v", i+1, err)
		}
	}
}

// TestConn_ServerInfo 记录服务端上报的各种信息，全部为观察项。
// 已知：握手包里的版本是固定串 8.0.28-dophin-server，而 SELECT VERSION() 返回 openGauss 版本串。
func TestConn_ServerInfo(t *testing.T) {
	db := openDB(t, cfg.DSN(ProtoBinary))
	queries := []string{
		"SELECT VERSION()",
		"SELECT @@version",
		"SELECT @@version_comment",
		"SELECT CURRENT_USER()",
		"SELECT USER()",
		"SELECT DATABASE()",
		"SELECT CONNECTION_ID()",
		"SELECT @@max_allowed_packet",
		"SELECT @@sql_mode",
		"SELECT @@character_set_client",
		"SELECT @@collation_connection",
		"SELECT @@autocommit",
		"SELECT @@tx_isolation",
		"SELECT @@transaction_isolation",
	}
	for _, q := range queries {
		var v sql.NullString
		if err := db.QueryRow(q).Scan(&v); err != nil {
			observe(t, "%-32s => 报错: %v", q, err)
			continue
		}
		observe(t, "%-32s => %q (valid=%v)", q, v.String, v.Valid)
	}
}

// TestConn_WrongPassword 错误密码必须被拒绝（MySQL 返回 1045 ER_ACCESS_DENIED_ERROR）
//使用错误密码尝试连接数据库，并检查错误码是否与MySQL相同
func TestConn_WrongPassword(t *testing.T) {
	c := cfg
	c.Pass = "definitely_wrong_password"
	db := openDB(t, c.DSN(ProtoBinary))
	err := db.Ping()
	if err == nil {
		diff(t, "错误密码居然连接成功")
		return
	}
	code, msg, ok := mysqlErrCode(err)
	observe(t, "错误密码: code=%d ok=%v msg=%q", code, ok, msg)
	if ok && code != 1045 {
		observe(t, "错误码与 MySQL(1045) 不同")
	}
}

// TestConn_NonexistentUser 不存在的用户必须被拒绝
func TestConn_NonexistentUser(t *testing.T) {
	c := cfg
	c.User = "no_such_user_xyz"
	db := openDB(t, c.DSN(ProtoBinary))
	err := db.Ping()
	if err == nil {
		diff(t, "不存在的用户居然连接成功")
		return
	}
	code, msg, _ := mysqlErrCode(err)
	observe(t, "不存在的用户: code=%d msg=%q", code, msg)
}

// TestConn_NonexistentDatabase 不存在的库（schema）应报错（MySQL 返回 1049 ER_BAD_DB_ERROR）。
// 已确认 openGauss 会静默接受并回落，立案为 B-4；本用例顺带取证回落到了哪个 schema。
func TestConn_NonexistentDatabase(t *testing.T) {
	c := cfg
	c.DB = "no_such_db_xyz"
	db := openDB(t, c.DSN(ProtoBinary))

	if err := db.Ping(); err != nil {
		code, msg, _ := mysqlErrCode(err)
		observe(t, "不存在的库: code=%d msg=%q (MySQL 为 1049)", code, msg)
		return
	}

	// 连上了：记录它到底把我们放进了哪个 schema，用来判断回落规则
	var d, cs, sp sql.NullString
	_ = db.QueryRow("SELECT DATABASE()").Scan(&d)
	_ = db.QueryRow("SELECT current_schema()").Scan(&cs)
	_ = db.QueryRow("SHOW search_path").Scan(&sp)
	known(t, "B-4", "不存在的库 %q 连接成功（MySQL 应返回 1049）；DATABASE()=%q current_schema()=%q search_path=%q",
		c.DB, d.String, cs.String, sp.String)

	// 对照：指定一个确实存在、但不等于用户名的 schema，看库名到底生不生效。
	// 若 DATABASE() 变成 public，说明"存在就切、不存在才回落"；
	// 若仍是用户同名 schema，说明 DSN 里的库名根本没被使用。
	c2 := cfg
	c2.DB = "public"
	db2 := openDB(t, c2.DSN(ProtoBinary))
	if err := db2.Ping(); err != nil {
		observe(t, "指定已存在的 schema public 连接失败: %v", err)
		return
	}
	var d2 sql.NullString
	if err := db2.QueryRow("SELECT DATABASE()").Scan(&d2); err != nil {
		observe(t, "schema=public 时 SELECT DATABASE() 报错: %v", err)
		return
	}
	observe(t, "指定 schema=public 时 DATABASE()=%q", d2.String)
}

//连接时不指定任何数据库名，首先验证无名库能否连接成功，然后测试能不能通过USE语句切换到指定的数据库，并验证切换后的数据库名是否正确
// TestConn_NoDatabaseInDSN DSN 不带库名也应能连上，之后用 USE 切库
func TestConn_NoDatabaseInDSN(t *testing.T) {
	forEachProto(t, func(t *testing.T, _ *sql.DB, proto string) {
		c := cfg
		c.DB = ""
		db := openDB(t, c.DSN(proto))
		if err := db.Ping(); err != nil {
			t.Fatalf("不带库名连接失败: %v", err)
		}

		var d sql.NullString
		if err := db.QueryRow("SELECT DATABASE()").Scan(&d); err != nil {
			observe(t, "USE 前 SELECT DATABASE() 报错: %v", err)
		} else {
			observe(t, "USE 前 DATABASE() = %q valid=%v (受 dolphin.default_database_name 影响)", d.String, d.Valid)
		}

		if _, err := db.Exec("USE " + cfg.DB); err != nil {
			t.Fatalf("USE %s 失败: %v", cfg.DB, err)
		}
		if err := db.QueryRow("SELECT DATABASE()").Scan(&d); err != nil {
			t.Fatalf("USE 后 SELECT DATABASE() 失败: %v", err)
		}
		assertEq(t, "USE 后 DATABASE()", d.String, cfg.DB)
	})
}

// TestConn_TLS SSL 连接。openGauss 仅支持 TLS 1.2；能否成功还取决于服务端 ssl=on。
// tls=false 必须成功；其余只记录。
func TestConn_TLS(t *testing.T) {
	cases := []struct {
		name   string
		param  string
		mustOK bool
	}{
		{"tls_false", "tls=false", true},
		{"tls_preferred", "tls=preferred", false},
		{"tls_skip_verify", "tls=skip-verify", false},
		{"tls_true_strict", "tls=true", false}, // 自签证书下预期失败，记录报错内容
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := openDB(t, cfg.DSNWith(ProtoBinary, tc.param))
			err := db.Ping()
			if err != nil {
				if tc.mustOK {
					t.Fatalf("%s 连接失败: %v", tc.param, err)
				}
				observe(t, "%s => 失败: %v", tc.param, err)
				return
			}
			var ciph sql.NullString
			_ = db.QueryRow("SHOW STATUS LIKE 'Ssl_cipher'").Scan(new(sql.NullString), &ciph)
			observe(t, "%s => 连接成功, Ssl_cipher=%q", tc.param, ciph.String)
		})
	}
}

// TestConn_CachingSHA2 caching_sha2_password 认证。
// 需要先按操作文档建好 OG_SHA2_USER 对应的用户，否则跳过。
// 注意：allowPublicKeyRetrieval 是 MySQL Connector/J 的参数，go-sql-driver 没有同名参数
// （写进 DSN 会被当成系统变量下发一条 SET，在服务端报错）。
//
// caching_sha2 有两种登录方式，本用例要把它们分开看：
//   快速认证：服务端缓存里已有这个用户（之前完整登录成功过），只比对一次散列，不需要额外步骤
//   完整认证：缓存里没有（比如数据库刚重启）。走 TLS 时驱动直接发明文密码；
//             不走 TLS 时驱动会先向服务端要 RSA 公钥，用公钥加密密码再发
//
// 阶段 2 曾记为 B-12"开箱可用"。UTF8 库首轮（数据库刚重启过）非 TLS 登录失败、TLS 成功，
// 怀疑 dolphin 不支持"索取 RSA 公钥"这一步，之前能过只是缓存正好是热的。立案 A-12，待确认。
//
// 所以按这个顺序连三次，每次都是新连接池、新握手：
//   1. default_首次        不走 TLS。缓存冷时需要完整认证 → 考验 RSA 公钥交换
//   2. tls_skip_verify     走 TLS。完整认证发明文密码，成功后服务端缓存里就有了
//   3. default_TLS登录后   不走 TLS。此时缓存已热，走快速认证
// 1 失败、3 成功 → 快速认证正常、完整认证（RSA 公钥）不行，A-12 成立。
// 1 成功 → 可能只是缓存本来就热，说明不了问题；要看冷启动行为，需先重启数据库再单独跑本用例。
func TestConn_CachingSHA2(t *testing.T) {
	if cfg.SHA2User == "" {
		t.Skip("未设置 OG_SHA2_USER / OG_SHA2_PASS，跳过 caching_sha2_password 测试")
	}
	c := cfg
	c.User, c.Pass = cfg.SHA2User, cfg.SHA2Pass

	// try 用一个全新的连接池登录一次，返回错误（nil 表示登录并执行 SELECT 1 成功）
	try := func(param string) error {
		db, err := sql.Open("mysql", c.DSNWith(ProtoBinary, param))
		if err != nil {
			return err
		}
		defer db.Close()
		if err := db.Ping(); err != nil {
			return err
		}
		var one int
		if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
			return fmt.Errorf("连接成功但 SELECT 1 失败: %w", err)
		}
		return nil
	}

	steps := []struct{ name, param string }{
		{"default_首次", ""},
		{"tls_skip_verify", "tls=skip-verify"},
		{"default_TLS登录后", ""},
	}
	errs := make([]error, len(steps))
	for i, st := range steps {
		i, st := i, st
		t.Run(st.name, func(t *testing.T) {
			errs[i] = try(st.param)
			if errs[i] != nil {
				observe(t, "caching_sha2 [%s] 失败: %v", st.name, errs[i])
			} else {
				observe(t, "caching_sha2 [%s] 成功", st.name)
			}
		})
	}
	first, viaTLS, after := errs[0], errs[1], errs[2]

	switch {
	case first != nil && viaTLS != nil && after != nil:
		diff(t, "caching_sha2_password 三次连接全部失败，请核对用户是否用 set_caching_sha2_password 设置过密码（在当前 B 库里执行）")
	case first == nil:
		observe(t, "非 TLS 首次登录成功。可能是服务端缓存本来就有该用户（快速认证），不能据此说明非 TLS 完整认证可用；"+
			"要验证冷启动行为，请先 gs_om -t restart 再单独跑本用例")
	case viaTLS == nil && after == nil:
		known(t, "A-12", "非 TLS 首次登录失败（%v），TLS 登录一次之后非 TLS 立刻能登录："+
			"快速认证正常，需要完整认证（向服务端索取 RSA 公钥）时失败。规避：caching_sha2 用户使用 TLS 连接", first)
	case viaTLS == nil:
		known(t, "A-12", "非 TLS 登录始终失败（首次: %v；TLS 登录后: %v），只有 TLS 能连。规避：caching_sha2 用户使用 TLS 连接", first, after)
	default:
		observe(t, "结果无法归类，请把三行结果发出来分析: 首次=%v TLS=%v TLS登录后=%v", first, viaTLS, after)
	}
}

// TestConn_DSNParams 常用 DSN 参数逐个验证。
// 有些参数会让驱动在连接后额外发一条 SQL（如 charset → SET NAMES），这是验证 dolphin 是否接受这些语句。
func TestConn_DSNParams(t *testing.T) {
	cases := []struct {
		name   string
		params string
		mustOK bool
		note   string
	}{
		{"charset_utf8mb4", "charset=utf8mb4", true, "连接后发送 SET NAMES utf8mb4"},
		{"charset_utf8", "charset=utf8", true, "连接后发送 SET NAMES utf8"},
		{"collation_bin", "collation=utf8mb4_bin", true, "握手包携带 collation"},
		{"charset_and_collation", "charset=utf8mb4&collation=utf8mb4_unicode_ci", true, "SET NAMES ... COLLATE ..."},
		{"parseTime", "parseTime=true", true, ""},
		{"loc_Local", "parseTime=true&loc=Local", true, ""},
		{"loc_Shanghai", "parseTime=true&loc=Asia%2FShanghai", true, ""},
		{"timeouts", "timeout=3s&readTimeout=5s&writeTimeout=5s", true, ""},
		{"clientFoundRows", "clientFoundRows=true", true, "CLIENT_FOUND_ROWS 能力标志"},
		{"columnsWithAlias", "columnsWithAlias=true", true, ""},
		{"rejectReadOnly", "rejectReadOnly=true", true, ""},
		{"multiStatements", "multiStatements=true", false, "CLIENT_MULTI_STATEMENTS 标志（多语句为已知限制，只记录）"},
		{"maxAllowedPacket_0", "maxAllowedPacket=0", false, "驱动连接时执行 SELECT @@max_allowed_packet"},
		{"sysvar_sql_mode", "sql_mode=%27ANSI_QUOTES%27", false, "连接后执行 SET sql_mode='ANSI_QUOTES'"},
		{"sysvar_time_zone", "time_zone=%27%2B08%3A00%27", false, "连接后执行 SET time_zone='+08:00'"},
		{"sysvar_autocommit", "autocommit=1", false, "连接后执行 SET autocommit=1"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := openDB(t, cfg.DSNWith(ProtoBinary, tc.params))
			err := db.Ping()
			if err == nil {
				var one int
				err = db.QueryRow("SELECT 1").Scan(&one)
			}
			if err != nil {
				if tc.mustOK {
					diff(t, "参数 %q 连接失败: %v  (%s)", tc.params, err, tc.note)
				} else {
					observe(t, "参数 %q 失败: %v  (%s)", tc.params, err, tc.note)
				}
				return
			}
			observe(t, "参数 %q 成功  (%s)", tc.params, tc.note)
		})
	}
}

// TestConn_MultipleOpens 反复打开/关闭连接池，确认没有连接泄漏或服务端拒绝
func TestConn_MultipleOpens(t *testing.T) {
	for i := 0; i < 10; i++ {
		db, err := sql.Open("mysql", cfg.DSN(ProtoBinary))
		if err != nil {
			t.Fatalf("第 %d 次 Open 失败: %v", i+1, err)
		}
		if err := db.Ping(); err != nil {
			t.Fatalf("第 %d 次 Ping 失败: %v", i+1, err)
		}
		db.Close()
	}
}
