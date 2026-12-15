package gausstest

import (
	"database/sql"
	"fmt"
	"math"
	"testing"
)

// ============================================================
// 定位专用：参数写入侧的问题（A-2a / A-2b / A-3 / A-4 / A-6 / A-13）。不属于测试矩阵。
//   ./run_tests.sh TestRepro_BinaryParam
//
// 方法：同一个值分别用两种协议写入，统一用文本协议读回服务端的 HEX() 和 IS NULL。
// HEX() 的结果是纯 ASCII，读取侧不会出问题，所以这里看到的就是"存进去的到底是什么"。
//
// UTF8 库全量轮后调整：以前拿文本协议写入的结果当"标准答案"去比二进制协议，
// 但 UTF8 库里文本协议自己也会存错（A-2b：含反斜杠、换行、0x00 的字符串被原样存进反斜杠），
// 标准答案不可靠了。现在两边都和"原值应有的 HEX"比，各自给出 ✓ / ✗。
// ============================================================

// binparamWantHex 返回一个值正确入库后，服务端 HEX() 应该给出的结果
func binparamWantHex(v any) string {
	switch x := v.(type) {
	case []byte:
		return fmt.Sprintf("%X", x)
	case string:
		return fmt.Sprintf("%X", x)
	case uint64:
		return fmt.Sprintf("%X", x)
	case uint32:
		return fmt.Sprintf("%X", x)
	case int64:
		return fmt.Sprintf("%X", uint64(x)) // 负数按 64 位补码显示，与 MySQL 的 HEX() 一致
	}
	return "?"
}

func TestRepro_BinaryParam(t *testing.T) {
	const tbl = "t_binparam"

	cases := []struct {
		name string
		col  string
		in   any
	}{
		// —— 无符号整数（A-4：7.0.0-RC3 二进制写入变 NULL；7.0.0-LTS 两条协议都正确）——
		{"uint64_max", "BIGINT UNSIGNED", uint64(math.MaxUint64)},
		{"uint64_大值", "BIGINT UNSIGNED", uint64(math.MaxInt64) + 1}, // 刚越过有符号上限
		{"uint64_小值", "BIGINT UNSIGNED", uint64(42)},
		{"uint32_max", "INT UNSIGNED", uint32(math.MaxUint32)},
		{"uint32_小值", "INT UNSIGNED", uint32(42)},
		{"int64_负数", "BIGINT", int64(-42)}, // 对照：有符号应正常

		// —— []byte 写 VARBINARY，验证"首个 0x00 截断"（A-6）——
		{"bytes_无零", "VARBINARY(64)", []byte{1, 2, 3}},
		{"bytes_首字节零", "VARBINARY(64)", []byte{0, 1, 2}},
		{"bytes_中间零", "VARBINARY(64)", []byte{1, 0, 2}}, // 若截断，应只剩 01
		{"bytes_末尾零", "VARBINARY(64)", []byte{1, 2, 0}},
		{"bytes_全零", "VARBINARY(64)", []byte{0, 0, 0, 0}},
		{"bytes_空", "VARBINARY(64)", []byte{}},

		// —— []byte 写 BLOB：A-2a 在 UTF8 库只剩二进制类列，这里用 HEX 坐实是写入侧 ——
		{"blob_含反斜杠", "BLOB", []byte(`a\b`)},              // 二进制写入若变成 6108，就是 \b 被当成退格符
		{"blob_中间零", "BLOB", []byte{1, 0, 2}},              // A-6 是否同样作用于 BLOB
		{"blob_普通字节", "BLOB", []byte{0xDE, 0xAD, 0xBE, 0xEF}}, // 全是高位字节：两条协议写入后尾部都多出垃圾字节（A-13）

		// —— 字符串写 VARCHAR ——
		{"str_空", "VARCHAR(64)", ""},
		// openGauss 的字符类型本身存不了 0x00（继承自 PostgreSQL），理想结果是报错；MySQL 能存
		{"str_含零字节", "VARCHAR(64)", "a\x00b"},
		{"str_反斜杠", "VARCHAR(64)", `a\b`}, // UTF8 库：二进制应正确，文本中 A-2b
		{"str_换行", "VARCHAR(64)", "a\nb"},  // 同上
		{"str_正常", "VARCHAR(64)", "abc"},
	}

	// 统一的文本协议读取器
	reader := openDB(t, cfg.DSN(ProtoText))

	writeBinary := func(db *sql.DB, table string, v any) (int64, error) {
		st, err := db.Prepare("INSERT INTO " + table + " (v) VALUES (?)")
		if err != nil {
			return 0, err
		}
		defer st.Close()
		res, err := st.Exec(v)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	writeText := func(db *sql.DB, table string, v any) (int64, error) {
		res, err := db.Exec("INSERT INTO "+table+" (v) VALUES (?)", v)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}

	readBack := func(table string, id int64) (hexv string, isNull bool, err error) {
		var h sql.NullString
		var n bool
		e := reader.QueryRow("SELECT HEX(v), (v IS NULL) FROM "+table+" WHERE id = ?", id).Scan(&h, &n)
		return h.String, n, e
	}

	// judge 把一次"写入 + 读回"的结果和期望 HEX 比对，给出一段可读的结论
	judge := func(id int64, werr error, want string, table string) string {
		if werr != nil {
			return "✗ 写入报错: " + werr.Error()
		}
		h, isNull, err := readBack(table, id)
		switch {
		case err != nil:
			return "✗ 读回报错: " + err.Error()
		case isNull:
			return "✗ 变成 NULL"
		case h != want:
			return "✗ 被改写 HEX=" + h
		}
		return "✓"
	}

	binDB := openDB(t, cfg.DSN(ProtoBinary))
	txtDB := openDB(t, cfg.DSN(ProtoText))

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			mustExec(t, binDB, "DROP TABLE IF EXISTS "+tbl)
			mustExec(t, binDB, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v "+c.col+")")
			t.Cleanup(func() { _, _ = binDB.Exec("DROP TABLE IF EXISTS " + tbl) })

			want := binparamWantHex(c.in)

			id, err := writeText(txtDB, tbl, c.in)
			textVerdict := judge(id, err, want, tbl)

			id, err = writeBinary(binDB, tbl, c.in)
			binVerdict := judge(id, err, want, tbl)

			observe(t, "%-14s 期望HEX=%-18s text[%s]  binary[%s]", c.name, want, textVerdict, binVerdict)
		})
	}
}

// TestRepro_UnsignedInWhere 把 A-4 从"推断"变成"证据"：
// 无符号参数用在 WHERE 里，是否也会变成 NULL 从而静默匹配不到任何行。
// 7.0.0-RC3：四种无符号类型都命中 0 行；7.0.0-LTS：全部命中 1 行，A-4 不再复现。
func TestRepro_UnsignedInWhere(t *testing.T) {
	const tbl = "t_uwhere"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id BIGINT UNSIGNED PRIMARY KEY, v VARCHAR(10))")
	mustExec(t, db, "INSERT INTO "+tbl+" VALUES (5, 'five'), (42, 'answer')")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	st, err := db.Prepare("SELECT COUNT(*) FROM " + tbl + " WHERE id = ?")
	if err != nil {
		t.Fatalf("Prepare 失败: %v", err)
	}
	defer st.Close()

	probes := []struct {
		name string
		arg  any
	}{
		{"int64(42)", int64(42)},
		{"int(42)", 42},
		{"uint64(42)", uint64(42)},
		{"uint32(42)", uint32(42)},
		{"uint(42)", uint(42)},
		{"uint8(42)", uint8(42)},
	}
	for _, p := range probes {
		var n int64
		if err := st.QueryRow(p.arg).Scan(&n); err != nil {
			observe(t, "%-12s WHERE id = ? → 报错 %v", p.name, err)
			continue
		}
		mark := ""
		if n != 1 {
			mark = "   ★ 应命中 1 行"
		}
		observe(t, "%-12s WHERE id = ? → 命中 %d 行%s", p.name, n, mark)
	}
}
