package gausstest

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// ============================================================
// 阶段 1：测试框架
//
// TestMain 在所有测试之前跑一次：读配置、确认数据库连得上、打印环境信息。
// 连不上就直接退出，避免几十个用例每个都报同样的连接错误。
//
// 本文件还提供所有 *_test.go 共用的辅助函数：
//   forEachProto    —— 双协议对照：同一段测试逻辑在 binary / text 两条路径各跑一遍
//   openDB          —— 打开连接池并注册自动关闭
//   openIsolatedDB  —— 单连接池，用完即销毁（测"连接状态"类问题必须用它）
//   mustExec        —— 执行必须成功的 SQL
//   observe         —— 观察项，只记录、不判失败（前缀 [OBSERVE]）
//   known           —— 已立案的缺陷，只记录、不判失败（前缀 [KNOWN-编号]）
//   diff            —— 清单之外的新差异，会判失败（前缀 [DIFF]）
//   mysqlErrCode    —— 从 error 里提取 MySQL 错误码
//   textEscapeAffected —— 判断一个字符串走文本协议时会不会被驱动加反斜杠（A-2b）
// ============================================================

var cfg Config

func TestMain(m *testing.M) {
	cfg = LoadConfig()

	fmt.Printf("==> 测试目标: %s:%s  用户: %s  库(schema): %s\n", cfg.Host, cfg.Port, cfg.User, cfg.DB)

	db, err := sql.Open("mysql", cfg.DSN(ProtoBinary))
	if err != nil {
		fmt.Printf("!! DSN 无法解析: %v\n", err)
		os.Exit(1)
	}
	if err := db.Ping(); err != nil {
		fmt.Printf("!! 无法连接数据库: %v\n", err)
		fmt.Println("   排查顺序: gs_om -t status → netstat -tln | grep 3308 → mysql -u gotest -p --port 3308 -h 127.0.0.1")
		os.Exit(1)
	}
	var ver string
	if err := db.QueryRow("SELECT VERSION()").Scan(&ver); err == nil {
		fmt.Printf("==> SELECT VERSION(): %s\n", ver)
	}
	// 每份日志都记录当前连的是哪个 openGauss 库、什么编码。
	// E-1：库编码为 SQL_ASCII 时，字符类型会被当成二进制类型处理，
	// 类型、元数据相关的结论全部不可信，必须能从日志里一眼看出来。
	var dbName, enc string
	if err := db.QueryRow("SELECT current_database(), pg_encoding_to_char(encoding) FROM pg_database WHERE datname = current_database()").Scan(&dbName, &enc); err == nil {
		fmt.Printf("==> openGauss 库: %s  编码: %s\n", dbName, enc)
		if enc == "SQL_ASCII" {
			fmt.Println("!! 警告: 当前库编码为 SQL_ASCII（E-1），字符类型会被当成二进制类型，类型/元数据结论不可信")
		}
	} else {
		fmt.Printf("==> 查询库编码失败: %v\n", err)
	}
	db.Close()

	os.Exit(m.Run())
}

// openDB 打开连接池，测试结束时自动关闭
func openDB(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("sql.Open 失败: %v (dsn=%s)", err, dsn)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// openIsolatedDB 打开一个"只有一条连接、且这条连接在本用例内固定复用"的连接池。
//
// 为什么需要它：database/sql 默认会把用完的连接放回池里给下一个用例使用。
// 测"某条语句会不会把连接搞坏"时，坏掉的连接会流到后面的用例，
// 让人误以为后面那些用例也有问题（第一次跑 TestRepro 时 text 路径就是这么级联的）。
//
// MaxOpenConns(1) 保证本用例内所有操作走同一条物理连接；
// 池随用例结束而 Close，连接被真正断开，不会流到别处。
func openIsolatedDB(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	db := openDB(t, dsn)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db
}

// forEachProto 把 fn 在两条协议路径下各跑一遍，子测试名为 binary / text。
// 用法:
//
//	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) { ... })
//
// 跑单条路径: go test -run 'TestXxx/binary'
func forEachProto(t *testing.T, fn func(t *testing.T, db *sql.DB, proto string)) {
	t.Helper()
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := openDB(t, cfg.DSN(proto))
			if err := db.Ping(); err != nil {
				t.Fatalf("[%s] 连接失败: %v", proto, err)
			}
			fn(t, db, proto)
		})
	}
}

// mustExec 执行必须成功的语句（建表、准备数据等）
func mustExec(t testing.TB, db *sql.DB, query string, args ...any) sql.Result {
	t.Helper()
	res, err := db.Exec(query, args...)
	if err != nil {
		t.Fatalf("执行失败: %v\n  SQL: %s\n  args: %v", err, query, args)
	}
	return res
}

// observe 记录观察项：不影响通过/失败，只写进日志，供自测报告引用
func observe(t testing.TB, format string, args ...any) {
	t.Helper()
	t.Logf("[OBSERVE] "+format, args...)
}

// known 记录已经在 issues 清单里立案的缺陷：写进日志但不判失败。
//
// 目的是让"已知问题"不再每次跑都刷屏，跑出来的 [DIFF] 就一定是新问题。
// id 填问题清单里的编号，例如 known(t, "A-1", "...")。
//
// 当前代码里用到的编号（详见问题清单）。以下描述以 UTF8 库为准；
// SQL_ASCII 库（E-1）下 A-2a / A-2b / A-6 的表现不同，日志开头会有警告。
//
//   A-1  二进制 EXECUTE 报错后连接被污染，后续文本查询静默返回空值
//   A-2a 二进制协议写 BLOB 等二进制类列时，反斜杠序列被转义（VARCHAR 不受影响）
//   A-2b 文本协议（interpolateParams=true）：服务端不认反斜杠转义，驱动却按反斜杠转义拼串
//        → 含 ' 的值语法错误；含 \ " 换行 0x00 的值被原样存进反斜杠，静默存错
//   A-3  二进制协议空串 / 空字节数组写入变 NULL
//   A-4  二进制协议无符号整数参数变 NULL（7.0.0-RC3 存在，7.0.0-LTS 不再复现；用例保留为正常断言，代码里已不再标记）
//   A-5  COM_STMT_SEND_LONG_DATA 分块传来的大参数无法重组
//        （7.0.0-RC3 上 >16MB 的多包 EXECUTE / COM_QUERY 也失败，7.0.0-LTS 不再复现）
//   A-6  二进制协议写入时在首个 0x00 截断（二进制类列；字符列本身也存不了 0x00）
//   A-7  二进制结果集 TIME 编码错误：负值使驱动 panic、超过 255 小时回绕、零值带负号
//   A-8  二进制结果集 BIT 列返回文本位串
//   A-9  已中止事务的 COMMIT 返回成功，数据静默丢失
//   A-10 二进制结果集里 BINARY/VARBINARY/BLOB/TEXT 列被转成转义文本或在 0x00 截断
//   A-11 超过 16MB 的结果行没有正确拆包（7.0.0-RC3 存在，7.0.0-LTS 不再复现；用例保留为正常断言，代码里已不再标记）
//   A-12 caching_sha2 非 TLS 下需要完整认证（向服务端索取 RSA 公钥）时失败（数据库重启后首次登录必现）
//   A-13 高位字节（如 DE AD BE EF）经参数写入 BLOB，存进去的值尾部多出垃圾字节（两条协议都会）
//   B-4  DSN 库名写错不报错，被放进 search_path
//   B-15 文本协议 MaxFloat64 溢出
//   B-17 列定义不带 NOT_NULL 标志         B-18 事务内报错后整体中止（PG 语义）
//   B-20 类型元数据不准：MEDIUMINT→INT、DECIMAL 精度标度丢失、TINY/MEDIUM/LONGTEXT→TEXT、
//        TINY/MEDIUM/LONGBLOB 被报成 xxxTEXT（ScanType 随之变成字符串）
//   B-21 大写的 information_schema.COLUMNS 等表名不可用（小写可用）
//   B-22 TIMESTAMP 不随会话 time_zone 换算
//   B-23 ENUM 的 ORDER BY 按字母序，不按定义顺序
//   E-1  库编码 SQL_ASCII：字符类型被当成二进制类型（原 B-9、B-16 并入此条，UTF8 库下不出现）
func known(t testing.TB, id, format string, args ...any) {
	t.Helper()
	t.Logf("[KNOWN-"+id+"] "+format, args...)
}

// diff 记录清单之外的新差异：会让用例失败，需要在报告中逐条分析
func diff(t testing.TB, format string, args ...any) {
	t.Helper()
	t.Errorf("[DIFF] "+format, args...)
}

// mysqlErrCode 提取 MySQL 错误码；如果 err 不是服务端返回的 ERR 包，ok=false
func mysqlErrCode(err error) (code uint16, msg string, ok bool) {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return me.Number, me.Message, true
	}
	return 0, "", false
}

// textEscapeAffected 判断一个字符串在 interpolateParams=true（文本协议）下拼进 SQL 时，
// 会不会被驱动加上反斜杠。
//
// go-sql-driver 看服务端状态位里有没有 NO_BACKSLASH_ESCAPES：没有（dolphin 就没有），
// 就对 0x00、\n、\r、0x1A、'、"、\ 这七种字符加反斜杠转义。
// 而 dolphin 的字符串字面量不认反斜杠转义（A-2b），于是含这些字符的值：
//   含单引号 → 字符串提前结束，语法错误
//   其余     → 反斜杠被原样存进去，静默存错
// 注意：只适用于 string。[]byte 会被拼成 _binary'...'，服务端会做转义还原，结果是对的。
func textEscapeAffected(s string) bool {
	return strings.ContainsAny(s, "\x00\n\r\x1a'\"\\")
}

// assertEq 简单的相等断言，不等时用 [DIFF] 报告
func assertEq[T comparable](t testing.TB, what string, got, want T) bool {
	t.Helper()
	if got != want {
		diff(t, "%s: 实际=%v, 期望=%v", what, got, want)
		return false
	}
	return true
}
