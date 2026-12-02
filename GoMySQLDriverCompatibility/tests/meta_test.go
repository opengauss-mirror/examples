package gausstest

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// ============================================================
// 阶段 5-C：结果集元数据测试（开发方案 3.3 测试矩阵"结果集元数据"行）
//
// rows.ColumnTypes() 是 sqlx / ent / sqlc / 各种代码生成器和 ORM 判断列类型的唯一依据，
// 元数据错了，上层框架的行为就全错了。本文件把 go-sql-driver 从列定义包
// （Column Definition Packet）里解析出来的每个字段拿出来对照 MySQL 8.0 的取值：
//   - DatabaseTypeName：类型名（含 UNSIGNED 前缀）
//   - ScanType：驱动建议的 Go 类型（go-sql-driver v1.8+ 的规则）
//   - Nullable：NOT NULL 标志
//   - DecimalSize：DECIMAL 的精度/标度、DATETIME(n) 的小数位
//   - Length：列长度（MySQL 按字节算，utf8mb4 下 VARCHAR(50)=200；只记录不判定）
//
// 原 B-16（字符类型列被上报成二进制类型）在 UTF8 库复测后消失，确认是 SQL_ASCII 库造成的，
// 已并入 E-1。代码里保留这类检查，编号改记 E-1：在 UTF8 库上它不应该再出现。
//
// 判定规则（阶段 5 首轮后调整）：
//   - B-17：dolphin 的列定义从不带 NOT_NULL 标志，所有列都报"可空"。go-sql-driver 按这个标志
//     决定 ScanType（NOT NULL → int8/string，可空 → sql.NullInt64/sql.NullString），
//     所以 ScanType 的差异大多是 B-17 的连带。本文件按"实际上报的可空性"推导 ScanType 期望值，
//     B-17 在每条路径上只汇总记一次，避免一个根因刷出几十条。
//   - B-20：类型元数据不准。UTF8 库全量轮后扩充为：
//       MEDIUMINT 报成 INT；DECIMAL 的精度标度丢失；
//       TINYTEXT / MEDIUMTEXT / LONGTEXT 都报成 TEXT（列类型字节一律发成 BLOB）；
//       TINYBLOB / MEDIUMBLOB / LONGBLOB 报成 xxxTEXT（字符集没标成 binary，驱动于是当成文本，
//       ScanType 也跟着变成 string）。这几项的类型名和 ScanType 不符都记 B-20。
//
// 双协议：同一条无参 SELECT，text 路径用 db.Query（COM_QUERY），binary 路径用
// Prepare + Stmt.Query（COM_STMT_PREPARE/EXECUTE）。MySQL 两条路径返回的列定义完全相同。
// ============================================================

const metaTable = "t_meta"

var (
	metaTInt8     = reflect.TypeOf(int8(0))
	metaTInt16    = reflect.TypeOf(int16(0))
	metaTInt32    = reflect.TypeOf(int32(0))
	metaTInt64    = reflect.TypeOf(int64(0))
	metaTUint8    = reflect.TypeOf(uint8(0))
	metaTUint16   = reflect.TypeOf(uint16(0))
	metaTUint32   = reflect.TypeOf(uint32(0))
	metaTUint64   = reflect.TypeOf(uint64(0))
	metaTFloat32  = reflect.TypeOf(float32(0))
	metaTFloat64  = reflect.TypeOf(float64(0))
	metaTString   = reflect.TypeOf("")
	metaTBytes    = reflect.TypeOf([]byte(nil))
	metaTNullInt  = reflect.TypeOf(sql.NullInt64{})
	metaTNullStr  = reflect.TypeOf(sql.NullString{})
	metaTNullTime = reflect.TypeOf(sql.NullTime{})
	metaTNullFlt  = reflect.TypeOf(sql.NullFloat64{})
	metaTNullU64  = reflect.TypeOf(sql.Null[uint64]{})
)

// metaNullableScan 返回 go-sql-driver 在列"可空"时给出的 ScanType。
// 规则来自驱动 fields.go 的 scanType()：整数 → sql.NullInt64（BIGINT UNSIGNED → sql.Null[uint64]），
// 浮点 → sql.NullFloat64，字符 → sql.NullString；[]byte 与 sql.NullTime 不随可空性变化。
func metaNullableScan(st reflect.Type) reflect.Type {
	switch st {
	case metaTInt8, metaTInt16, metaTInt32, metaTInt64, metaTUint8, metaTUint16, metaTUint32:
		return metaTNullInt
	case metaTUint64:
		return metaTNullU64
	case metaTFloat32, metaTFloat64:
		return metaTNullFlt
	case metaTString:
		return metaTNullStr
	}
	return st
}

type metaCase struct {
	name   string
	col    string // 列定义（不含列名）
	sample string // 用字面量写入的样例值（不带参数，走 COM_QUERY）

	dbType    string       // MySQL 8.0 + go-sql-driver 的 DatabaseTypeName
	altDbType string       // 旧版驱动可能给出的另一种名字，也算通过
	scanType  reflect.Type // MySQL 8.0 + go-sql-driver v1.8+ 的 ScanType
	softScan  bool         // ScanType 期望值随驱动版本变化较大：不一致只记录不判定
	nullable  bool
	charLike  bool // 字符类型列：类型名/ScanType 变成二进制类型时归入 E-1（只在 SQL_ASCII 库出现）
	hasDec    bool // 是否检查 DecimalSize
	prec      int64
	scale     int64
	mysqlLen  int64 // MySQL 8.0 utf8mb4 下 Length() 的参考值，只记录

	knownType string // 类型名不符时的已立案编号（空 = 判 DIFF）
	knownScan string // ScanType 不符时的已立案编号（空 = 判 DIFF）
	knownDec  string // DecimalSize 不符时的已立案编号（空 = 判 DIFF）
}

var metaCases = []metaCase{
	// —— 整数 ——
	{name: "TINYINT", col: "TINYINT NOT NULL", sample: "127", dbType: "TINYINT", scanType: metaTInt8, mysqlLen: 4},
	{name: "TINYINT_UNSIGNED", col: "TINYINT UNSIGNED NOT NULL", sample: "255", dbType: "UNSIGNED TINYINT", scanType: metaTUint8, mysqlLen: 3},
	{name: "BOOLEAN", col: "BOOLEAN NOT NULL", sample: "1", dbType: "TINYINT", scanType: metaTInt8, mysqlLen: 1},
	{name: "SMALLINT", col: "SMALLINT NOT NULL", sample: "32767", dbType: "SMALLINT", scanType: metaTInt16, mysqlLen: 6},
	{name: "SMALLINT_UNSIGNED", col: "SMALLINT UNSIGNED NOT NULL", sample: "65535", dbType: "UNSIGNED SMALLINT", scanType: metaTUint16, mysqlLen: 5},
	{name: "MEDIUMINT", col: "MEDIUMINT NOT NULL", sample: "8388607", dbType: "MEDIUMINT", scanType: metaTInt32, mysqlLen: 9, knownType: "B-20"},
	{name: "INT", col: "INT NOT NULL", sample: "2147483647", dbType: "INT", scanType: metaTInt32, mysqlLen: 11},
	{name: "INT_UNSIGNED", col: "INT UNSIGNED NOT NULL", sample: "4294967295", dbType: "UNSIGNED INT", scanType: metaTUint32, mysqlLen: 10},
	{name: "BIGINT", col: "BIGINT NOT NULL", sample: "9223372036854775807", dbType: "BIGINT", scanType: metaTInt64, mysqlLen: 20},
	{name: "BIGINT_UNSIGNED", col: "BIGINT UNSIGNED NOT NULL", sample: "18446744073709551615", dbType: "UNSIGNED BIGINT", scanType: metaTUint64, mysqlLen: 20},
	{name: "INT_NULL", col: "INT NULL", sample: "NULL", dbType: "INT", scanType: metaTNullInt, nullable: true, mysqlLen: 11},

	// —— 浮点 / 定点 ——
	{name: "FLOAT", col: "FLOAT NOT NULL", sample: "1.5", dbType: "FLOAT", scanType: metaTFloat32, mysqlLen: 12},
	{name: "DOUBLE", col: "DOUBLE NOT NULL", sample: "3.141592653589793", dbType: "DOUBLE", scanType: metaTFloat64, mysqlLen: 22},
	{name: "DECIMAL_10_2", col: "DECIMAL(10,2) NOT NULL", sample: "12345678.90", dbType: "DECIMAL", scanType: metaTString, softScan: true, hasDec: true, prec: 10, scale: 2, mysqlLen: 12, knownDec: "B-20"},
	{name: "DECIMAL_20_6", col: "DECIMAL(20,6) NOT NULL", sample: "12345678901234.567890", dbType: "DECIMAL", scanType: metaTString, softScan: true, hasDec: true, prec: 20, scale: 6, mysqlLen: 22, knownDec: "B-20"},

	// —— 字符 ——
	{name: "CHAR_10", col: "CHAR(10) NOT NULL", sample: "'abc'", dbType: "CHAR", scanType: metaTString, charLike: true, mysqlLen: 40},
	{name: "VARCHAR_50", col: "VARCHAR(50) NOT NULL", sample: "'hello'", dbType: "VARCHAR", scanType: metaTString, charLike: true, mysqlLen: 200},
	{name: "VARCHAR_50_NULL", col: "VARCHAR(50) NULL", sample: "'nullable'", dbType: "VARCHAR", scanType: metaTNullStr, nullable: true, charLike: true, mysqlLen: 200},
	{name: "TINYTEXT", col: "TINYTEXT NOT NULL", sample: "'t'", dbType: "TINYTEXT", scanType: metaTString, charLike: true, mysqlLen: 1020, knownType: "B-20"},
	{name: "TEXT", col: "TEXT NOT NULL", sample: "'text'", dbType: "TEXT", scanType: metaTString, charLike: true, mysqlLen: 262140},
	{name: "MEDIUMTEXT", col: "MEDIUMTEXT NOT NULL", sample: "'m'", dbType: "MEDIUMTEXT", scanType: metaTString, charLike: true, mysqlLen: 67108860, knownType: "B-20"},
	{name: "LONGTEXT", col: "LONGTEXT NOT NULL", sample: "'l'", dbType: "LONGTEXT", scanType: metaTString, charLike: true, mysqlLen: 4294967295, knownType: "B-20"},
	{name: "ENUM", col: "ENUM('a','b') NOT NULL", sample: "'a'", dbType: "ENUM", altDbType: "CHAR", scanType: metaTString, softScan: true, charLike: true, mysqlLen: 4},
	{name: "SET", col: "SET('x','y') NOT NULL", sample: "'x,y'", dbType: "SET", altDbType: "CHAR", scanType: metaTString, softScan: true, charLike: true, mysqlLen: 12},
	{name: "JSON", col: "JSON NOT NULL", sample: `'{"k": 1}'`, dbType: "JSON", scanType: metaTString, softScan: true, charLike: true, mysqlLen: 4294967295},

	// —— 二进制 ——
	{name: "BINARY_16", col: "BINARY(16) NOT NULL", sample: "UNHEX('00112233445566778899AABBCCDDEEFF')", dbType: "BINARY", scanType: metaTBytes, mysqlLen: 16},
	{name: "VARBINARY_20", col: "VARBINARY(20) NOT NULL", sample: "UNHEX('0102')", dbType: "VARBINARY", scanType: metaTBytes, mysqlLen: 20},
	{name: "TINYBLOB", col: "TINYBLOB NOT NULL", sample: "UNHEX('01')", dbType: "TINYBLOB", scanType: metaTBytes, mysqlLen: 255, knownType: "B-20", knownScan: "B-20"},
	{name: "BLOB", col: "BLOB NOT NULL", sample: "UNHEX('0102')", dbType: "BLOB", scanType: metaTBytes, mysqlLen: 65535},
	{name: "MEDIUMBLOB", col: "MEDIUMBLOB NOT NULL", sample: "UNHEX('01')", dbType: "MEDIUMBLOB", scanType: metaTBytes, mysqlLen: 16777215, knownType: "B-20", knownScan: "B-20"},
	{name: "LONGBLOB", col: "LONGBLOB NOT NULL", sample: "UNHEX('01')", dbType: "LONGBLOB", scanType: metaTBytes, mysqlLen: 4294967295, knownType: "B-20", knownScan: "B-20"},
	{name: "BIT_8", col: "BIT(8) NOT NULL", sample: "b'10101010'", dbType: "BIT", scanType: metaTBytes, softScan: true, mysqlLen: 8},

	// —— 时间 ——
	{name: "DATE", col: "DATE NOT NULL", sample: "'2024-02-29'", dbType: "DATE", scanType: metaTNullTime, mysqlLen: 10},
	{name: "DATETIME", col: "DATETIME NOT NULL", sample: "'2024-02-29 13:45:30'", dbType: "DATETIME", scanType: metaTNullTime, mysqlLen: 19},
	{name: "DATETIME_6", col: "DATETIME(6) NOT NULL", sample: "'2024-02-29 13:45:30.123456'", dbType: "DATETIME", scanType: metaTNullTime, hasDec: true, prec: 6, scale: 6, mysqlLen: 26},
	{name: "DATETIME_NULL", col: "DATETIME NULL", sample: "NULL", dbType: "DATETIME", scanType: metaTNullTime, nullable: true, mysqlLen: 19},
	{name: "TIMESTAMP", col: "TIMESTAMP NOT NULL", sample: "'2024-02-29 13:45:30'", dbType: "TIMESTAMP", scanType: metaTNullTime, mysqlLen: 19},
	{name: "TIME", col: "TIME NOT NULL", sample: "'13:45:30'", dbType: "TIME", scanType: metaTString, softScan: true, mysqlLen: 10},
	{name: "YEAR", col: "YEAR NOT NULL", sample: "2024", dbType: "YEAR", scanType: metaTInt16, mysqlLen: 4},
}

// metaColInfo 把 *sql.ColumnType 的全部字段拍平，便于打印和跨协议比较
type metaColInfo struct {
	name, dbType, scanType string
	nullable, nullOK       bool
	length                 int64
	lenOK                  bool
	prec, scale            int64
	decOK                  bool
}

func metaInfo(ct *sql.ColumnType) metaColInfo {
	i := metaColInfo{name: ct.Name(), dbType: ct.DatabaseTypeName(), scanType: fmt.Sprintf("%v", ct.ScanType())}
	i.nullable, i.nullOK = ct.Nullable()
	i.length, i.lenOK = ct.Length()
	i.prec, i.scale, i.decOK = ct.DecimalSize()
	return i
}

func (i metaColInfo) String() string {
	return fmt.Sprintf("name=%s type=%s scan=%s nullable=%v(%v) len=%d(%v) dec=%d,%d(%v)",
		i.name, i.dbType, i.scanType, i.nullable, i.nullOK, i.length, i.lenOK, i.prec, i.scale, i.decOK)
}

// metaRows 按指定路径执行一条无参查询：text 走 COM_QUERY，binary 走 COM_STMT_PREPARE/EXECUTE。
// 调用方必须在测试函数返回前 Close 掉返回的 rows（stmt 的关闭挂在 t.Cleanup 上，rows 关闭之后才会执行）。
func metaRows(t *testing.T, db *sql.DB, proto, query string) (*sql.Rows, error) {
	t.Helper()
	if proto == ProtoBinary {
		st, err := db.Prepare(query)
		if err != nil {
			return nil, fmt.Errorf("Prepare: %w", err)
		}
		t.Cleanup(func() { st.Close() })
		return st.Query()
	}
	return db.Query(query)
}

func metaBinaryName(s string) bool {
	switch s {
	case "VARBINARY", "BINARY", "BLOB", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB":
		return true
	}
	return false
}

// metaCheck 对照 MySQL 期望值，把差异分为：新差异（DIFF）/ 已立案（KNOWN）/ 只记录（OBSERVE）。
//
// 返回值 b17 表示"该列声明为 NOT NULL，列定义里却报为可空"（B-17）。
// B-17 不在这里逐列记录，由调用方按协议路径汇总成一条，避免同一个根因刷出几十条。
func metaCheck(t *testing.T, c metaCase, ct *sql.ColumnType) (b17 bool) {
	t.Helper()
	var b16, soft, other []string
	type knownHit struct{ id, msg string }
	var knownHits []knownHit

	// —— 类型名 ——
	got := ct.DatabaseTypeName()
	if got != c.dbType && (c.altDbType == "" || got != c.altDbType) {
		msg := fmt.Sprintf("DatabaseTypeName=%s 期望 %s", got, c.dbType)
		switch {
		case c.charLike && metaBinaryName(got):
			b16 = append(b16, msg)
		case c.knownType != "":
			knownHits = append(knownHits, knownHit{c.knownType, msg})
		default:
			other = append(other, msg)
		}
	}

	// —— 可空性（B-17）——
	reportedNullable := c.nullable
	if n, ok := ct.Nullable(); !ok {
		other = append(other, "驱动未上报可空性")
	} else {
		reportedNullable = n
		switch {
		case n == c.nullable:
			// 一致
		case n && !c.nullable:
			b17 = true
		default:
			other = append(other, fmt.Sprintf("Nullable=%v 期望 %v（声明可空的列被报为 NOT NULL）", n, c.nullable))
		}
	}

	// —— ScanType：驱动按"上报的可空性"选类型，所以期望值也按上报的可空性推导 ——
	wantScan := c.scanType
	if reportedNullable && !c.nullable {
		wantScan = metaNullableScan(c.scanType)
	}
	if st := ct.ScanType(); st != wantScan {
		msg := fmt.Sprintf("ScanType=%v 期望 %v", st, wantScan)
		if wantScan != c.scanType {
			msg += fmt.Sprintf("（已按上报的可空性推导，MySQL 为 %v）", c.scanType)
		}
		switch {
		case c.charLike && st == metaTBytes:
			b16 = append(b16, msg)
		case c.knownScan != "":
			knownHits = append(knownHits, knownHit{c.knownScan, msg})
		case c.softScan:
			soft = append(soft, msg)
		default:
			other = append(other, msg)
		}
	}

	// —— 精度 / 标度 ——
	if c.hasDec {
		p, s, ok := ct.DecimalSize()
		var msg string
		switch {
		case !ok:
			msg = fmt.Sprintf("DecimalSize 未上报，期望 (%d,%d)", c.prec, c.scale)
		case p != c.prec || s != c.scale:
			msg = fmt.Sprintf("DecimalSize=(%d,%d) 期望 (%d,%d)", p, s, c.prec, c.scale)
		}
		if msg != "" {
			if c.knownDec != "" {
				knownHits = append(knownHits, knownHit{c.knownDec, msg})
			} else {
				other = append(other, msg)
			}
		}
	}

	if len(soft) > 0 {
		observe(t, "%s: %s（ScanType 期望值随驱动版本而异，只记录）", c.name, strings.Join(soft, "; "))
	}
	if len(other) > 0 {
		// 有新差异时把同一列的已知问题一起打印出来，方便对照
		all := append([]string{}, other...)
		all = append(all, b16...)
		for _, k := range knownHits {
			all = append(all, "["+k.id+"] "+k.msg)
		}
		diff(t, "%s: %s", c.name, strings.Join(all, "; "))
		return b17
	}
	if len(b16) > 0 {
		// 原 B-16，已并入 E-1：只应在 SQL_ASCII 库出现
		known(t, "E-1", "%s: %s", c.name, strings.Join(b16, "; "))
	}
	// 同一编号的多处不符合并成一行（例如 TINYBLOB 的类型名和 ScanType 都是 B-20）
	var order []string
	byID := map[string][]string{}
	for _, k := range knownHits {
		if _, seen := byID[k.id]; !seen {
			order = append(order, k.id)
		}
		byID[k.id] = append(byID[k.id], k.msg)
	}
	for _, id := range order {
		known(t, id, "%s: %s", c.name, strings.Join(byID[id], "; "))
	}
	return b17
}

// ------------------------------------------------------------
// 逐类型的列元数据（本文件的主体）
// ------------------------------------------------------------

func TestMeta_ColumnTypes(t *testing.T) {
	db := openDB(t, cfg.DSNWith(ProtoBinary, "parseTime=true"))

	// B-17 按协议路径汇总：路径 → 受影响的用例名（子测试顺序执行，无需加锁）
	b17 := map[string][]string{}
	notNullTotal := 0
	for _, c := range metaCases {
		if !c.nullable {
			notNullTotal++
		}
	}
	defer func() {
		for _, proto := range []string{ProtoText, ProtoBinary} {
			if names := b17[proto]; len(names) > 0 {
				known(t, "B-17", "[%s] %d/%d 个声明为 NOT NULL 的列在列定义里被报为可空（ScanType 随之变为 sql.Null* 类型）: %s",
					proto, len(names), notNullTotal, strings.Join(names, ", "))
			}
		}
	}()

	for _, c := range metaCases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			mustExec(t, db, "DROP TABLE IF EXISTS "+metaTable)
			if _, err := db.Exec("CREATE TABLE " + metaTable + " (id INT AUTO_INCREMENT PRIMARY KEY, v " + c.col + ")"); err != nil {
				observe(t, "建表失败，列类型 %s 在 B 库不可用: %v", c.col, err)
				return
			}
			t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + metaTable) })
			if _, err := db.Exec("INSERT INTO " + metaTable + " (v) VALUES (" + c.sample + ")"); err != nil {
				observe(t, "样例值 %s 写入失败（元数据检查照常进行）: %v", c.sample, err)
			}

			var infos [2]metaColInfo
			var got [2]bool
			for i, proto := range []string{ProtoText, ProtoBinary} {
				i, proto := i, proto
				t.Run(proto, func(t *testing.T) {
					rows, err := metaRows(t, db, proto, "SELECT v FROM "+metaTable)
					if err != nil {
						diff(t, "查询失败: %v", err)
						return
					}
					defer rows.Close()
					cts, err := rows.ColumnTypes()
					if err != nil || len(cts) != 1 {
						diff(t, "ColumnTypes 失败: err=%v 列数=%d", err, len(cts))
						return
					}
					infos[i], got[i] = metaInfo(cts[0]), true

					anyType := "(无数据)"
					if rows.Next() {
						var v any
						if err := rows.Scan(&v); err != nil {
							anyType = "Scan 失败: " + err.Error()
						} else {
							anyType = fmt.Sprintf("%T", v)
						}
					}
					observe(t, "%s | Scan(any)=%s | MySQL 8.0 参考: type=%s scan=%v len=%d",
						infos[i], anyType, c.dbType, c.scanType, c.mysqlLen)
					if metaCheck(t, c, cts[0]) {
						b17[proto] = append(b17[proto], c.name)
					}
				})
			}
			if got[0] && got[1] && infos[0] != infos[1] {
				diff(t, "同一列在文本/二进制结果集里的元数据不一致:\n  text  : %s\n  binary: %s", infos[0], infos[1])
			}
		})
	}
}

// ------------------------------------------------------------
// UNSIGNED 标志：元数据与实际值放在一起看（开发方案 3.3 点名的"4294967295 读成 -1"）
// ------------------------------------------------------------

func TestMeta_UnsignedFlag(t *testing.T) {
	cases := []struct {
		name, col, sample, wantType string
		want                        uint64
	}{
		{"TINYINT_UNSIGNED", "TINYINT UNSIGNED", "255", "UNSIGNED TINYINT", 255},
		{"SMALLINT_UNSIGNED", "SMALLINT UNSIGNED", "65535", "UNSIGNED SMALLINT", 65535},
		{"INT_UNSIGNED", "INT UNSIGNED", "4294967295", "UNSIGNED INT", 4294967295},
		{"BIGINT_UNSIGNED", "BIGINT UNSIGNED", "18446744073709551615", "UNSIGNED BIGINT", 18446744073709551615},
	}
	db := openDB(t, cfg.DSN(ProtoBinary))
	const tbl = "t_meta_u"

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
			mustExec(t, db, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v "+c.col+" NOT NULL)")
			t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })
			if _, err := db.Exec("INSERT INTO " + tbl + " (v) VALUES (" + c.sample + ")"); err != nil {
				diff(t, "字面量写入 %s 最大值 %s 失败: %v", c.col, c.sample, err)
				return
			}

			for _, proto := range []string{ProtoText, ProtoBinary} {
				proto := proto
				t.Run(proto, func(t *testing.T) {
					// 先看驱动拿到的类型名和 Scan(any) 的实际类型
					rows, err := metaRows(t, db, proto, "SELECT v FROM "+tbl)
					if err != nil {
						diff(t, "查询失败: %v", err)
						return
					}
					cts, _ := rows.ColumnTypes()
					typeName := "(无)"
					if len(cts) == 1 {
						typeName = cts[0].DatabaseTypeName()
					}
					var anyVal any
					if rows.Next() {
						if err := rows.Scan(&anyVal); err != nil {
							anyVal = "Scan 失败: " + err.Error()
						}
					}
					rows.Close()
					if typeName != c.wantType {
						diff(t, "结果集列定义丢失 UNSIGNED 标志: DatabaseTypeName=%s 期望 %s；Scan(any) 得到 %T(%v)", typeName, c.wantType, anyVal, anyVal)
					} else if b, ok := anyVal.([]byte); ok && proto == ProtoBinary {
						// go-sql-driver 自身的规则：二进制结果集里超过 int64 上限的无符号 BIGINT 以数字字符串返回，
						// 连 MySQL 也一样，不算 dolphin 的差异
						observe(t, "DatabaseTypeName=%s，Scan(any)=[]byte(%q)（驱动对超过 int64 的无符号值的正常处理，MySQL 相同）", typeName, b)
					} else {
						observe(t, "DatabaseTypeName=%s，Scan(any)=%T(%v)", typeName, anyVal, anyVal)
					}

					// 再直接 Scan 到 uint64：标志丢了会解成负数，Scan 直接报错
					rows2, err := metaRows(t, db, proto, "SELECT v FROM "+tbl)
					if err != nil {
						diff(t, "第二次查询失败: %v", err)
						return
					}
					defer rows2.Close()
					if !rows2.Next() {
						diff(t, "读不到行: %v", rows2.Err())
						return
					}
					var u uint64
					if err := rows2.Scan(&u); err != nil {
						diff(t, "%s 最大值 Scan 到 uint64 失败: %v", c.col, err)
						return
					}
					assertEq(t, c.col+" 最大值往返", u, c.want)
				})
			}
		})
	}
}

// ------------------------------------------------------------
// 列名：rows.Columns()
// ------------------------------------------------------------

func TestMeta_ColumnNames(t *testing.T) {
	const tbl = "t_meta_n"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, name VARCHAR(20) NOT NULL, qty INT)")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })
	mustExec(t, db, "INSERT INTO "+tbl+" VALUES (1, 'a', 10), (2, 'b', 20)")

	cases := []struct {
		name   string
		query  string
		want   []string
		strict bool // true: 不一致判 DIFF；false: MySQL 与 PG 本来就不同，只记录
	}{
		{"普通列", "SELECT id, name, qty FROM " + tbl, []string{"id", "name", "qty"}, true},
		{"AS别名", "SELECT id AS pk, name AS n FROM " + tbl, []string{"pk", "n"}, true},
		{"反引号别名含空格和大小写", "SELECT id AS `My Col` FROM " + tbl, []string{"My Col"}, true},
		{"表别名限定列", "SELECT t.id, t.name FROM " + tbl + " t", []string{"id", "name"}, true},
		{"自连接同名列", "SELECT a.id, b.id FROM " + tbl + " a JOIN " + tbl + " b ON a.id = b.id", []string{"id", "id"}, true},
		{"同一列选两次", "SELECT name, name FROM " + tbl, []string{"name", "name"}, true},
		{"函数带别名", "SELECT UPPER(name) AS up, COUNT(*) AS cnt FROM " + tbl + " GROUP BY name", []string{"up", "cnt"}, true},
		{"派生表列名", "SELECT * FROM (SELECT id AS x, qty AS y FROM " + tbl + ") sub", []string{"x", "y"}, true},
		{"SELECT星号", "SELECT * FROM " + tbl, []string{"id", "name", "qty"}, true},
		{"聚合无别名", "SELECT COUNT(*) FROM " + tbl, []string{"COUNT(*)"}, false},
		{"表达式无别名", "SELECT 1+1, id*2 FROM " + tbl, []string{"1+1", "id*2"}, false},
		{"函数无别名", "SELECT UPPER(name) FROM " + tbl, []string{"UPPER(name)"}, false},
		{"常量无别名", "SELECT 'abc', 42 FROM " + tbl, []string{"abc", "42"}, false},
		{"列名大小写按查询书写", "SELECT ID, Name FROM " + tbl, []string{"ID", "Name"}, false},
	}

	for _, proto := range []string{ProtoText, ProtoBinary} {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			for _, c := range cases {
				c := c
				t.Run(c.name, func(t *testing.T) {
					rows, err := metaRows(t, db, proto, c.query)
					if err != nil {
						diff(t, "查询失败: %v\n  SQL: %s", err, c.query)
						return
					}
					defer rows.Close()
					cols, err := rows.Columns()
					if err != nil {
						diff(t, "Columns() 失败: %v", err)
						return
					}
					if reflect.DeepEqual(cols, c.want) {
						return
					}
					if c.strict {
						diff(t, "列名 %q 期望 %q\n  SQL: %s", cols, c.want, c.query)
					} else {
						observe(t, "列名 %q（MySQL 为 %q）\n  SQL: %s", cols, c.want, c.query)
					}
				})
			}
		})
	}
}

// ------------------------------------------------------------
// 空结果集与字面量列
// ------------------------------------------------------------

func TestMeta_EmptyAndLiteral(t *testing.T) {
	const tbl = "t_meta_e"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, name VARCHAR(20) NOT NULL)")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	for _, proto := range []string{ProtoText, ProtoBinary} {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			// 0 行的结果集也必须带完整的列定义
			t.Run("空结果集", func(t *testing.T) {
				rows, err := metaRows(t, db, proto, "SELECT id, name FROM "+tbl+" WHERE 1 = 0")
				if err != nil {
					diff(t, "查询失败: %v", err)
					return
				}
				defer rows.Close()
				cols, _ := rows.Columns()
				if !reflect.DeepEqual(cols, []string{"id", "name"}) {
					diff(t, "空结果集的列名 %q 期望 [id name]", cols)
				}
				cts, err := rows.ColumnTypes()
				if err != nil || len(cts) != 2 {
					diff(t, "空结果集 ColumnTypes: err=%v 列数=%d", err, len(cts))
					return
				}
				assertEq(t, "空结果集 id 列类型", cts[0].DatabaseTypeName(), "INT")
				switch n := cts[1].DatabaseTypeName(); {
				case n == "VARCHAR":
					// 与 MySQL 一致
				case metaBinaryName(n):
					known(t, "E-1", "空结果集 name 列类型=%s 期望 VARCHAR（原 B-16，只应在 SQL_ASCII 库出现）", n)
				default:
					diff(t, "空结果集 name 列类型=%s 期望 VARCHAR", n)
				}
				if rows.Next() {
					diff(t, "WHERE 1=0 居然有行")
				}
				if err := rows.Err(); err != nil {
					diff(t, "空结果集 rows.Err: %v", err)
				}
			})

			// 不落表的字面量：MySQL 会给出 NULL / BIGINT / DECIMAL / VARCHAR 之类的推断类型
			t.Run("字面量列", func(t *testing.T) {
				rows, err := metaRows(t, db, proto, "SELECT NULL AS n, 1 AS i, 1.5 AS f, 'str' AS s, NOW() AS ts")
				if err != nil {
					observe(t, "字面量查询失败: %v", err)
					return
				}
				defer rows.Close()
				cts, err := rows.ColumnTypes()
				if err != nil {
					diff(t, "ColumnTypes 失败: %v", err)
					return
				}
				ref := []string{"NULL", "BIGINT", "DECIMAL", "VARCHAR", "DATETIME"}
				for i, ct := range cts {
					r := "?"
					if i < len(ref) {
						r = ref[i]
					}
					observe(t, "%s（MySQL 8.0 参考 type=%s）", metaInfo(ct), r)
				}
			})
		})
	}
}

// ------------------------------------------------------------
// 元数据类 SQL：SHOW / DESCRIBE / information_schema / 系统变量
// ------------------------------------------------------------
//
// 这些不是驱动 API，而是 Go 生态里迁移工具（golang-migrate、goose、atlas）、代码生成器
// （sqlc、ent、gorm gen）和调试工具会发的 SQL。属于语法层，只记录不判定，
// 结论进指导文档的"已知限制"一节。二进制路径顺带验证 COM_STMT_PREPARE 能否预处理这些语句。

func metaFmt(v any) string {
	var s string
	switch x := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		s = string(x)
	default:
		s = fmt.Sprint(x)
	}
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return s
}

// metaDump 读最多 maxRows 行，转成一段可读文本
func metaDump(rows *sql.Rows, maxRows int) (string, error) {
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "列=%v", cols)
	n := 0
	for n < maxRows && rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return b.String(), err
		}
		strs := make([]string, len(cols))
		for i, v := range vals {
			strs[i] = metaFmt(v)
		}
		fmt.Fprintf(&b, "\n      行%d=%q", n+1, strs)
		n++
	}
	return b.String(), rows.Err()
}

func TestMeta_Introspection(t *testing.T) {
	const tbl = "t_meta_i"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+` (
		id   INT AUTO_INCREMENT PRIMARY KEY,
		name VARCHAR(20) NOT NULL,
		qty  INT DEFAULT 0,
		KEY idx_name (name)
	)`)
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	// known 非空：该语句报错时记 [KNOWN-编号]，而不是只记录
	queries := []struct{ name, stmt, known string }{
		{"SHOW TABLES", "SHOW TABLES", ""},
		{"SHOW COLUMNS", "SHOW COLUMNS FROM " + tbl, ""},
		{"DESCRIBE", "DESCRIBE " + tbl, ""},
		// 二进制路径下 Create Table 一列里的换行会显示成 \012（A-10 的又一个例子），只记录
		{"SHOW CREATE TABLE", "SHOW CREATE TABLE " + tbl, ""},
		{"SHOW INDEX", "SHOW INDEX FROM " + tbl, ""},
		// B-21：大写表名报 relation does not exist，下面的小写版本可用
		{"information_schema.COLUMNS 标准列",
			"SELECT COLUMN_NAME, DATA_TYPE, IS_NULLABLE, CHARACTER_MAXIMUM_LENGTH, NUMERIC_PRECISION, NUMERIC_SCALE, COLUMN_DEFAULT " +
				"FROM information_schema.COLUMNS WHERE TABLE_NAME = '" + tbl + "' ORDER BY ORDINAL_POSITION", "B-21"},
		{"information_schema.COLUMNS MySQL 特有列",
			"SELECT COLUMN_NAME, COLUMN_TYPE, COLUMN_KEY, EXTRA FROM information_schema.COLUMNS WHERE TABLE_NAME = '" + tbl + "' ORDER BY ORDINAL_POSITION", "B-21"},
		{"information_schema.TABLES", "SELECT TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_NAME = '" + tbl + "'", "B-21"},
		{"information_schema.STATISTICS", "SELECT INDEX_NAME, COLUMN_NAME, NON_UNIQUE FROM information_schema.STATISTICS WHERE TABLE_NAME = '" + tbl + "'", "B-21"},
		// 阶段 5 首轮：大写表名报"relation does not exist"。MySQL 里 information_schema 的表名不区分大小写，
		// 而 GORM / golang-migrate 等工具多用小写书写，小写版本能否用才是影响生态的关键。
		{"information_schema.columns 小写",
			"SELECT column_name, data_type, is_nullable, character_maximum_length, numeric_precision, numeric_scale, column_default " +
				"FROM information_schema.columns WHERE table_name = '" + tbl + "' ORDER BY ordinal_position", ""},
		{"information_schema.columns 小写 MySQL 特有列",
			"SELECT column_name, column_type, column_key, extra FROM information_schema.columns WHERE table_name = '" + tbl + "' ORDER BY ordinal_position", ""},
		{"information_schema.tables 小写", "SELECT table_name, table_type FROM information_schema.tables WHERE table_name = '" + tbl + "'", ""},
		{"information_schema.statistics 小写", "SELECT index_name, column_name, non_unique FROM information_schema.statistics WHERE table_name = '" + tbl + "'", ""},
		{"服务端库编码（E-1）", "SELECT current_database(), pg_encoding_to_char(encoding) FROM pg_database WHERE datname = current_database()", ""},
		{"SHOW VARIABLES 排序规则", "SHOW VARIABLES LIKE 'collation%'", ""},
		{"VERSION()", "SELECT VERSION()", ""},
		{"@@version", "SELECT @@version, @@version_comment", ""},
		{"DATABASE()", "SELECT DATABASE(), SCHEMA()", ""},
		{"@@sql_mode", "SELECT @@sql_mode", ""},
		{"字符集变量", "SELECT @@character_set_client, @@character_set_results, @@character_set_connection, @@collation_connection", ""},
		{"SHOW VARIABLES 字符集", "SHOW VARIABLES LIKE 'character_set%'", ""},
		{"连接相关变量", "SELECT @@max_allowed_packet, @@wait_timeout, @@interactive_timeout, @@net_write_timeout", ""},
		{"SHOW WARNINGS", "SHOW WARNINGS", ""},
	}

	for _, proto := range []string{ProtoText, ProtoBinary} {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			for _, q := range queries {
				q := q
				t.Run(q.name, func(t *testing.T) {
					rows, err := metaRows(t, db, proto, q.stmt)
					if err != nil {
						code, msg, _ := mysqlErrCode(err)
						if q.known != "" {
							known(t, q.known, "不支持: code=%d msg=%q\n      SQL: %s", code, msg, q.stmt)
						} else {
							observe(t, "不支持: code=%d msg=%q\n      SQL: %s", code, msg, q.stmt)
						}
						return
					}
					defer rows.Close()
					dump, err := metaDump(rows, 5)
					if err != nil {
						observe(t, "读取结果失败: %v\n      已读到: %s", err, dump)
						return
					}
					observe(t, "%s", dump)
				})
			}
		})
	}
}
