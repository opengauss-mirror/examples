package gausstest

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// ============================================================
// 阶段 3：预处理语句测试（开发方案 3.3 测试矩阵第三行）
//
// 覆盖：Prepare + Stmt.Query/Exec、同一语句多次执行、各类型参数绑定、
//       部分读取后复用、并发共用 Stmt、事务内 Stmt、Prepare/Close 大量循环、
//       大参数（含 COM_STMT_SEND_LONG_DATA 路径）、错误处理。
//
// 关于双协议：显式 db.Prepare() 无论 DSN 怎么设都走二进制协议
// （COM_STMT_PREPARE/EXECUTE）。所以本文件里 forEachProto 的 text 子测试
// 只是确认 interpolateParams=true 不会对显式预处理语句产生副作用。
// 真正的双协议对照放在 TestStmt_ParamTypes：同一个值
//   - 通过显式 Prepare 写入/读出（二进制参数编码 + 二进制结果集）
//   - 通过 interpolateParams=true 的 db.Exec/Query 写入/读出（文本拼接 + 文本结果集）
// 两边比对，定位参数编码问题。
// ============================================================

const stmtTable = "t_stmt"

func setupStmtTable(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, "DROP TABLE IF EXISTS "+stmtTable)
	mustExec(t, db, "CREATE TABLE "+stmtTable+` (
		id   INT AUTO_INCREMENT PRIMARY KEY,
		name VARCHAR(50) NOT NULL,
		age  INT NULL
	)`)
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + stmtTable) })
}

func mustPrepare(t testing.TB, db *sql.DB, query string) *sql.Stmt {
	t.Helper()
	st, err := db.Prepare(query)
	if err != nil {
		t.Fatalf("Prepare 失败: %v\n  SQL: %s", err, query)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// ------------------------------------------------------------
// 基本用法与多次执行
// ------------------------------------------------------------

// 同一条 INSERT 预处理后执行多次；同一条 SELECT 预处理后用不同参数多次查询
func TestStmt_PrepareAndReuse(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupStmtTable(t, db)

		ins := mustPrepare(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES (?, ?)")
		const n = 50
		for i := 1; i <= n; i++ {
			res, err := ins.Exec(fmt.Sprintf("user%03d", i), i)
			if err != nil {
				t.Fatalf("第 %d 次 Exec 失败: %v", i, err)
			}
			id, _ := res.LastInsertId()
			if id != int64(i) {
				diff(t, "第 %d 次 Exec LastInsertId=%d", i, id)
			}
		}

		var cnt int64
		if err := db.QueryRow("SELECT COUNT(*) FROM " + stmtTable).Scan(&cnt); err != nil {
			t.Fatalf("COUNT 失败: %v", err)
		}
		assertEq(t, "预处理 INSERT 执行 50 次后的行数", cnt, int64(n))

		sel := mustPrepare(t, db, "SELECT name, age FROM "+stmtTable+" WHERE id = ?")
		for _, id := range []int{1, 25, 50, 1, 50} { // 故意重复，验证可反复执行
			var name string
			var age int64
			if err := sel.QueryRow(id).Scan(&name, &age); err != nil {
				t.Fatalf("id=%d QueryRow 失败: %v", id, err)
			}
			assertEq(t, fmt.Sprintf("id=%d name", id), name, fmt.Sprintf("user%03d", id))
			assertEq(t, fmt.Sprintf("id=%d age", id), age, int64(id))
		}

		// 无匹配 → sql.ErrNoRows
		var name string
		if err := sel.QueryRow(9999).Scan(&name); err != sql.ErrNoRows {
			diff(t, "预处理 QueryRow 无匹配应返回 sql.ErrNoRows，实际: %v", err)
		}

		// 无参数的预处理语句
		cntStmt := mustPrepare(t, db, "SELECT COUNT(*) FROM "+stmtTable)
		for i := 0; i < 3; i++ {
			var c int64
			if err := cntStmt.QueryRow().Scan(&c); err != nil {
				t.Fatalf("无参预处理第 %d 次失败: %v", i+1, err)
			}
			assertEq(t, "无参预处理 COUNT", c, int64(n))
		}
	})
}

// Exec 返回值：RowsAffected / LastInsertId 在预处理路径下是否与直接 Exec 一致
func TestStmt_ExecResult(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupStmtTable(t, db)
		mustExec(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES ('a', 1), ('b', 2), ('c', 3)")

		upd := mustPrepare(t, db, "UPDATE "+stmtTable+" SET age = ? WHERE id = ?")
		res, err := upd.Exec(10, 1)
		if err != nil {
			t.Fatalf("UPDATE 失败: %v", err)
		}
		n, _ := res.RowsAffected()
		assertEq(t, "UPDATE 改变值 RowsAffected", n, int64(1))

		res, _ = upd.Exec(10, 1) // 相同值，B-2：openGauss 返回匹配行数 1，MySQL 返回 0
		n, _ = res.RowsAffected()
		observe(t, "预处理 UPDATE 更新为相同值 RowsAffected=%d (MySQL 默认 0，openGauss 文档说明为 1)", n)

		res, _ = upd.Exec(10, 999)
		n, _ = res.RowsAffected()
		assertEq(t, "UPDATE 无匹配 RowsAffected", n, int64(0))

		// 此时表内 age 为 {10, 2, 3}（id=1 已被上面改成 10），age>2 命中 10 和 3 两行
		del := mustPrepare(t, db, "DELETE FROM "+stmtTable+" WHERE age > ?")
		res, err = del.Exec(2)
		if err != nil {
			t.Fatalf("DELETE 失败: %v", err)
		}
		n, _ = res.RowsAffected()
		assertEq(t, "DELETE age>2 RowsAffected", n, int64(2))
	})
}

// 参数个数：0、1、3、20（IN 列表）
func TestStmt_ParamCount(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupStmtTable(t, db)
		for i := 1; i <= 30; i++ {
			mustExec(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES (?, ?)", fmt.Sprintf("u%d", i), i)
		}

		// 3 个参数
		st3 := mustPrepare(t, db, "SELECT COUNT(*) FROM "+stmtTable+" WHERE age BETWEEN ? AND ? AND name <> ?")
		var c int64
		if err := st3.QueryRow(5, 10, "u7").Scan(&c); err != nil {
			t.Fatalf("3 参数失败: %v", err)
		}
		assertEq(t, "3 参数 COUNT", c, int64(5))

		// 20 个参数的 IN 列表
		ph := strings.TrimSuffix(strings.Repeat("?,", 20), ",")
		st20 := mustPrepare(t, db, "SELECT COUNT(*) FROM "+stmtTable+" WHERE id IN ("+ph+")")
		args := make([]any, 20)
		for i := range args {
			args[i] = i + 1
		}
		if err := st20.QueryRow(args...).Scan(&c); err != nil {
			t.Fatalf("20 参数失败: %v", err)
		}
		assertEq(t, "20 参数 IN COUNT", c, int64(20))

		// 同一个占位符在多次执行之间换类型（MySQL 允许每次 EXECUTE 重新绑定类型）
		byName := mustPrepare(t, db, "SELECT id FROM "+stmtTable+" WHERE name = ?")
		var id int64
		if err := byName.QueryRow("u3").Scan(&id); err != nil {
			t.Fatalf("string 参数失败: %v", err)
		}
		assertEq(t, "string 参数命中", id, int64(3))

		byAge := mustPrepare(t, db, "SELECT id FROM "+stmtTable+" WHERE age = ?")
		if err := byAge.QueryRow(3).Scan(&id); err != nil {
			t.Fatalf("int 参数失败: %v", err)
		}
		assertEq(t, "int 参数命中", id, int64(3))
		// 同一 stmt 换成 string "3" 再执行：MySQL 会做隐式转换
		if err := byAge.QueryRow("3").Scan(&id); err != nil {
			observe(t, "INT 列用 string \"3\" 作参数: 报错 %v (MySQL 会隐式转换)", err)
		} else {
			observe(t, "INT 列用 string \"3\" 作参数: 命中 id=%d (MySQL 隐式转换后同样命中 3)", id)
		}
		// 反过来：VARCHAR 列用 int 参数
		if err := byName.QueryRow(3).Scan(&id); err != nil {
			observe(t, "VARCHAR 列用 int 作参数: 报错 %v", err)
		} else {
			observe(t, "VARCHAR 列用 int 作参数: 命中 id=%d", id)
		}
	})
}

// ------------------------------------------------------------
// 各类型参数绑定（本文件的核心，双协议真正的对照点）
// ------------------------------------------------------------

type paramCase struct {
	name string
	col  string // 列定义
	in   any    // 写入的 Go 值
	want any    // 期望读出的值；Scan 的目标类型由它决定；nil 表示期望 NULL

	knownBinary string // 二进制路径下已立案的编号
	knownText   string // 文本路径下已立案的编号
}

func TestStmt_ParamTypes(t *testing.T) {
	const tbl = "t_stmt_param"
	ts := func(y int, mo time.Month, d, h, mi, s, ns int) time.Time {
		return time.Date(y, mo, d, h, mi, s, ns, time.UTC)
	}

	cases := []paramCase{
		// —— 整数：用边界值，丢了符号位/宽度必然暴露 ——
		{name: "INT 正数", col: "INT", in: 42, want: int64(42)},
		{name: "INT 负数", col: "INT", in: -42, want: int64(-42)},
		{name: "INT 零", col: "INT", in: 0, want: int64(0)},
		{name: "INT 最大", col: "INT", in: int32(math.MaxInt32), want: int64(math.MaxInt32)},
		{name: "INT 最小", col: "INT", in: int32(math.MinInt32), want: int64(math.MinInt32)},
		{name: "BIGINT 最大", col: "BIGINT", in: int64(math.MaxInt64), want: int64(math.MaxInt64)},
		{name: "BIGINT 最小", col: "BIGINT", in: int64(math.MinInt64), want: int64(math.MinInt64)},
		// 无符号整数：7.0.0-RC3 二进制路径会存成 NULL（A-4），7.0.0-LTS 不再复现，这里按正常用例断言
		{name: "BIGINT_UNSIGNED 最大", col: "BIGINT UNSIGNED", in: uint64(math.MaxUint64), want: uint64(math.MaxUint64)},
		{name: "INT_UNSIGNED 最大", col: "INT UNSIGNED", in: uint32(math.MaxUint32), want: uint64(math.MaxUint32)},
		{name: "TINYINT 最小", col: "TINYINT", in: int8(math.MinInt8), want: int64(math.MinInt8)},
		{name: "SMALLINT 最小", col: "SMALLINT", in: int16(math.MinInt16), want: int64(math.MinInt16)},

		// —— 浮点与定点 ——
		{name: "DOUBLE 圆周率", col: "DOUBLE", in: math.Pi, want: math.Pi},
		{name: "DOUBLE 最大", col: "DOUBLE", in: math.MaxFloat64, want: math.MaxFloat64, knownText: "B-15"},
		{name: "DOUBLE 最小正数", col: "DOUBLE", in: math.SmallestNonzeroFloat64, want: math.SmallestNonzeroFloat64},
		{name: "DOUBLE 负零", col: "DOUBLE", in: math.Copysign(0, -1), want: float64(0)}, // -0 == 0 比较为真
		{name: "FLOAT", col: "FLOAT", in: float32(1.5), want: float32(1.5)},
		{name: "DECIMAL 高精度", col: "DECIMAL(20,6)", in: "12345678901234.567890", want: "12345678901234.567890"},
		{name: "DECIMAL 负小数", col: "DECIMAL(10,2)", in: "-0.01", want: "-0.01"},

		// —— 字符串 ——
		// 文本路径：含 ' " \ 换行 0x00 等字符的值由下方循环按 textEscapeAffected 自动标 A-2b
		{name: "VARCHAR 普通", col: "VARCHAR(100)", in: "hello", want: "hello"},
		{name: "VARCHAR 中文emoji", col: "VARCHAR(100)", in: "你好😀", want: "你好😀"},
		{name: "VARCHAR 空串", col: "VARCHAR(100)", in: "", want: "", knownBinary: "A-3"},
		{name: "VARCHAR 反斜杠", col: "VARCHAR(100)", in: `a\b`, want: `a\b`}, // UTF8 库下二进制路径已正确（A-2a 只剩 BLOB）
		{name: "VARCHAR 单引号", col: "VARCHAR(100)", in: "it's", want: "it's"},
		{name: "VARCHAR 换行", col: "VARCHAR(100)", in: "a\nb", want: "a\nb"},
		{name: "TEXT 5000字符", col: "TEXT", in: strings.Repeat("x", 5000), want: strings.Repeat("x", 5000)},
		// A-10：二进制结果集把 TEXT 里的中文、换行等转成 \346\226... 这样的八进制转义；纯 ASCII 不受影响（上一条）
		{name: "TEXT 中文换行", col: "TEXT", in: "中文\n第二行", want: "中文\n第二行", knownBinary: "A-10"},

		// —— 二进制 ——
		// 二进制路径的读取走 Prepare + Query，会叠加 A-10（读出转义文本 / 0x00 截断）。
		// 写入侧的问题（A-2a / A-3 / A-6）已由 TestRepro_BinaryParam 用服务端 HEX() 单独坐实，这里记写入侧编号。
		{name: "VARBINARY 含零字节", col: "VARBINARY(100)", in: []byte{0, 1, 2, 0xFE, 0xFF}, want: []byte{0, 1, 2, 0xFE, 0xFF}, knownBinary: "A-6"},
		{name: "BLOB 含反斜杠", col: "BLOB", in: []byte(`a\b`), want: []byte(`a\b`), knownBinary: "A-2a"},
		{name: "BLOB 空字节数组", col: "BLOB", in: []byte{}, want: []byte{}, knownBinary: "A-3"},
		{name: "BLOB 16个零", col: "BLOB", in: make([]byte, 16), want: make([]byte, 16), knownBinary: "A-6"},
		// 不含 0x00、不含反斜杠，但全是高位字节：两条路径写入后尾部都会多出垃圾字节（A-13，
		// TestRepro_BinaryParam 已用服务端 HEX() 坐实）；二进制路径读出时还会再叠加 A-10 的转义
		{name: "BLOB 普通字节", col: "BLOB", in: []byte{0xDE, 0xAD, 0xBE, 0xEF}, want: []byte{0xDE, 0xAD, 0xBE, 0xEF}, knownBinary: "A-13", knownText: "A-13"},

		// —— 布尔 ——
		{name: "BOOLEAN true", col: "BOOLEAN", in: true, want: true},
		{name: "BOOLEAN false", col: "BOOLEAN", in: false, want: false},

		// —— 时间（时区细节留给阶段 4，这里 DSN 固定 loc=UTC，值也用 UTC）——
		{name: "DATETIME", col: "DATETIME", in: ts(2024, 2, 29, 13, 45, 30, 0), want: ts(2024, 2, 29, 13, 45, 30, 0)},
		{name: "DATETIME6 微秒", col: "DATETIME(6)", in: ts(2024, 2, 29, 13, 45, 30, 123456000), want: ts(2024, 2, 29, 13, 45, 30, 123456000)},
		{name: "DATETIME 1970", col: "DATETIME", in: ts(1970, 1, 1, 0, 0, 0, 0), want: ts(1970, 1, 1, 0, 0, 0, 0)},
		{name: "DATE", col: "DATE", in: ts(2024, 2, 29, 0, 0, 0, 0), want: ts(2024, 2, 29, 0, 0, 0, 0)},

		// —— NULL 与 sql.Null* ——
		{name: "NULL 到 VARCHAR", col: "VARCHAR(10) NULL", in: nil, want: nil},
		{name: "NULL 到 INT", col: "INT NULL", in: nil, want: nil},
		{name: "NullString 有值", col: "VARCHAR(10)", in: sql.NullString{String: "x", Valid: true}, want: "x"},
		{name: "NullString 无值", col: "VARCHAR(10) NULL", in: sql.NullString{}, want: nil},
		{name: "NullInt64 有值", col: "BIGINT", in: sql.NullInt64{Int64: 7, Valid: true}, want: int64(7)},
	}

	// 文本路径：会被驱动加反斜杠的字符串一律归入 A-2b（见 main_test.go 的 textEscapeAffected）
	for i := range cases {
		if str, ok := cases[i].in.(string); ok && cases[i].knownText == "" && textEscapeAffected(str) {
			cases[i].knownText = "A-2b"
		}
	}

	// 两条路径：显式 Prepare（二进制） vs interpolateParams（文本）
	type path struct {
		name  string
		proto string
		knownID func(c paramCase) string
	}
	paths := []path{
		{"prepared_binary", ProtoBinary, func(c paramCase) string { return c.knownBinary }},
		{"interpolated_text", ProtoText, func(c paramCase) string { return c.knownText }},
	}

	for _, p := range paths {
		p := p
		t.Run(p.name, func(t *testing.T) {
			db := openDB(t, cfg.DSNWith(p.proto, "parseTime=true&loc=UTC"))

			for _, c := range cases {
				c := c
				t.Run(c.name, func(t *testing.T) {
					issue := p.knownID(c)
					report := func(format string, args ...any) {
						if issue != "" {
							known(t, issue, format, args...)
							return
						}
						diff(t, format, args...)
					}

					mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
					mustExec(t, db, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v "+c.col+")")
					t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

					// —— 写入 ——
					var res sql.Result
					var err error
					if p.proto == ProtoBinary {
						var st *sql.Stmt
						st, err = db.Prepare("INSERT INTO " + tbl + " (v) VALUES (?)")
						if err != nil {
							report("Prepare INSERT 失败: %v", err)
							return
						}
						defer st.Close()
						res, err = st.Exec(c.in)
					} else {
						res, err = db.Exec("INSERT INTO "+tbl+" (v) VALUES (?)", c.in)
					}
					if err != nil {
						report("写入失败: %v  (Go 类型 %T, 值 %v)", err, c.in, c.in)
						return
					}
					id, _ := res.LastInsertId()

					// —— 读出 ——
					var rows *sql.Rows
					if p.proto == ProtoBinary {
						st2, perr := db.Prepare("SELECT v FROM " + tbl + " WHERE id = ?")
						if perr != nil {
							report("Prepare SELECT 失败: %v", perr)
							return
						}
						defer st2.Close()
						rows, err = st2.Query(id)
					} else {
						rows, err = db.Query("SELECT v FROM "+tbl+" WHERE id = ?", id)
					}
					if err != nil {
						report("读取失败: %v", err)
						return
					}
					defer rows.Close()

					// 顺带记录列类型元数据，阶段 5 会用
					if cts, err := rows.ColumnTypes(); err == nil && len(cts) == 1 {
						ct := cts[0]
						nullable, _ := ct.Nullable()
						length, hasLen := ct.Length()
						observe(t, "列元数据 DatabaseTypeName=%s ScanType=%v Nullable=%v Length=%d(%v)",
							ct.DatabaseTypeName(), ct.ScanType(), nullable, length, hasLen)
					}

					if !rows.Next() {
						report("读不到刚写入的行 (rows.Err=%v)", rows.Err())
						return
					}

					// —— 比对 ——
					if c.want == nil {
						var got any
						if err := rows.Scan(&got); err != nil {
							report("Scan 失败: %v", err)
							return
						}
						if got != nil {
							report("期望 NULL，读出 %T %v", got, got)
						}
						return
					}

					target := reflect.New(reflect.TypeOf(c.want))
					if err := rows.Scan(target.Interface()); err != nil {
						report("Scan 到 %T 失败: %v", c.want, err)
						return
					}
					got := target.Elem().Interface()

					if !valuesEqual(got, c.want) {
						report("往返不一致: 写入 %T(%v) 读出 %T(%v) 期望 %v", c.in, describe(c.in), got, describe(got), describe(c.want))
						return
					}
					if issue != "" {
						t.Logf("注意：已立案问题 %s 本次未复现，确认是否已被修复", issue)
					}
				})
			}
		})
	}
}

func valuesEqual(got, want any) bool {
	switch w := want.(type) {
	case time.Time:
		g, ok := got.(time.Time)
		return ok && g.Equal(w)
	case []byte:
		g, ok := got.([]byte)
		// NULL 扫进 []byte 得到 nil，而 bytes.Equal(nil, []byte{}) 为 true，
		// 会把"存成了 NULL"误判成"空切片往返成功"（阶段 3 首轮就漏掉了一次）
		if !ok || (g == nil) != (w == nil) {
			return false
		}
		return bytes.Equal(g, w)
	case float64:
		g, ok := got.(float64)
		return ok && (g == w || (math.IsNaN(g) && math.IsNaN(w)))
	}
	return reflect.DeepEqual(got, want)
}

func describe(v any) string {
	switch x := v.(type) {
	case []byte:
		return fmt.Sprintf("%X", x)
	case string:
		if len(x) > 40 {
			return fmt.Sprintf("%q...(len=%d)", x[:40], len(x))
		}
		return fmt.Sprintf("%q", x)
	case time.Time:
		return x.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%v", v)
}

// ------------------------------------------------------------
// 结果集与复用
// ------------------------------------------------------------

// 部分读取后关闭 rows，再次执行同一 stmt 应正常（驱动需丢弃未读完的结果）
func TestStmt_PartialReadThenReuse(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupStmtTable(t, db)
		for i := 1; i <= 20; i++ {
			mustExec(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES (?, ?)", fmt.Sprintf("u%d", i), i)
		}

		st := mustPrepare(t, db, "SELECT id FROM "+stmtTable+" WHERE age > ? ORDER BY id")

		rows, err := st.Query(0)
		if err != nil {
			t.Fatalf("第一次 Query 失败: %v", err)
		}
		var first int64
		if !rows.Next() {
			t.Fatalf("第一次 Query 无数据")
		}
		_ = rows.Scan(&first)
		rows.Close() // 只读 1 行就关

		rows, err = st.Query(10)
		if err != nil {
			t.Fatalf("部分读取后第二次 Query 失败: %v", err)
		}
		var ids []int64
		for rows.Next() {
			var id int64
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		rows.Close()
		assertEq(t, "部分读取后再次执行的行数", len(ids), 10)
		if len(ids) > 0 {
			assertEq(t, "第二次结果第一行 id", ids[0], int64(11))
		}

		// 两个 rows 同时打开（database/sql 会从池里再拿一条连接）
		r1, err := st.Query(0)
		if err != nil {
			t.Fatalf("r1 失败: %v", err)
		}
		defer r1.Close()
		r2, err := st.Query(15)
		if err != nil {
			t.Fatalf("r1 未关闭时执行 r2 失败: %v", err)
		}
		defer r2.Close()
		n1, n2 := 0, 0
		for r1.Next() {
			n1++
		}
		for r2.Next() {
			n2++
		}
		assertEq(t, "r1 行数", n1, 20)
		assertEq(t, "r2 行数", n2, 5)
	})
}

// 多个 goroutine 共用同一个 *sql.Stmt：database/sql 会在每条连接上各自 Prepare 一次
func TestStmt_ConcurrentShared(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupStmtTable(t, db)
		db.SetMaxOpenConns(8)

		ins := mustPrepare(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES (?, ?)")
		sel := mustPrepare(t, db, "SELECT age FROM "+stmtTable+" WHERE name = ?")

		const workers, perWorker = 8, 20
		var wg sync.WaitGroup
		errs := make(chan error, workers*perWorker*2)

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < perWorker; i++ {
					name := fmt.Sprintf("w%d_%d", w, i)
					if _, err := ins.Exec(name, w*100+i); err != nil {
						errs <- fmt.Errorf("worker %d 第 %d 次 INSERT: %w", w, i, err)
						return
					}
					var age int64
					if err := sel.QueryRow(name).Scan(&age); err != nil {
						errs <- fmt.Errorf("worker %d 第 %d 次 SELECT: %w", w, i, err)
						return
					}
					if age != int64(w*100+i) {
						errs <- fmt.Errorf("worker %d 第 %d 次读回 %d, 期望 %d", w, i, age, w*100+i)
						return
					}
				}
			}(w)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			diff(t, "并发共用 Stmt: %v", err)
		}

		var cnt int64
		_ = db.QueryRow("SELECT COUNT(*) FROM " + stmtTable).Scan(&cnt)
		assertEq(t, "并发插入总行数", cnt, int64(workers*perWorker))
	})
}

// 事务内的预处理语句：tx.Prepare 与 tx.Stmt(dbStmt)
func TestStmt_InTransaction(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupStmtTable(t, db)

		// tx.Prepare
		tx, err := db.Begin()
		if err != nil {
			t.Fatalf("Begin 失败: %v", err)
		}
		st, err := tx.Prepare("INSERT INTO " + stmtTable + " (name, age) VALUES (?, ?)")
		if err != nil {
			t.Fatalf("tx.Prepare 失败: %v", err)
		}
		for i := 1; i <= 5; i++ {
			if _, err := st.Exec(fmt.Sprintf("tx%d", i), i); err != nil {
				t.Fatalf("事务内第 %d 次 Exec 失败: %v", i, err)
			}
		}
		st.Close()
		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit 失败: %v", err)
		}
		var cnt int64
		_ = db.QueryRow("SELECT COUNT(*) FROM " + stmtTable).Scan(&cnt)
		assertEq(t, "tx.Prepare 提交后行数", cnt, int64(5))

		// tx.Stmt：把 db 级别的 stmt 绑到事务连接上
		dbStmt := mustPrepare(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES (?, ?)")
		tx, _ = db.Begin()
		txStmt := tx.Stmt(dbStmt)
		if _, err := txStmt.Exec("rollback_me", 99); err != nil {
			t.Fatalf("tx.Stmt Exec 失败: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatalf("Rollback 失败: %v", err)
		}
		_ = db.QueryRow("SELECT COUNT(*) FROM " + stmtTable).Scan(&cnt)
		assertEq(t, "tx.Stmt 回滚后行数", cnt, int64(5))

		// 回滚之后 db 级别 stmt 仍应可用
		if _, err := dbStmt.Exec("after_rollback", 6); err != nil {
			diff(t, "事务回滚后 db 级 stmt 不可用: %v", err)
		}
	})
}

// Prepare/Close 大量循环，以及同时打开大量 stmt：检查服务端语句句柄的分配与回收
func TestStmt_ManyHandles(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupStmtTable(t, db)
		mustExec(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES ('a', 1)")

		// 顺序 Prepare → 执行 → Close，500 次
		start := time.Now()
		for i := 0; i < 500; i++ {
			st, err := db.Prepare("SELECT age FROM " + stmtTable + " WHERE id = ?")
			if err != nil {
				t.Fatalf("第 %d 次 Prepare 失败: %v", i+1, err)
			}
			var age int64
			if err := st.QueryRow(1).Scan(&age); err != nil {
				st.Close()
				t.Fatalf("第 %d 次执行失败: %v", i+1, err)
			}
			st.Close()
		}
		observe(t, "Prepare→Execute→Close 500 次耗时 %v", time.Since(start))

		// 同时打开 200 个不关，再一起关
		db.SetMaxOpenConns(1) // 强制都落在同一条连接上，句柄数才有意义
		stmts := make([]*sql.Stmt, 0, 200)
		for i := 0; i < 200; i++ {
			st, err := db.Prepare(fmt.Sprintf("SELECT age FROM %s WHERE id = ? /* %d */", stmtTable, i))
			if err != nil {
				diff(t, "同一连接上第 %d 个未关闭的 Prepare 失败: %v", i+1, err)
				break
			}
			stmts = append(stmts, st)
		}
		observe(t, "同一连接上同时打开了 %d 个预处理语句", len(stmts))
		// 全部执行一遍再关
		for i, st := range stmts {
			var age int64
			if err := st.QueryRow(1).Scan(&age); err != nil {
				diff(t, "第 %d 个同时打开的 stmt 执行失败: %v", i, err)
				break
			}
		}
		for _, st := range stmts {
			st.Close()
		}
		// 关完后连接应仍正常
		var one int
		if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
			diff(t, "关闭 200 个 stmt 后连接异常: %v", err)
		}
	})
}

// ------------------------------------------------------------
// 大参数：COM_STMT_SEND_LONG_DATA 路径
// ------------------------------------------------------------

// go-sql-driver 的规则：单个参数长度超过 maxAllowedPacket/(参数个数+1) 时，
// 改用 COM_STMT_SEND_LONG_DATA 分块发送。dolphin 实现了这条命令，但阶段 2 没碰到过。
//
//   inline   ：驱动默认 maxAllowedPacket=64MB → 阈值 32MB，下面的尺寸都走 EXECUTE 内联
//   longdata ：maxAllowedPacket=0 → 取服务端 @@max_allowed_packet=4MB → 阈值 2MB，
//              3MB 以上走 SEND_LONG_DATA
//
// 文本路径不受 SEND_LONG_DATA 影响，只受驱动"包太大"检查影响；两边对照看。
//
// 7.0.0-LTS 实测：inline 模式四个尺寸两条协议都能往返（含 17MB 的多包发送）；
// longdata 模式仍报 512（A-5）。文本协议在 maxAllowedPacket=0 下拼好的 SQL 超过 4MB 时，
// 驱动会退回预处理语句，同样走到 SEND_LONG_DATA，所以 text_longdata 的 5MB / 17MB 也记 A-5。
func TestStmt_LargeParam(t *testing.T) {
	const tbl = "t_stmt_large"
	sizes := []struct {
		name   string
		n      int
		mustOK bool
	}{
		{"1MB", 1 << 20, true},
		{"3MB", 3 << 20, true},
		{"5MB", 5 << 20, false},  // 超过服务端上报的 4MB，看它是否真限制
		{"17MB", 17 << 20, false}, // 超过 MySQL 单包 16MB，驱动会拆包，看 dolphin 能否拼回
	}
	modes := []struct{ name, extra string }{
		{"inline", ""},
		{"longdata", "maxAllowedPacket=0"},
	}

	for _, proto := range AllProtos {
		for _, m := range modes {
			proto, m := proto, m
			t.Run(proto+"_"+m.name, func(t *testing.T) {
				db := openDB(t, cfg.DSNWith(proto, m.extra))
				mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
				mustExec(t, db, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v LONGTEXT)")
				t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

				for _, sz := range sizes {
					sz := sz
					t.Run(sz.name, func(t *testing.T) {
						// 内容带位置标记，截断或错位能看出来
						var b strings.Builder
						b.Grow(sz.n)
						for b.Len() < sz.n {
							fmt.Fprintf(&b, "[%08d]", b.Len())
						}
						payload := b.String()[:sz.n]

						start := time.Now()
						var res sql.Result
						var err error
						if proto == ProtoBinary {
							st, perr := db.Prepare("INSERT INTO " + tbl + " (v) VALUES (?)")
							if perr != nil {
								t.Fatalf("Prepare 失败: %v", perr)
							}
							defer st.Close()
							res, err = st.Exec(payload)
						} else {
							res, err = db.Exec("INSERT INTO "+tbl+" (v) VALUES (?)", payload)
						}
						if err != nil {
							// Error 512 "insufficient data left in message"：
							// dolphin 无法重组 COM_STMT_SEND_LONG_DATA 分块传来的参数，已立案 A-5。
							// 7.0.0-RC3 上 inline 模式的 17MB（EXECUTE / COM_QUERY 被驱动拆成多包）也会失败，
							// 7.0.0-LTS 不再复现，所以 inline 模式下任何尺寸写入失败都按新差异处理。
							code, _, _ := mysqlErrCode(err)
							switch {
							case code == 512 && m.name == "longdata":
								known(t, "A-5", "%s 写入失败(%s): %v", sz.name, m.name, err)
							case sz.mustOK || m.name == "inline":
								diff(t, "%s 写入失败(%s): %v", sz.name, m.name, err)
							default:
								observe(t, "%s 写入失败(%s): %v", sz.name, m.name, err)
							}
							return
						}
						id, _ := res.LastInsertId()
						wrote := time.Since(start)

						var got string
						if err := db.QueryRow("SELECT v FROM "+tbl+" WHERE id = ?", id).Scan(&got); err != nil {
							diff(t, "%s 读取失败: %v", sz.name, err)
							return
						}
						switch {
						case len(got) != len(payload):
							diff(t, "%s 长度不符: 写 %d 读 %d", sz.name, len(payload), len(got))
						case got != payload:
							diff(t, "%s 内容不符（长度一致）", sz.name)
						default:
							observe(t, "%s 往返一致，写入 %v，总计 %v", sz.name, wrote, time.Since(start))
						}
					})
				}
			})
		}
	}
}

// ------------------------------------------------------------
// 错误处理
// ------------------------------------------------------------

func TestStmt_Errors(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			// Prepare 阶段的错误
			t.Run("Prepare语法错误", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				_, err := db.Prepare("SELEC ?")
				if err == nil {
					diff(t, "语法错误的 Prepare 居然成功")
					return
				}
				code, msg, _ := mysqlErrCode(err)
				observe(t, "Prepare 语法错误: code=%d msg=%q (MySQL 为 1064)", code, msg)
				var one int
				if err := db.QueryRow("SELECT 1").Scan(&one); err != nil || one != 1 {
					diff(t, "Prepare 报错后连接异常: err=%v one=%d", err, one)
				}
			})

			t.Run("Prepare表不存在", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				_, err := db.Prepare("SELECT * FROM no_such_table_xyz WHERE id = ?")
				if err == nil {
					// MySQL 在 PREPARE 阶段就会报 1146；如果这里没报，看 Execute 时报不报
					observe(t, "表不存在的 Prepare 成功了（MySQL 在 PREPARE 阶段即报 1146）")
					return
				}
				code, msg, _ := mysqlErrCode(err)
				observe(t, "Prepare 表不存在: code=%d msg=%q (MySQL 为 1146)", code, msg)
			})

			// 驱动侧的错误
			t.Run("参数个数不符", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				setupStmtTable(t, db)
				st := mustPrepare(t, db, "SELECT id FROM "+stmtTable+" WHERE id = ?")
				if _, err := st.Query(1, 2); err == nil {
					diff(t, "参数多给一个居然成功")
				} else {
					observe(t, "参数多给: %v", err)
				}
				if _, err := st.Query(); err == nil {
					diff(t, "参数少给居然成功")
				} else {
					observe(t, "参数少给: %v", err)
				}
				// stmt 应仍可用
				var id int64
				if err := st.QueryRow(1).Scan(&id); err != nil && err != sql.ErrNoRows {
					diff(t, "参数个数错误之后 stmt 不可用: %v", err)
				}
			})

			t.Run("关闭后使用", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				setupStmtTable(t, db)
				st, err := db.Prepare("SELECT id FROM " + stmtTable + " WHERE id = ?")
				if err != nil {
					t.Fatalf("Prepare 失败: %v", err)
				}
				st.Close()
				if _, err := st.Query(1); err == nil {
					diff(t, "Close 后的 stmt 居然还能执行")
				} else {
					observe(t, "Close 后执行: %v", err)
				}
				var one int
				if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
					diff(t, "Close 后误用 stmt 导致连接异常: %v", err)
				}
			})

			// Execute 阶段的错误 —— 这是 A-1 的触发点
			t.Run("Execute约束冲突", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				setupStmtTable(t, db)
				mustExec(t, db, "INSERT INTO "+stmtTable+" (id, name) VALUES (1, 'seed')")
				st := mustPrepare(t, db, "INSERT INTO "+stmtTable+" (id, name) VALUES (?, ?)")

				_, err := st.Exec(1, "dup")
				if err == nil {
					diff(t, "主键冲突的 Execute 居然成功")
					return
				}
				code, msg, _ := mysqlErrCode(err)
				observe(t, "Execute 主键冲突: code=%d msg=%q (MySQL 为 1062)", code, msg)

				// 同一 stmt 再执行一次正常的：预处理路径应不受影响
				if _, err := st.Exec(2, "ok"); err != nil {
					diff(t, "Execute 报错后同一 stmt 再次执行失败: %v", err)
				}
				// 文本查询：A-1 已立案
				var name string
				switch qerr := db.QueryRow("SELECT name FROM " + stmtTable + " WHERE id = 1").Scan(&name); {
				case qerr != nil:
					known(t, "A-1", "Execute 报错后文本查询失败: %v", qerr)
				case name != "seed":
					known(t, "A-1", "Execute 报错后文本查询返回错误数据: %q", name)
				}
			})

			t.Run("Context取消后复用", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				setupStmtTable(t, db)
				mustExec(t, db, "INSERT INTO "+stmtTable+" (name, age) VALUES ('a', 1)")
				st := mustPrepare(t, db, "SELECT age FROM "+stmtTable+" WHERE id = ?")

				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if _, err := st.QueryContext(ctx, 1); err == nil {
					diff(t, "已取消的 context 仍执行成功")
				}
				var age int64
				if err := st.QueryRow(1).Scan(&age); err != nil {
					diff(t, "context 取消后 stmt 不可用: %v", err)
				} else {
					assertEq(t, "context 取消后 stmt 复用", age, int64(1))
				}
			})
		})
	}
}
