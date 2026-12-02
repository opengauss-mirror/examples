package gausstest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// ============================================================
// 规避方法补测（《问题总结》第六节）。不属于测试矩阵，单独运行：
//
//   ./run_tests.sh TestWorkaround
//
// 《问题总结》里有几条规避方法是根据问题机制推出来的，写进指导文档之前要实测一遍。
// 本文件全部用 observe 记录（结论行以 ✓ / ✗ 开头），不判失败：
// 这里要回答的是"这个办法管不管用"，不管用只是换一个办法，不算新缺陷。
//
//   TestWorkaround_BinaryViaHex           二进制数据用 UNHEX(?) 写入、HEX(col) 读出   A-2a / A-6 / A-10 / A-13
//   TestWorkaround_BinaryViaBase64        二进制数据 Base64 后存 VARCHAR              同上
//   TestWorkaround_A13Scope               A-13 的触发范围：合法 UTF-8 高位字节 / 非法字节
//   TestWorkaround_EmptyStringInWhere     空串参数用在 WHERE 里                        A-3
//   TestWorkaround_TimeAsChar             TIME 列转成字符串或秒数再读                  A-7
//   TestWorkaround_PreparedAfterExecError 报错后只走带参数的查询，能否避开空值        A-1
//   TestWorkaround_InfoSchemaColumns      information_schema.columns 的可空、类型信息  B-17 / B-20
//
// 第六节另外两条不在这里：
//   - 超出 int64 的 uint64 按字符串传参：A-4 在 7.0.0-LTS 不再复现，不需要规避
//   - SAVEPOINT 实现语句级回滚：TestTx_ErrorHandling 的"SAVEPOINT恢复"子用例已经覆盖
// ============================================================

// waSample 是一份二进制样本
type waSample struct {
	name string
	data []byte
}

// waSamples 返回补测用的二进制样本，合起来覆盖了 A-2a（反斜杠）、A-6（0x00）、A-13（高位字节）的全部触发条件
func waSamples() []waSample {
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	return []waSample{
		{"反斜杠序列", []byte(`a\b\n\\'`)},
		{"含零字节", []byte{1, 0, 2, 0}},
		{"高位字节", []byte{0xDE, 0xAD, 0xBE, 0xEF}},
		{"0x00到0xFF各一个", all},
		{"4KB混合", bytes.Repeat(all, 16)},
	}
}

// waShort 把很长的十六进制串截短，免得日志刷屏
func waShort(s string) string {
	if len(s) > 48 {
		return fmt.Sprintf("%s…(共 %d 字符)", s[:48], len(s))
	}
	return s
}

// waNull 把可空的字符串列打印成 NULL 或它的值
func waNull(v sql.NullString) string {
	if !v.Valid {
		return "NULL"
	}
	return v.String
}

// waKind 给一段字节分类：纯 ASCII / 合法 UTF-8（含高位字节）/ 非法 UTF-8
func waKind(b []byte) string {
	high := false
	for _, c := range b {
		if c >= 0x80 {
			high = true
			break
		}
	}
	if !high {
		return "纯ASCII"
	}
	if utf8.Valid(b) {
		return "合法UTF-8"
	}
	return "非法UTF-8"
}

// ------------------------------------------------------------
// 二进制数据：UNHEX(?) 写入 + HEX(col) 读出
// ------------------------------------------------------------

// 参数传的是十六进制字符串（纯 ASCII），由服务端 UNHEX 还原成字节；读的时候让服务端 HEX 成字符串再传回来。
// 这样线路上来回走的都是纯 ASCII，按机制应该能同时绕开 A-2a / A-6 / A-13（写入）和 A-10（读取）。
func TestWorkaround_BinaryViaHex(t *testing.T) {
	const tbl = "t_wa_hex"
	cols := []struct{ name, def string }{
		{"BLOB", "BLOB"},
		{"VARBINARY", "VARBINARY(5000)"},
	}

	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := openDB(t, cfg.DSN(proto))
			for _, col := range cols {
				col := col
				t.Run(col.name, func(t *testing.T) {
					mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
					mustExec(t, db, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v "+col.def+")")
					t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

					ok, total := 0, 0
					for _, s := range waSamples() {
						total++
						want := fmt.Sprintf("%X", s.data)

						res, err := db.Exec("INSERT INTO "+tbl+" (v) VALUES (UNHEX(?))", want)
						if err != nil {
							observe(t, "✗ %s（%d 字节）UNHEX(?) 写入报错: %v", s.name, len(s.data), err)
							continue
						}
						id, _ := res.LastInsertId()

						var got sql.NullString
						if err := db.QueryRow("SELECT HEX(v) FROM "+tbl+" WHERE id = ?", id).Scan(&got); err != nil {
							observe(t, "✗ %s（%d 字节）SELECT HEX(v) 读取报错: %v", s.name, len(s.data), err)
							continue
						}
						switch {
						case !got.Valid:
							observe(t, "✗ %s（%d 字节）读回 NULL", s.name, len(s.data))
						case !strings.EqualFold(got.String, want):
							observe(t, "✗ %s（%d 字节）往返不一致: 期望 %s，读出 %s", s.name, len(s.data), waShort(want), waShort(got.String))
						default:
							ok++
							observe(t, "✓ %s（%d 字节）往返一致", s.name, len(s.data))
						}
					}
					observe(t, "小结 [%s / %s]: UNHEX(?) 写入 + HEX(v) 读出，%d/%d 个样本往返一致", proto, col.name, ok, total)
				})
			}
		})
	}
}

// ------------------------------------------------------------
// 二进制数据：Base64 后存 VARCHAR
// ------------------------------------------------------------

// Base64 的字符集是 A-Z a-z 0-9 + / =，不含反斜杠、引号、0x00 和高位字节，
// 存进 VARCHAR 后两条协议都不该再碰到参数编码和结果集编码的问题。
func TestWorkaround_BinaryViaBase64(t *testing.T) {
	const tbl = "t_wa_b64"

	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := openDB(t, cfg.DSN(proto))
			mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
			mustExec(t, db, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v VARCHAR(8000))")
			t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

			ok, total := 0, 0
			for _, s := range waSamples() {
				total++
				enc := base64.StdEncoding.EncodeToString(s.data)

				res, err := db.Exec("INSERT INTO "+tbl+" (v) VALUES (?)", enc)
				if err != nil {
					observe(t, "✗ %s（%d 字节）写入报错: %v", s.name, len(s.data), err)
					continue
				}
				id, _ := res.LastInsertId()

				var got sql.NullString
				if err := db.QueryRow("SELECT v FROM "+tbl+" WHERE id = ?", id).Scan(&got); err != nil {
					observe(t, "✗ %s（%d 字节）读取报错: %v", s.name, len(s.data), err)
					continue
				}
				dec, derr := base64.StdEncoding.DecodeString(got.String)
				switch {
				case !got.Valid:
					observe(t, "✗ %s（%d 字节）读回 NULL", s.name, len(s.data))
				case derr != nil:
					observe(t, "✗ %s（%d 字节）读出的内容不是合法 Base64: %v", s.name, len(s.data), derr)
				case !bytes.Equal(dec, s.data):
					observe(t, "✗ %s（%d 字节）解码后与原数据不一致（读出 %d 字节）", s.name, len(s.data), len(dec))
				default:
					ok++
					observe(t, "✓ %s（%d 字节）往返一致", s.name, len(s.data))
				}
			}
			observe(t, "小结 [%s]: Base64 存 VARCHAR，%d/%d 个样本往返一致", proto, ok, total)
		})
	}
}

// ------------------------------------------------------------
// A-13 的触发范围
// ------------------------------------------------------------

// A-13：DE AD BE EF 经参数写入 BLOB 后尾部多出垃圾字节。这四个字节既是"高位字节"，也"不是合法的 UTF-8"，
// 分不清触发条件是哪一个。这里把两类分开各写几条，每条每种协议写 3 次（垃圾字节不固定，多写几次看是否稳定出现），
// 统一用文本协议读服务端 HEX() 核对实际存进去的内容。
// 样本都不含反斜杠和 0x00，排除 A-2a / A-6 的干扰。
func TestWorkaround_A13Scope(t *testing.T) {
	const tbl = "t_wa_a13"
	const repeat = 3

	samples := []waSample{
		{"abc", []byte("abc")},
		{"0x7F", []byte{0x7F}},
		{"中", []byte("中")},
		{"é", []byte("é")},
		{"😀", []byte("😀")},
		{"A中B", []byte("A中B")},
		{"FF", []byte{0xFF}},
		{"80", []byte{0x80}},
		{"C3(缺后续字节)", []byte{0xC3}},
		{"DEADBEEF", []byte{0xDE, 0xAD, 0xBE, 0xEF}},
		{"A_FF_B", []byte{'A', 0xFF, 'B'}},
	}

	reader := openDB(t, cfg.DSN(ProtoText))
	binDB := openDB(t, cfg.DSN(ProtoBinary))
	txtDB := openDB(t, cfg.DSN(ProtoText))

	// writeOnce 写一次并读回服务端 HEX：正确返回 "✓"，否则返回实际存进去的内容（或报错信息）
	writeOnce := func(db *sql.DB, data []byte) string {
		res, err := db.Exec("INSERT INTO "+tbl+" (v) VALUES (?)", data)
		if err != nil {
			return "写入报错: " + err.Error()
		}
		id, _ := res.LastInsertId()
		var h sql.NullString
		if err := reader.QueryRow("SELECT HEX(v) FROM "+tbl+" WHERE id = ?", id).Scan(&h); err != nil {
			return "读回报错: " + err.Error()
		}
		if !h.Valid {
			return "NULL"
		}
		if strings.EqualFold(h.String, fmt.Sprintf("%X", data)) {
			return "✓"
		}
		return h.String
	}

	cols := []struct{ name, def string }{
		{"BLOB", "BLOB"},
		{"VARBINARY", "VARBINARY(64)"},
	}
	for _, col := range cols {
		col := col
		t.Run(col.name, func(t *testing.T) {
			mustExec(t, binDB, "DROP TABLE IF EXISTS "+tbl)
			mustExec(t, binDB, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v "+col.def+")")
			t.Cleanup(func() { _, _ = binDB.Exec("DROP TABLE IF EXISTS " + tbl) })

			okCount := map[string]int{}
			allCount := map[string]int{}
			tally := func(kind, proto, verdict string) {
				key := kind + "/" + proto
				allCount[key]++
				if verdict == "✓" {
					okCount[key]++
				}
			}

			for _, s := range samples {
				kind := waKind(s.data)
				var bin, txt []string
				for i := 0; i < repeat; i++ {
					v := writeOnce(binDB, s.data)
					bin = append(bin, v)
					tally(kind, ProtoBinary, v)

					v = writeOnce(txtDB, s.data)
					txt = append(txt, v)
					tally(kind, ProtoText, v)
				}
				observe(t, "%-16s %-10s 期望HEX=%-10X binary写入%v  text写入%v", s.name, kind, s.data, bin, txt)
			}

			for _, kind := range []string{"纯ASCII", "合法UTF-8", "非法UTF-8"} {
				for _, proto := range AllProtos {
					key := kind + "/" + proto
					observe(t, "小结 [%s] %s，%s 写入: %d/%d 次正确", col.name, kind, proto, okCount[key], allCount[key])
				}
			}
		})
	}
}

// ------------------------------------------------------------
// 空串参数用在 WHERE 里（A-3）
// ------------------------------------------------------------

// A-3：带参数写入 "" 会存成 NULL。如果参数在 WHERE 里也被当成 NULL，
// name = ? 传 "" 就等价于 name = NULL，一行都匹配不到，而且不报错。
// 表里的数据全部用字面量写入（不经过参数编码）：一行空串、一行 NULL、一行 'x'。
func TestWorkaround_EmptyStringInWhere(t *testing.T) {
	const tbl = "t_wa_empty"
	const tblW = "t_wa_empty_w"

	setup := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, setup, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, setup, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, name VARCHAR(20) NULL)")
	mustExec(t, setup, "INSERT INTO "+tbl+" VALUES (1, ''), (2, NULL), (3, 'x')")
	mustExec(t, setup, "DROP TABLE IF EXISTS "+tblW)
	mustExec(t, setup, "CREATE TABLE "+tblW+" (id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(20) NULL)")
	t.Cleanup(func() {
		_, _ = setup.Exec("DROP TABLE IF EXISTS " + tbl)
		_, _ = setup.Exec("DROP TABLE IF EXISTS " + tblW)
	})

	// count 执行一条 SELECT COUNT(*)，返回行数的文本；出错时返回报错信息
	count := func(db *sql.DB, query string, args ...any) string {
		var n int64
		if err := db.QueryRow(query, args...).Scan(&n); err != nil {
			return "报错: " + err.Error()
		}
		return fmt.Sprintf("%d", n)
	}

	// 对照：不带参数，先确认表里确实是"一行空串、一行 NULL、一行 x"
	observe(t, "对照（字面量，无参数）: name = '' 命中 %s 行（应为 1）；name IS NULL 命中 %s 行（应为 1）",
		count(setup, "SELECT COUNT(*) FROM "+tbl+" WHERE name = ''"),
		count(setup, "SELECT COUNT(*) FROM "+tbl+" WHERE name IS NULL"))

	probes := []struct {
		name  string
		where string
		arg   any
		want  string // MySQL 的结果
	}{
		{`name = ?，参数 ""`, "name = ?", "", "1"},
		{`name = ?，参数 []byte{}`, "name = ?", []byte{}, "1"},
		{`name <> ?，参数 ""`, "name <> ?", "", "1"},
		{`name = ?，参数 "x"（对照）`, "name = ?", "x", "1"},
		{`name = COALESCE(?, '')，参数 ""（候选规避）`, "name = COALESCE(?, '')", "", "1"},
	}

	reader := openDB(t, cfg.DSN(ProtoText))

	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := openDB(t, cfg.DSN(proto))
			for _, p := range probes {
				got := count(db, "SELECT COUNT(*) FROM "+tbl+" WHERE "+p.where, p.arg)
				mark := "✓"
				if got != p.want {
					mark = "✗"
				}
				observe(t, "%s WHERE %s → 命中 %s 行（MySQL 为 %s）", mark, p.name, got, p.want)
			}

			// 写入侧的候选规避：INSERT 时用 COALESCE(?, '') 包一层，看空串能不能存成空串。
			// 注意这种写法会把真正的 NULL 参数也变成空串，只适合本来就不允许 NULL 的列。
			res, err := db.Exec("INSERT INTO "+tblW+" (name) VALUES (COALESCE(?, ''))", "")
			if err != nil {
				observe(t, "✗ INSERT ... VALUES (COALESCE(?, ''))，参数 \"\"：写入报错: %v", err)
				return
			}
			id, _ := res.LastInsertId()
			var isNull bool
			if err := reader.QueryRow("SELECT (name IS NULL) FROM "+tblW+" WHERE id = ?", id).Scan(&isNull); err != nil {
				observe(t, "✗ INSERT ... VALUES (COALESCE(?, ''))，参数 \"\"：读回报错: %v", err)
				return
			}
			if isNull {
				observe(t, "✗ INSERT ... VALUES (COALESCE(?, ''))，参数 \"\"：存进去的仍是 NULL")
			} else {
				observe(t, "✓ INSERT ... VALUES (COALESCE(?, ''))，参数 \"\"：存成了空串（不是 NULL）")
			}
		})
	}
}

// ------------------------------------------------------------
// TIME 列转成字符串或秒数再读（A-7）
// ------------------------------------------------------------

// A-7：二进制协议直接读 TIME 列，负值让驱动 panic、超过 255 小时回绕、零值带负号。
// 规避思路是不让服务端按 TIME 类型编码，在 SQL 里先转成别的类型：
//   CAST(dur AS CHAR)  转成字符串
//   TIME_TO_SEC(dur)   转成秒数（整数）
// 两种都走二进制协议（Prepare + Query）读，和 A-7 的触发路径相同。
func TestWorkaround_TimeAsChar(t *testing.T) {
	const tbl = "t_wa_time"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, dur TIME)")
	mustExec(t, db, "INSERT INTO "+tbl+" VALUES (1, '-01:02:03'), (2, '-12:30:00'), (3, '838:59:59'), (4, '00:00:00'), (5, '13:45:30')")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	stored := []struct {
		id   int64
		lit  string // 存进去的值，也是 CAST(dur AS CHAR) 的期望结果
		secs string // TIME_TO_SEC(dur) 的期望结果
	}{
		{1, "-01:02:03", "-3723"},
		{2, "-12:30:00", "-45000"},
		{3, "838:59:59", "3020399"},
		{4, "00:00:00", "0"},
		{5, "13:45:30", "49530"},
	}
	exprs := []struct {
		name, expr string
		wantSecs   bool
	}{
		{"CAST_AS_CHAR", "CAST(dur AS CHAR)", false},
		{"TIME_TO_SEC", "TIME_TO_SEC(dur)", true},
	}

	// readOne 走二进制协议读一个值；驱动解析时如果 panic（A-7 的负值就是这样），转成 error
	readOne := func(st *sql.Stmt, id int64) (got sql.NullString, err error) {
		defer guardPanic(&err)
		err = st.QueryRow(id).Scan(&got)
		return got, err
	}

	for _, e := range exprs {
		e := e
		t.Run(e.name, func(t *testing.T) {
			st, err := db.Prepare("SELECT " + e.expr + " FROM " + tbl + " WHERE id = ?")
			if err != nil {
				observe(t, "✗ Prepare 失败（服务端可能不支持 %s）: %v", e.expr, err)
				return
			}
			defer st.Close()

			ok := 0
			for _, r := range stored {
				want := r.lit
				if e.wantSecs {
					want = r.secs
				}
				got, rerr := readOne(st, r.id)
				switch {
				case rerr != nil:
					observe(t, "✗ 存 '%s'，%s 读取报错: %v", r.lit, e.expr, rerr)
				case !got.Valid:
					observe(t, "✗ 存 '%s'，%s 读出 NULL，期望 %q", r.lit, e.expr, want)
				case got.String != want:
					observe(t, "✗ 存 '%s'，%s 读出 %q，期望 %q", r.lit, e.expr, got.String, want)
				default:
					ok++
					observe(t, "✓ 存 '%s'，%s 读出 %q", r.lit, e.expr, got.String)
				}
			}
			observe(t, "小结 [%s]: 二进制协议下 %d/%d 个值读出正确", e.expr, ok, len(stored))
		})
	}
}

// ------------------------------------------------------------
// 报错后只走带参数的查询（A-1）
// ------------------------------------------------------------

// A-1：带参数的语句在执行阶段报错后，同一条连接上不带参数的查询会静默返回空值。
// 已有用例（TestRepro_ErrorPoisonsConn）是先做两次无参查询、再做带参查询，
// 没有直接回答"报错之后如果只发带参数的查询，会不会也读到空值"。这里补上，并配一组对照：
//   对照  报错 → 无参查询 ×2                 预期复现 A-1（证明这一轮确实触发了）
//   规避  报错 → 带参查询 ×3 → 无参查询 ×1   带参查询应全部正确
//   规避  连续报错 3 次 → 带参查询 ×2
// 每个子用例用独立的单连接池，并固定在同一条物理连接上操作。
func TestWorkaround_PreparedAfterExecError(t *testing.T) {
	const tbl = "t_wa_a1"
	ctx := context.Background()

	setup := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, setup, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, setup, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, name VARCHAR(50) NOT NULL)")
	mustExec(t, setup, "INSERT INTO "+tbl+" (id, name) VALUES (1, 'seed')")
	t.Cleanup(func() { _, _ = setup.Exec("DROP TABLE IF EXISTS " + tbl) })

	// newConn 开一个独立的单连接池，并取出其中唯一的那条物理连接
	newConn := func(t *testing.T) *sql.Conn {
		t.Helper()
		db := openIsolatedDB(t, cfg.DSN(ProtoBinary))
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatalf("取连接失败: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	// trigger 触发 A-1：带参数的 INSERT 主键冲突，错在 EXECUTE 阶段
	trigger := func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "INSERT INTO "+tbl+" (id, name) VALUES (?, ?)", 1, "dup")
		return err
	}
	verdict := func(got sql.NullString, err error) string {
		if err != nil {
			return "✗ 报错: " + err.Error()
		}
		if got.String != "seed" {
			return fmt.Sprintf("✗ 返回 %q（应为 \"seed\"）", got.String)
		}
		return "✓ 返回 \"seed\""
	}
	noArg := func(conn *sql.Conn) string {
		var v sql.NullString
		err := conn.QueryRowContext(ctx, "SELECT name FROM "+tbl+" WHERE id = 1").Scan(&v)
		return verdict(v, err)
	}
	withArg := func(conn *sql.Conn) string {
		var v sql.NullString
		err := conn.QueryRowContext(ctx, "SELECT name FROM "+tbl+" WHERE id = ?", 1).Scan(&v)
		return verdict(v, err)
	}

	t.Run("对照_报错后直接无参查询", func(t *testing.T) {
		conn := newConn(t)
		observe(t, "触发语句（带参数的主键冲突）返回: %v", trigger(conn))
		observe(t, "报错后第 1 次无参查询: %s", noArg(conn))
		observe(t, "报错后第 2 次无参查询: %s", noArg(conn))
	})

	t.Run("规避_报错后只走带参查询", func(t *testing.T) {
		conn := newConn(t)
		observe(t, "触发语句（带参数的主键冲突）返回: %v", trigger(conn))
		for i := 1; i <= 3; i++ {
			observe(t, "报错后第 %d 次带参查询: %s", i, withArg(conn))
		}
		observe(t, "带参查询之后再做一次无参查询: %s", noArg(conn))
	})

	t.Run("规避_连续三次报错后带参查询", func(t *testing.T) {
		conn := newConn(t)
		for i := 1; i <= 3; i++ {
			observe(t, "第 %d 次触发返回: %v", i, trigger(conn))
		}
		observe(t, "连续报错后第 1 次带参查询: %s", withArg(conn))
		observe(t, "连续报错后第 2 次带参查询: %s", withArg(conn))
	})
}

// ------------------------------------------------------------
// information_schema.columns 的可空、类型信息（B-17 / B-20）
// ------------------------------------------------------------

// B-17 / B-20：驱动从结果集拿到的列元数据不可靠（全部报可空、类型名和精度不准）。
// 《问题总结》建议"需要准确信息时查 information_schema.columns"，这里核对它到底准不准：
// 挑 B-17 / B-20 里出问题的那些类型建一张表，NOT NULL 和可空交替，逐列对照。
// 查询不带参数（走文本协议），避开 A-10 对结果的影响；表名必须小写（B-21）。
func TestWorkaround_InfoSchemaColumns(t *testing.T) {
	const tbl = "t_wa_meta"
	cols := []struct {
		name, def    string
		notNull      bool
		mysqlType    string // MySQL 的 data_type
		mysqlColType string // MySQL 的 column_type
	}{
		{"c_mint", "MEDIUMINT NOT NULL", true, "mediumint", "mediumint"},
		{"c_uint", "INT UNSIGNED NULL", false, "int", "int unsigned"},
		{"c_dec", "DECIMAL(10,2) NOT NULL", true, "decimal", "decimal(10,2)"},
		{"c_dec2", "DECIMAL(20,6) NULL", false, "decimal", "decimal(20,6)"},
		{"c_vc", "VARCHAR(50) NOT NULL", true, "varchar", "varchar(50)"},
		{"c_ttext", "TINYTEXT NULL", false, "tinytext", "tinytext"},
		{"c_text", "TEXT NOT NULL", true, "text", "text"},
		{"c_mtext", "MEDIUMTEXT NULL", false, "mediumtext", "mediumtext"},
		{"c_ltext", "LONGTEXT NOT NULL", true, "longtext", "longtext"},
		{"c_tblob", "TINYBLOB NULL", false, "tinyblob", "tinyblob"},
		{"c_blob", "BLOB NOT NULL", true, "blob", "blob"},
		{"c_mblob", "MEDIUMBLOB NULL", false, "mediumblob", "mediumblob"},
		{"c_lblob", "LONGBLOB NOT NULL", true, "longblob", "longblob"},
		{"c_enum", "ENUM('a','b') NULL", false, "enum", "enum('a','b')"},
		{"c_set", "SET('x','y') NOT NULL", true, "set", "set('x','y')"},
	}

	db := openDB(t, cfg.DSN(ProtoBinary))
	defs := make([]string, 0, len(cols))
	for _, c := range cols {
		defs = append(defs, c.name+" "+c.def)
	}
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, "+strings.Join(defs, ", ")+")")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	rows, err := db.Query("SELECT column_name, data_type, column_type, is_nullable, numeric_precision, numeric_scale " +
		"FROM information_schema.columns WHERE table_name = '" + tbl + "' ORDER BY ordinal_position")
	if err != nil {
		observe(t, "✗ 查询 information_schema.columns 失败: %v", err)
		return
	}
	defer rows.Close()

	type colInfo struct {
		dataType, colType, nullable, prec, scale sql.NullString
	}
	got := map[string]colInfo{}
	for rows.Next() {
		var name sql.NullString
		var r colInfo
		if err := rows.Scan(&name, &r.dataType, &r.colType, &r.nullable, &r.prec, &r.scale); err != nil {
			observe(t, "✗ 读取一行失败: %v", err)
			return
		}
		got[strings.ToLower(name.String)] = r
	}
	if err := rows.Err(); err != nil {
		observe(t, "✗ 结果集读取中断: %v", err)
	}

	nullOK, typeOK := 0, 0
	for _, c := range cols {
		r, found := got[c.name]
		if !found {
			observe(t, "✗ %-8s information_schema.columns 里没有这一列", c.name)
			continue
		}
		wantNull := "YES"
		if c.notNull {
			wantNull = "NO"
		}
		nullMark, typeMark := "✗", "✗"
		if strings.EqualFold(r.nullable.String, wantNull) {
			nullMark = "✓"
			nullOK++
		}
		if strings.EqualFold(r.dataType.String, c.mysqlType) {
			typeMark = "✓"
			typeOK++
		}
		observe(t, "%-8s 定义 %-22s | is_nullable=%s %s（应为 %s）| data_type=%q %s（MySQL: %s）| column_type=%q（MySQL: %s）| 精度/标度=%s/%s",
			c.name, c.def, r.nullable.String, nullMark, wantNull, r.dataType.String, typeMark, c.mysqlType,
			r.colType.String, c.mysqlColType, waNull(r.prec), waNull(r.scale))
	}
	observe(t, "小结: is_nullable %d/%d 列正确；data_type %d/%d 列与 MySQL 一致", nullOK, len(cols), typeOK, len(cols))
}
