package gausstest

import (
	"database/sql"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ============================================================
// 阶段 4：数据类型测试（开发方案 3.3 测试矩阵第四行，"测试重点，用例最多"）
//
// 与阶段 3 的分工：
//   阶段 3 测的是"参数怎么进去"（COM_STMT_EXECUTE 的参数编码），已发现 A-2a/A-3/A-4/A-6。
//   阶段 4 测的是"结果怎么出来"（结果集编码）和各类型本身的语义。
//
// 为了不让阶段 3 的参数编码缺陷污染本阶段，所有写入一律用 SQL 字面量（不带参数，走 COM_QUERY），
// 然后用两条路径读回：
//   text   —— db.Query 不带参数            → COM_QUERY，文本结果集
//   binary —— 显式 Prepare + Query(id)     → COM_STMT_EXECUTE，二进制结果集
// 两条路径读到的值都与期望比对，并记录 ColumnTypes 元数据。
// 只在一条路径出错 → 定位到该路径的结果集编码；两条都错 → 类型语义或存储层问题。
//
// 本文件已立案的结果集问题（UTF8 库全量轮后）：
//   A-7  二进制结果集 TIME 编码错误（负值 panic、超过 255 小时回绕、零值带负号）
//   A-8  二进制结果集 BIT 返回文本位串
//   A-10 二进制结果集里 BINARY/VARBINARY/BLOB/TEXT 被转成转义文本（\336\255...、\x6162...）或在 0x00 截断；
//        纯可打印 ASCII 不受影响，所以每类都配了一条纯 ASCII 的对照用例
//   A-11 超过 16MB 的结果行没有正确拆包（7.0.0-RC3 存在，7.0.0-LTS 不再复现，用例保留为正常断言）
//   B-22 TIMESTAMP 不随会话 time_zone 换算    B-23 ENUM 排序按字母序
// ============================================================

// readBoth 用两条结果集路径各读一次 id=1 的 v 列，返回各自扫描结果
type readResult struct {
	path string
	got  any
	err  error
	meta string
}

// errDriverPanic 标记"驱动在解析服务端数据时 panic 了"。
// 驱动默认信任服务端发来的数据，服务端编码出错时可能直接数组越界（A-7 就是这样发现的）。
// 不拦住的话，一个用例的 panic 会让整个 go test 进程退出，后面的用例全部不执行。
type errDriverPanic struct{ v any }

func (e errDriverPanic) Error() string {
	return fmt.Sprintf("驱动 panic（服务端返回的数据无法解析）: %v", e.v)
}

// guardPanic 在 defer 中调用，把当前协程里的 panic 转成 *err
func guardPanic(err *error) {
	if r := recover(); r != nil {
		*err = errDriverPanic{r}
	}
}

func readBothPaths(t *testing.T, db *sql.DB, tbl string, want any) []readResult {
	t.Helper()
	newTarget := func() any {
		if want == nil {
			var x any
			return &x
		}
		return reflect.New(reflect.TypeOf(want)).Interface()
	}
	scanRows := func(rows *sql.Rows, qerr error) (got any, meta string, err error) {
		if qerr != nil {
			return nil, "", qerr
		}
		defer guardPanic(&err) // 先注册，最后执行：rows.Close 之后再兜住 panic
		defer rows.Close()
		if cts, e := rows.ColumnTypes(); e == nil && len(cts) == 1 {
			ct := cts[0]
			nullable, _ := ct.Nullable()
			length, _ := ct.Length()
			prec, scale, _ := ct.DecimalSize()
			meta = fmt.Sprintf("DatabaseTypeName=%s ScanType=%v Nullable=%v Length=%d Decimal=%d,%d",
				ct.DatabaseTypeName(), ct.ScanType(), nullable, length, prec, scale)
		}
		if !rows.Next() {
			return nil, meta, fmt.Errorf("读不到行 (rows.Err=%v)", rows.Err())
		}
		target := newTarget()
		if err := rows.Scan(target); err != nil {
			return nil, meta, err
		}
		return reflect.ValueOf(target).Elem().Interface(), meta, nil
	}

	var out []readResult
	// text
	got, meta, err := scanRows(db.Query("SELECT v FROM " + tbl + " WHERE id = 1"))
	out = append(out, readResult{"text", got, err, meta})
	// binary
	st, err := db.Prepare("SELECT v FROM " + tbl + " WHERE id = ?")
	if err != nil {
		out = append(out, readResult{"binary", nil, fmt.Errorf("Prepare: %w", err), ""})
		return out
	}
	defer st.Close()
	got, meta, err = scanRows(st.Query(int64(1)))
	out = append(out, readResult{"binary", got, err, meta})
	return out
}

// ------------------------------------------------------------
// 核心：各类型往返（字面量写入 → 双路径读出）
// ------------------------------------------------------------

type typeCase struct {
	name string
	col  string // 列定义
	lit  string // 写入用的 SQL 字面量
	want any    // 期望读出；决定 Scan 目标类型；nil 表示期望 NULL
	dsn  string // 额外 DSN 参数（如 parseTime=true&loc=UTC）

	observeOnly bool   // true：只记录读到的值，不比对（格式不确定的类型）
	knownText   string // 文本结果集路径已立案编号
	knownBinary string // 二进制结果集路径已立案编号
}

func TestTypes_Roundtrip(t *testing.T) {
	const tbl = "t_types"
	tsUTC := "parseTime=true&loc=UTC"
	ts := func(y int, mo time.Month, d, h, mi, s, ns int) time.Time {
		return time.Date(y, mo, d, h, mi, s, ns, time.UTC)
	}

	cases := []typeCase{
		// ---------- 整数：边界值 ----------
		{name: "TINYINT 最小", col: "TINYINT", lit: "-128", want: int64(-128)},
		{name: "TINYINT 最大", col: "TINYINT", lit: "127", want: int64(127)},
		{name: "TINYINT_UNSIGNED 最大", col: "TINYINT UNSIGNED", lit: "255", want: int64(255)},
		{name: "SMALLINT 最小", col: "SMALLINT", lit: "-32768", want: int64(-32768)},
		{name: "SMALLINT_UNSIGNED 最大", col: "SMALLINT UNSIGNED", lit: "65535", want: int64(65535)},
		{name: "MEDIUMINT 最小", col: "MEDIUMINT", lit: "-8388608", want: int64(-8388608)},
		{name: "MEDIUMINT 最大", col: "MEDIUMINT", lit: "8388607", want: int64(8388607)},
		{name: "MEDIUMINT_UNSIGNED 最大", col: "MEDIUMINT UNSIGNED", lit: "16777215", want: int64(16777215)},
		{name: "INT 最小", col: "INT", lit: "-2147483648", want: int64(math.MinInt32)},
		{name: "INT 最大", col: "INT", lit: "2147483647", want: int64(math.MaxInt32)},
		{name: "INT_UNSIGNED 最大", col: "INT UNSIGNED", lit: "4294967295", want: int64(math.MaxUint32)},
		{name: "BIGINT 最小", col: "BIGINT", lit: "-9223372036854775808", want: int64(math.MinInt64)},
		{name: "BIGINT 最大", col: "BIGINT", lit: "9223372036854775807", want: int64(math.MaxInt64)},
		// 结果集里若丢了 UNSIGNED 标志，二进制路径会把它解成 -1，Scan 到 uint64 报错
		{name: "BIGINT_UNSIGNED 最大", col: "BIGINT UNSIGNED", lit: "18446744073709551615", want: uint64(math.MaxUint64)},
		{name: "BIGINT_UNSIGNED 超int64", col: "BIGINT UNSIGNED", lit: "9223372036854775808", want: uint64(math.MaxInt64) + 1},
		{name: "INT 显示宽度", col: "INT(3)", lit: "1234567", want: int64(1234567)}, // 显示宽度不影响存储
		{name: "INT ZEROFILL", col: "INT(5) ZEROFILL", lit: "42", want: int64(42), observeOnly: true},

		// ---------- 定点 / 浮点 ----------
		{name: "DECIMAL 高精度", col: "DECIMAL(20,6)", lit: "12345678901234.567890", want: "12345678901234.567890"},
		{name: "DECIMAL 补零", col: "DECIMAL(10,2)", lit: "1.5", want: "1.50"},
		{name: "DECIMAL 负零点零一", col: "DECIMAL(10,2)", lit: "-0.01", want: "-0.01"},
		{name: "DECIMAL 零", col: "DECIMAL(10,2)", lit: "0", want: "0.00"},
		{name: "DECIMAL 65位", col: "DECIMAL(65,30)", lit: "12345678901234567890123456789012345.123456789012345678901234567890", want: "12345678901234567890123456789012345.123456789012345678901234567890"},
		{name: "DECIMAL 四舍五入", col: "DECIMAL(10,2)", lit: "1.005", want: "1.01", observeOnly: true}, // MySQL 存 1.01（银行家/四舍五入实现各异，只记录）
		{name: "FLOAT", col: "FLOAT", lit: "3.14", want: float32(3.14)},
		{name: "FLOAT 大值", col: "FLOAT", lit: "3.4e38", want: float32(3.4e38)},
		{name: "DOUBLE 圆周率", col: "DOUBLE", lit: "3.141592653589793", want: 3.141592653589793},
		{name: "DOUBLE 1e308", col: "DOUBLE", lit: "1e308", want: 1e308},
		{name: "DOUBLE 极小", col: "DOUBLE", lit: "5e-324", want: 5e-324},
		{name: "DOUBLE 负零", col: "DOUBLE", lit: "-0.0", want: float64(0)},
		{name: "DOUBLE 科学计数写入", col: "DOUBLE", lit: "1.5e-10", want: 1.5e-10},

		// ---------- 字符串 ----------
		{name: "CHAR 尾随空格被去除", col: "CHAR(10)", lit: "'ab  '", want: "ab"}, // MySQL 读 CHAR 时去尾随空格
		{name: "CHAR 中文", col: "CHAR(10)", lit: "'中文'", want: "中文"},
		{name: "VARCHAR 尾随空格保留", col: "VARCHAR(10)", lit: "'ab  '", want: "ab  "},
		{name: "VARCHAR 前导空格", col: "VARCHAR(10)", lit: "'  ab'", want: "  ab"},
		{name: "VARCHAR 空串", col: "VARCHAR(10)", lit: "''", want: ""},
		{name: "VARCHAR 中文emoji", col: "VARCHAR(50)", lit: "'你好😀🚀'", want: "你好😀🚀"},
		{name: "VARCHAR 双写单引号", col: "VARCHAR(10)", lit: "'it''s'", want: "it's"}, // SQL 标准转义（不用反斜杠）
		// TEXT 家族：A-10 只影响非 ASCII 和控制字符，所以每种都用带中文、换行的值；
		// 另留一条纯英文的 TEXT 做对照（应两条路径都正确）
		{name: "TEXT 纯英文", col: "TEXT", lit: "'plain ascii'", want: "plain ascii"},
		{name: "TINYTEXT", col: "TINYTEXT", lit: "'tiny 短'", want: "tiny 短", knownBinary: "A-10"},
		{name: "TEXT", col: "TEXT", lit: "'text 文本'", want: "text 文本", knownBinary: "A-10"},
		{name: "MEDIUMTEXT", col: "MEDIUMTEXT", lit: "'medium 中'", want: "medium 中", knownBinary: "A-10"},
		{name: "LONGTEXT", col: "LONGTEXT", lit: "'long 长'", want: "long 长", knownBinary: "A-10"},
		{name: "TEXT 含换行制表", col: "TEXT", lit: "'l1\nl2\tend'", want: "l1\nl2\tend", knownBinary: "A-10"},

		// ---------- 二进制 ----------
		// A-10：二进制结果集里 BINARY 读成 \x6162...（十六进制文本），BLOB 读成 \336\255...（八进制转义），
		// VARBINARY 在 0x00 处截断。可打印字节的对照用例应两条路径都正确。
		{name: "BINARY 零填充", col: "BINARY(4)", lit: "'ab'", want: []byte{'a', 'b', 0, 0}, knownBinary: "A-10"}, // MySQL 右侧补 0x00
		{name: "VARBINARY 含零字节", col: "VARBINARY(10)", lit: "UNHEX('00FF10')", want: []byte{0x00, 0xFF, 0x10}, knownBinary: "A-10"},
		{name: "VARBINARY 无零字节", col: "VARBINARY(10)", lit: "UNHEX('DEADBEEF')", want: []byte{0xDE, 0xAD, 0xBE, 0xEF}, knownBinary: "A-10"},
		{name: "BLOB", col: "BLOB", lit: "UNHEX('DEADBEEF')", want: []byte{0xDE, 0xAD, 0xBE, 0xEF}, knownBinary: "A-10"},
		{name: "BLOB 可打印字节", col: "BLOB", lit: "UNHEX('616263')", want: []byte("abc")},
		{name: "BLOB 空", col: "BLOB", lit: "''", want: []byte{}},
		{name: "LONGBLOB", col: "LONGBLOB", lit: "UNHEX('00')", want: []byte{0}, knownBinary: "A-10"},

		// ---------- 布尔 / BIT ----------
		{name: "TINYINT1 真", col: "TINYINT(1)", lit: "1", want: true},
		{name: "TINYINT1 假", col: "TINYINT(1)", lit: "0", want: false},
		{name: "BOOLEAN 真", col: "BOOLEAN", lit: "TRUE", want: int64(1)},
		{name: "BOOL 假", col: "BOOL", lit: "FALSE", want: int64(0)},
		// MySQL 两条路径都返回按位打包的原始字节；A-8：dolphin 二进制路径返回 "10101010" 这样的 ASCII 位串
		{name: "BIT1", col: "BIT(1)", lit: "b'1'", want: []byte{0x01}, knownBinary: "A-8"},
		{name: "BIT8", col: "BIT(8)", lit: "b'10101010'", want: []byte{0xAA}, knownBinary: "A-8"},
		{name: "BIT64", col: "BIT(64)", lit: "b'1'", want: []byte{0, 0, 0, 0, 0, 0, 0, 1}, knownBinary: "A-8"},

		// ---------- 时间（parseTime=true, loc=UTC）----------
		{name: "DATE", col: "DATE", lit: "'2024-02-29'", want: ts(2024, 2, 29, 0, 0, 0, 0), dsn: tsUTC},
		{name: "DATE 最小", col: "DATE", lit: "'1000-01-01'", want: ts(1000, 1, 1, 0, 0, 0, 0), dsn: tsUTC},
		{name: "DATE 最大", col: "DATE", lit: "'9999-12-31'", want: ts(9999, 12, 31, 0, 0, 0, 0), dsn: tsUTC},
		{name: "DATETIME", col: "DATETIME", lit: "'2024-02-29 13:45:30'", want: ts(2024, 2, 29, 13, 45, 30, 0), dsn: tsUTC},
		{name: "DATETIME6 微秒", col: "DATETIME(6)", lit: "'2024-02-29 13:45:30.123456'", want: ts(2024, 2, 29, 13, 45, 30, 123456000), dsn: tsUTC},
		{name: "DATETIME3 毫秒", col: "DATETIME(3)", lit: "'2024-02-29 13:45:30.123'", want: ts(2024, 2, 29, 13, 45, 30, 123000000), dsn: tsUTC},
		{name: "DATETIME 最小", col: "DATETIME", lit: "'1000-01-01 00:00:00'", want: ts(1000, 1, 1, 0, 0, 0, 0), dsn: tsUTC},
		{name: "DATETIME 最大", col: "DATETIME", lit: "'9999-12-31 23:59:59'", want: ts(9999, 12, 31, 23, 59, 59, 0), dsn: tsUTC},
		{name: "DATETIME 1970前", col: "DATETIME", lit: "'1969-07-20 20:17:40'", want: ts(1969, 7, 20, 20, 17, 40, 0), dsn: tsUTC},
		{name: "TIMESTAMP", col: "TIMESTAMP", lit: "'2024-02-29 13:45:30'", want: ts(2024, 2, 29, 13, 45, 30, 0), dsn: tsUTC + "&time_zone=%27%2B00%3A00%27"},
		{name: "TIMESTAMP6", col: "TIMESTAMP(6)", lit: "'2024-02-29 13:45:30.654321'", want: ts(2024, 2, 29, 13, 45, 30, 654321000), dsn: tsUTC + "&time_zone=%27%2B00%3A00%27"},
		{name: "TIME", col: "TIME", lit: "'13:45:30'", want: "13:45:30"}, // 驱动不把 TIME 解析成 time.Time
		{name: "TIME6", col: "TIME(6)", lit: "'13:45:30.123456'", want: "13:45:30.123456"},
		// A-7：二进制结果集的 TIME 编码。
		//   负值：每个分量都被存成负数（-30 分 → 226，-2 分 → 254），驱动按 0~59 查表越界 panic
		//   超 24h：总小时数直接塞进 1 字节的"小时"字段，没用"天数"字段，838 → 838-768 = 70
		//   零值：被标成负数，读出 -00:00:00
		{name: "TIME 负值", col: "TIME", lit: "'-12:30:00'", want: "-12:30:00", knownBinary: "A-7"},
		{name: "TIME 负值带秒", col: "TIME", lit: "'-01:02:03'", want: "-01:02:03", knownBinary: "A-7"},
		{name: "TIME 超24h", col: "TIME", lit: "'838:59:59'", want: "838:59:59", knownBinary: "A-7"}, // MySQL TIME 上限
		{name: "TIME 25小时", col: "TIME", lit: "'25:00:00'", want: "25:00:00"},                        // 对照：超 24h 但没超 255，应正确
		{name: "TIME 零", col: "TIME", lit: "'00:00:00'", want: "00:00:00", knownBinary: "A-7"},
		{name: "YEAR", col: "YEAR", lit: "2024", want: int64(2024)},
		{name: "YEAR 两位", col: "YEAR", lit: "'99'", want: int64(1999), observeOnly: true},

		// ---------- ENUM / SET / JSON ----------
		{name: "ENUM", col: "ENUM('a','b','c')", lit: "'b'", want: "b"},
		{name: "ENUM 中文", col: "ENUM('苹果','香蕉')", lit: "'香蕉'", want: "香蕉"},
		{name: "SET 多值", col: "SET('x','y','z')", lit: "'x,z'", want: "x,z"},
		{name: "SET 乱序写入", col: "SET('x','y','z')", lit: "'z,x'", want: "x,z"}, // MySQL 按定义顺序规范化
		{name: "SET 空", col: "SET('x','y','z')", lit: "''", want: ""},
		{name: "JSON 对象", col: "JSON", lit: `'{"a":1,"b":[1,2]}'`, want: "", observeOnly: true},
		{name: "JSON 中文", col: "JSON", lit: `'{"名字":"张三"}'`, want: "", observeOnly: true},

		// ---------- NULL ----------
		{name: "NULL INT", col: "INT", lit: "NULL", want: nil},
		{name: "NULL VARCHAR", col: "VARCHAR(10)", lit: "NULL", want: nil},
		{name: "NULL DATETIME", col: "DATETIME", lit: "NULL", want: nil, dsn: tsUTC},
		{name: "NULL DECIMAL", col: "DECIMAL(10,2)", lit: "NULL", want: nil},
		{name: "NULL BLOB", col: "BLOB", lit: "NULL", want: nil},
	}

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t, cfg.DSNWith(ProtoBinary, c.dsn))
			mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
			if _, err := db.Exec("CREATE TABLE " + tbl + " (id INT AUTO_INCREMENT PRIMARY KEY, v " + c.col + " NULL)"); err != nil {
				diff(t, "建表失败（列类型 %s 可能不支持）: %v", c.col, err)
				return
			}
			t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })
			if _, err := db.Exec("INSERT INTO " + tbl + " (v) VALUES (" + c.lit + ")"); err != nil {
				diff(t, "字面量写入失败: %v  SQL: INSERT ... VALUES (%s)", err, c.lit)
				return
			}

			for _, r := range readBothPaths(t, db, tbl, c.want) {
				issue := c.knownText
				if r.path == "binary" {
					issue = c.knownBinary
				}
				report := func(format string, args ...any) {
					if issue != "" {
						known(t, issue, format, args...)
						return
					}
					diff(t, format, args...)
				}
				if r.meta != "" {
					observe(t, "[%s] 列元数据 %s", r.path, r.meta)
				}
				if r.err != nil {
					report("[%s] 读取失败: %v", r.path, r.err)
					continue
				}
				if c.observeOnly {
					observe(t, "[%s] 读到 %T(%s)  (参考值 %s)", r.path, r.got, describe(r.got), describe(c.want))
					continue
				}
				if c.want == nil {
					if r.got != nil {
						report("[%s] 期望 NULL，读出 %T(%v)", r.path, r.got, r.got)
					}
					continue
				}
				if !valuesEqual(r.got, c.want) {
					report("[%s] 往返不一致: 字面量 %s → 读出 %T(%s)，期望 %s", r.path, c.lit, r.got, describe(r.got), describe(c.want))
				} else if issue != "" {
					t.Logf("注意：已立案问题 %s 本次未复现", issue)
				}
			}
		})
	}
}

// ------------------------------------------------------------
// 时间：parseTime 开关、loc、时区
// ------------------------------------------------------------

// parseTime=false 时，时间列以字符串形式返回；Scan 到 time.Time 应报错
func TestTypes_ParseTimeOff(t *testing.T) {
	const tbl = "t_ptoff"
	db := openDB(t, cfg.DSN(ProtoBinary)) // 不带 parseTime
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, d DATE, dt DATETIME(6), ts TIMESTAMP NULL)")
	mustExec(t, db, "INSERT INTO "+tbl+" VALUES (1, '2024-02-29', '2024-02-29 13:45:30.123456', '2024-02-29 13:45:30')")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	type probe struct {
		name string
		q    func() (*sql.Rows, error)
	}
	st, err := db.Prepare("SELECT d, dt, ts FROM " + tbl + " WHERE id = ?")
	if err != nil {
		t.Fatalf("Prepare 失败: %v", err)
	}
	defer st.Close()
	probes := []probe{
		{"text", func() (*sql.Rows, error) { return db.Query("SELECT d, dt, ts FROM " + tbl + " WHERE id = 1") }},
		{"binary", func() (*sql.Rows, error) { return st.Query(int64(1)) }},
	}
	for _, p := range probes {
		p := p
		t.Run(p.name, func(t *testing.T) {
			// 扫到 string
			rows, err := p.q()
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			var d, dt, ts string
			if rows.Next() {
				if err := rows.Scan(&d, &dt, &ts); err != nil {
					rows.Close()
					diff(t, "parseTime=false 扫到 string 失败: %v", err)
					return
				}
			}
			rows.Close()
			assertEq(t, "DATE 字符串", d, "2024-02-29")
			assertEq(t, "DATETIME(6) 字符串", dt, "2024-02-29 13:45:30.123456")
			assertEq(t, "TIMESTAMP 字符串", ts, "2024-02-29 13:45:30")

			// 扫到 time.Time：MySQL 驱动在 parseTime=false 时会报错，这是 Go 用户最常踩的坑
			rows, err = p.q()
			if err != nil {
				t.Fatalf("第二次查询失败: %v", err)
			}
			var tm time.Time
			if rows.Next() {
				var a, b string
				err = rows.Scan(&a, &tm, &b)
			}
			rows.Close()
			if err == nil {
				observe(t, "parseTime=false 下 DATETIME 扫到 time.Time 成功: %v（MySQL 驱动预期报错）", tm)
			} else {
				observe(t, "parseTime=false 下 DATETIME 扫到 time.Time 报错（与 MySQL 一致）: %v", err)
			}
		})
	}
}

// loc 参数只影响客户端把墙上时间解释成哪个时区，不改变墙上时间本身
func TestTypes_Loc(t *testing.T) {
	const tbl = "t_loc"
	setup := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, setup, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, setup, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, dt DATETIME)")
	mustExec(t, setup, "INSERT INTO "+tbl+" VALUES (1, '2024-02-29 13:45:30')")
	t.Cleanup(func() { _, _ = setup.Exec("DROP TABLE IF EXISTS " + tbl) })

	for _, loc := range []string{"UTC", "Asia%2FShanghai", "America%2FNew_York", "Local"} {
		loc := loc
		t.Run(loc, func(t *testing.T) {
			db := openDB(t, cfg.DSNWith(ProtoBinary, "parseTime=true&loc="+loc))
			for _, r := range readBothPathsCol(t, db, tbl, "dt", time.Time{}) {
				if r.err != nil {
					diff(t, "[%s] 读取失败: %v", r.path, r.err)
					continue
				}
				tm := r.got.(time.Time)
				assertEq(t, "["+r.path+"] 墙上时间", tm.Format("2006-01-02 15:04:05"), "2024-02-29 13:45:30")
				observe(t, "[%s] loc=%s → %s (Location=%s)", r.path, loc, tm.Format(time.RFC3339), tm.Location())
			}
		})
	}
}

// readBothPathsCol 与 readBothPaths 相同，但可指定列名
func readBothPathsCol(t *testing.T, db *sql.DB, tbl, col string, want any) []readResult {
	t.Helper()
	// scanOne 读一行一列；panic 会被 guardPanic 转成 err
	scanOne := func(rows *sql.Rows, qerr error) (got any, err error) {
		if qerr != nil {
			return nil, qerr
		}
		defer guardPanic(&err)
		defer rows.Close()
		if !rows.Next() {
			return nil, fmt.Errorf("读不到行 (rows.Err=%v)", rows.Err())
		}
		target := reflect.New(reflect.TypeOf(want)).Interface()
		if err := rows.Scan(target); err != nil {
			return nil, err
		}
		return reflect.ValueOf(target).Elem().Interface(), nil
	}

	var out []readResult
	got, err := scanOne(db.Query("SELECT " + col + " FROM " + tbl + " WHERE id = 1"))
	out = append(out, readResult{"text", got, err, ""})

	st, err := db.Prepare("SELECT " + col + " FROM " + tbl + " WHERE id = ?")
	if err != nil {
		out = append(out, readResult{"binary", nil, fmt.Errorf("Prepare: %w", err), ""})
		return out
	}
	defer st.Close()
	got, err = scanOne(st.Query(int64(1)))
	out = append(out, readResult{"binary", got, err, ""})
	return out
}

// TIMESTAMP 应随会话时区转换，DATETIME 不应；这是 MySQL 两种类型最核心的区别。
//
// B-22：UTF8 库首轮发现 SET time_zone 能设、能读回，但 TIMESTAMP 读出来不随它变。
// 推测 dolphin 的 time_zone 只是个 MySQL 兼容变量，没有联动 openGauss 自己的 TimeZone 参数，
// 所以这里顺带把 openGauss 侧的 current_setting('TimeZone') 也打出来，看它变没变。
func TestTypes_TimeZone(t *testing.T) {
	const tbl = "t_tz"
	tzDSN := func(tz string) string {
		return "parseTime=true&loc=UTC&time_zone=%27" + strings.ReplaceAll(tz, "+", "%2B") + "%27"
	}

	// 用 +00:00 会话写入
	w := openDB(t, cfg.DSNWith(ProtoBinary, tzDSN("+00:00")))
	mustExec(t, w, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, w, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, dt DATETIME, ts TIMESTAMP NULL)")
	mustExec(t, w, "INSERT INTO "+tbl+" VALUES (1, '2024-02-29 13:45:30', '2024-02-29 13:45:30')")
	t.Cleanup(func() { _, _ = w.Exec("DROP TABLE IF EXISTS " + tbl) })

	var tz sql.NullString
	_ = w.QueryRow("SELECT @@session.time_zone").Scan(&tz)
	observe(t, "写入会话 @@session.time_zone = %q", tz.String)

	cases := []struct {
		tz     string
		wantDT string // DATETIME 永远不变
		wantTS string // TIMESTAMP 按 MySQL 语义随会话时区变
	}{
		{"+00:00", "2024-02-29 13:45:30", "2024-02-29 13:45:30"},
		{"+08:00", "2024-02-29 13:45:30", "2024-02-29 21:45:30"},
		{"-05:00", "2024-02-29 13:45:30", "2024-02-29 08:45:30"},
	}
	for _, c := range cases {
		c := c
		t.Run("读取时区"+c.tz, func(t *testing.T) {
			db := openDB(t, cfg.DSNWith(ProtoBinary, tzDSN(c.tz)))
			var got, pgTZ sql.NullString
			_ = db.QueryRow("SELECT @@session.time_zone").Scan(&got)
			if err := db.QueryRow("SELECT current_setting('TimeZone')").Scan(&pgTZ); err != nil {
				observe(t, "@@session.time_zone = %q；openGauss TimeZone 查询失败: %v", got.String, err)
			} else {
				observe(t, "@@session.time_zone = %q；openGauss TimeZone = %q", got.String, pgTZ.String)
			}

			for _, r := range readBothPathsCol(t, db, tbl, "dt", time.Time{}) {
				if r.err != nil {
					diff(t, "[%s] DATETIME 读取失败: %v", r.path, r.err)
					continue
				}
				assertEq(t, "["+r.path+"] DATETIME 不随时区变", r.got.(time.Time).Format("2006-01-02 15:04:05"), c.wantDT)
			}
			for _, r := range readBothPathsCol(t, db, tbl, "ts", time.Time{}) {
				if r.err != nil {
					diff(t, "[%s] TIMESTAMP 读取失败: %v", r.path, r.err)
					continue
				}
				gotTS := r.got.(time.Time).Format("2006-01-02 15:04:05")
				if gotTS == c.wantTS {
					t.Logf("[%s] TIMESTAMP 在 %s 下 = %s，与 MySQL 语义一致", r.path, c.tz, gotTS)
				} else {
					known(t, "B-22", "[%s] TIMESTAMP 在会话时区 %s 下读出 %s，MySQL 应为 %s", r.path, c.tz, gotTS, c.wantTS)
				}
			}
		})
	}
}

// 零日期：MySQL 在非严格模式下允许 '0000-00-00'；openGauss sql_mode 含 no_zero_date
func TestTypes_ZeroDate(t *testing.T) {
	const tbl = "t_zerodate"
	db := openDB(t, cfg.DSNWith(ProtoBinary, "parseTime=true&loc=UTC"))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, d DATE, dt DATETIME)")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	if _, err := db.Exec("INSERT INTO " + tbl + " VALUES (1, '0000-00-00', '0000-00-00 00:00:00')"); err != nil {
		observe(t, "零日期写入被拒绝: %v（MySQL 严格模式同样拒绝；宽松模式接受）", err)
		return
	}
	observe(t, "零日期写入成功")
	for _, r := range readBothPathsCol(t, db, tbl, "dt", time.Time{}) {
		if r.err != nil {
			observe(t, "[%s] 零日期 parseTime 读取: %v（驱动默认对零日期返回错误，除非 zeroDateTimeBehavior）", r.path, r.err)
		} else {
			observe(t, "[%s] 零日期读为 %v", r.path, r.got)
		}
	}
}

// ------------------------------------------------------------
// 字符串 / 二进制细节
// ------------------------------------------------------------

func TestTypes_StringLength(t *testing.T) {
	const tbl = "t_strlen"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, v VARCHAR(5))")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	// 超长写入：MySQL 严格模式报 1406 Data too long
	_, err := db.Exec("INSERT INTO " + tbl + " VALUES (1, 'abcdefgh')")
	if err == nil {
		var v string
		_ = db.QueryRow("SELECT v FROM " + tbl + " WHERE id = 1").Scan(&v)
		observe(t, "VARCHAR(5) 写入 8 字符未报错，存为 %q（MySQL 严格模式报 1406，宽松模式截断为 abcde）", v)
	} else {
		code, msg, _ := mysqlErrCode(err)
		observe(t, "VARCHAR(5) 写入 8 字符: code=%d msg=%q（MySQL 严格模式 1406）", code, msg)
	}

	// 5 个中文字符（15 字节）应能存进 VARCHAR(5)——长度按字符算
	if _, err := db.Exec("INSERT INTO " + tbl + " VALUES (2, '一二三四五')"); err != nil {
		diff(t, "VARCHAR(5) 存 5 个中文失败（长度应按字符而非字节计）: %v", err)
	} else {
		var v string
		_ = db.QueryRow("SELECT v FROM " + tbl + " WHERE id = 2").Scan(&v)
		assertEq(t, "5 个中文字符往返", v, "一二三四五")
		var l1, l2 int64
		_ = db.QueryRow("SELECT CHAR_LENGTH(v), LENGTH(v) FROM " + tbl + " WHERE id = 2").Scan(&l1, &l2)
		assertEq(t, "CHAR_LENGTH", l1, int64(5))
		assertEq(t, "LENGTH (字节)", l2, int64(15))
	}
}

// 系统地看 Scan 到 interface{} 时各列拿到的 Go 类型（ORM、通用导出工具都依赖这个）
func TestTypes_ScanToInterface(t *testing.T) {
	const tbl = "t_iface"
	db := openDB(t, cfg.DSNWith(ProtoBinary, "parseTime=true&loc=UTC"))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+` (id INT PRIMARY KEY,
		c_int INT, c_bigint BIGINT, c_ubigint BIGINT UNSIGNED, c_dec DECIMAL(10,2),
		c_float FLOAT, c_double DOUBLE, c_char CHAR(5), c_varchar VARCHAR(10), c_text TEXT,
		c_blob BLOB, c_date DATE, c_dt DATETIME, c_time TIME, c_year YEAR,
		c_enum ENUM('a','b'), c_bool TINYINT(1), c_json JSON)`)
	mustExec(t, db, "INSERT INTO "+tbl+` VALUES (1,
		1, 2, 3, 4.50, 5.5, 6.6, 'c', 'vc', 'txt',
		UNHEX('FF'), '2024-02-29', '2024-02-29 13:45:30', '13:45:30', 2024,
		'a', 1, '{"k":"v"}')`)
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	cols := []string{"c_int", "c_bigint", "c_ubigint", "c_dec", "c_float", "c_double", "c_char", "c_varchar",
		"c_text", "c_blob", "c_date", "c_dt", "c_time", "c_year", "c_enum", "c_bool", "c_json"}
	// MySQL + go-sql-driver 的典型类型：整数 int64、浮点 float64、时间 time.Time、其余 []byte
	mysqlTypical := map[string]string{
		"c_int": "int64", "c_bigint": "int64", "c_ubigint": "uint64", "c_dec": "[]uint8",
		"c_float": "float32", "c_double": "float64", "c_char": "[]uint8", "c_varchar": "[]uint8",
		"c_text": "[]uint8", "c_blob": "[]uint8", "c_date": "time.Time", "c_dt": "time.Time",
		"c_time": "[]uint8", "c_year": "int64", "c_enum": "[]uint8", "c_bool": "int64", "c_json": "[]uint8",
	}
	// 二进制路径与文本路径不同的地方——这是 go-sql-driver 自己的规则，连 MySQL 也一样，不算 dolphin 的差异：
	// 无符号 BIGINT 在二进制结果集里，值不超过 int64 上限时给 int64，超过时给数字字符串（[]uint8）
	binaryTypical := map[string]string{"c_ubigint": "int64"}
	// 顺带核对值：c_blob 存的是 0xFF，二进制路径若读成 \377（5C333737）即 A-10
	wantValue := map[string]string{"c_blob": "FF"}
	sel := "SELECT " + strings.Join(cols, ", ") + " FROM " + tbl + " WHERE id = "

	st, err := db.Prepare(sel + "?")
	if err != nil {
		t.Fatalf("Prepare 失败: %v", err)
	}
	defer st.Close()
	paths := []struct {
		name string
		q    func() (*sql.Rows, error)
	}{
		{"text", func() (*sql.Rows, error) { return db.Query(sel + "1") }},
		{"binary", func() (*sql.Rows, error) { return st.Query(int64(1)) }},
	}
	for _, p := range paths {
		p := p
		t.Run(p.name, func(t *testing.T) {
			rows, err := p.q()
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			defer rows.Close()
			if !rows.Next() {
				t.Fatalf("无数据")
			}
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatalf("Scan 失败: %v", err)
			}
			for i, col := range cols {
				gotType := fmt.Sprintf("%T", vals[i])
				if vals[i] == nil {
					gotType = "<nil>"
				}
				typical := mysqlTypical[col]
				if bt, ok := binaryTypical[col]; ok && p.name == "binary" {
					typical = bt
				}
				mark := ""
				if gotType != typical {
					mark = "  ← MySQL 典型为 " + typical
				}
				if wv, ok := wantValue[col]; ok && describe(vals[i]) != wv {
					mark += "  ← 值应为 " + wv
				}
				observe(t, "[%s] %-10s → %-10s %s%s", p.name, col, gotType, describe(vals[i]), mark)
			}
		})
	}
}

// 常见的跨类型 Scan（依赖 database/sql 的转换规则，两条路径应一致）
func TestTypes_ScanConversions(t *testing.T) {
	const tbl = "t_conv"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, i INT, s VARCHAR(10), d DECIMAL(10,2), f DOUBLE, b TINYINT(1))")
	mustExec(t, db, "INSERT INTO "+tbl+" VALUES (1, 42, '42', 1.50, 3.25, 1)")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	probes := []struct {
		name string
		col  string
		want any
	}{
		{"INT→string", "i", "42"},
		{"INT→float64", "i", float64(42)},
		{"INT→bool", "b", true},
		{"VARCHAR '42'→int64", "s", int64(42)},
		{"VARCHAR '42'→float64", "s", float64(42)},
		{"DECIMAL→string", "d", "1.50"},
		{"DECIMAL→float64", "d", 1.5},
		{"DOUBLE→string", "f", "3.25"},
		{"DOUBLE→float32", "f", float32(3.25)},
		{"TINYINT1→int64", "b", int64(1)},
		{"TINYINT1→string", "b", "1"},
	}
	for _, p := range probes {
		p := p
		t.Run(p.name, func(t *testing.T) {
			for _, r := range readBothPathsCol(t, db, tbl, p.col, p.want) {
				if r.err != nil {
					observe(t, "[%s] %s 失败: %v", r.path, p.name, r.err)
					continue
				}
				if !valuesEqual(r.got, p.want) {
					diff(t, "[%s] %s: 读出 %v，期望 %v", r.path, p.name, describe(r.got), describe(p.want))
				}
			}
		})
	}
}

// ENUM / SET 的约束行为
func TestTypes_EnumSet(t *testing.T) {
	const tbl = "t_enumset"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, e ENUM('small','medium','large'), s SET('r','g','b'))")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	// 非法 ENUM 值：MySQL 严格模式报 1265
	if _, err := db.Exec("INSERT INTO " + tbl + " VALUES (1, 'huge', 'r')"); err == nil {
		var e string
		_ = db.QueryRow("SELECT e FROM " + tbl + " WHERE id = 1").Scan(&e)
		observe(t, "非法 ENUM 值写入未报错，存为 %q（MySQL 严格模式报 1265，宽松模式存空串）", e)
	} else {
		code, msg, _ := mysqlErrCode(err)
		observe(t, "非法 ENUM 值: code=%d msg=%q（MySQL 严格模式 1265）", code, msg)
	}

	// ENUM 按索引写入（MySQL 允许 INSERT 数字 2 表示第 2 个值）
	if _, err := db.Exec("INSERT INTO " + tbl + " VALUES (2, 2, 'g,b')"); err != nil {
		observe(t, "ENUM 按数字索引写入报错: %v（MySQL 允许）", err)
	} else {
		var e string
		_ = db.QueryRow("SELECT e FROM " + tbl + " WHERE id = 2").Scan(&e)
		observe(t, "ENUM 按数字索引 2 写入，读出 %q（MySQL 为 medium）", e)
	}

	// ENUM 排序按定义顺序而非字典序
	mustExec(t, db, "INSERT INTO "+tbl+" VALUES (3, 'large', 'r'), (4, 'small', 'b'), (5, 'medium', 'g,r')")
	rows, err := db.Query("SELECT e FROM " + tbl + " WHERE id >= 3 ORDER BY e")
	if err != nil {
		t.Fatalf("排序查询失败: %v", err)
	}
	var order []string
	for rows.Next() {
		var e string
		_ = rows.Scan(&e)
		order = append(order, e)
	}
	rows.Close()
	if strings.Join(order, ",") == "small,medium,large" {
		t.Logf("ENUM ORDER BY 按定义顺序，与 MySQL 一致")
	} else {
		known(t, "B-23", "ENUM ORDER BY 结果 %v，MySQL 按定义顺序应为 [small medium large]", order)
	}

	// SET 规范化：'g,r' 应存为 'r,g'
	var s string
	_ = db.QueryRow("SELECT s FROM " + tbl + " WHERE id = 5").Scan(&s)
	assertEq(t, "SET 'g,r' 规范化", s, "r,g")

	// FIND_IN_SET
	var cnt int64
	if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl + " WHERE FIND_IN_SET('g', s) > 0").Scan(&cnt); err != nil {
		observe(t, "FIND_IN_SET 报错: %v", err)
	} else {
		assertEq(t, "FIND_IN_SET('g') 命中数", cnt, int64(2))
	}
}

// ------------------------------------------------------------
// 大字段：服务端 → 客户端的多包结果集（A-5 的镜像方向）
// ------------------------------------------------------------
//
// MySQL 协议单个包最多 16MB-1 字节，更大的结果行必须拆成多个包发。
// UTF8 库首轮：1MB、5MB 正常，17MB 文本路径"没数据也不报错"、二进制路径 commands out of sync，
// 驱动还报了 "unexpected sequence nr: expected 4, got 120"——120 就是字母 x 的 ASCII 码，
// 说明驱动把数据内容当成了包头在读，服务端没有正确拆包。立案 A-11。
//
// 调整：
//   1. 加一条 16MB 差 1KB 的用例卡边界：它能过、17MB 不能过，就说明问题正好出在"要不要拆包"
//   2. 两条路径各用一个独立的单连接池（openIsolatedDB）。首轮两条路径共用一个池，
//      文本路径读坏的连接会被二进制路径接着用，二进制那边的报错可能只是连带
//   3. 读完后在同一条连接上再跑一次 SELECT 1，看这条连接是不是已经坏了
//
// 7.0.0-LTS 实测：17MB 两条路径都能完整读回，A-11 不再复现。用例原样保留，
// 17MB 改为必须成功，以后再读不出来会直接判 [DIFF]。
func TestTypes_LargeResult(t *testing.T) {
	const tbl = "t_largeres"
	db := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, v LONGTEXT)")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	sizes := []struct {
		name   string
		n      int
		mustOK bool
		issue  string // 已立案编号：失败记 KNOWN
	}{
		{"1MB", 1 << 20, true, ""},
		{"5MB", 5 << 20, false, ""},               // 超过服务端上报的 4MB（首轮已确认能过）
		{"16MB差1KB", (16 << 20) - 1024, false, ""}, // 刚好还能放进一个包
		{"17MB", 17 << 20, true, ""},               // 必须拆包；RC3 读不出（A-11），LTS 不再复现，按正常用例断言
	}
	for i, sz := range sizes {
		sz, id := sz, i+1
		t.Run(sz.name, func(t *testing.T) {
			// 在服务端生成，不经过参数编码（避开 A-5）
			if _, err := db.Exec(fmt.Sprintf("INSERT INTO %s VALUES (%d, REPEAT('x', %d))", tbl, id, sz.n)); err != nil {
				observe(t, "%s 服务端 REPEAT 生成失败: %v", sz.name, err)
				return
			}
			var l int64
			if err := db.QueryRow(fmt.Sprintf("SELECT LENGTH(v) FROM %s WHERE id = %d", tbl, id)).Scan(&l); err == nil && l != int64(sz.n) {
				observe(t, "%s 服务端 LENGTH=%d（期望 %d），REPEAT 可能被截断", sz.name, l, sz.n)
			}

			// fail 统一归类：已立案 → KNOWN；必须成功或 hard（无论大小都不该发生）→ DIFF；其余只记录
			fail := func(hard bool, format string, args ...any) {
				switch {
				case sz.issue != "":
					known(t, sz.issue, format, args...)
				case sz.mustOK || hard:
					diff(t, format, args...)
				default:
					observe(t, format, args...)
				}
			}
			// read 读一次并比对；返回 true 表示读回一致
			read := func(path string, rows *sql.Rows, err error) bool {
				if err != nil {
					fail(false, "[%s] %s 查询失败: %v", path, sz.name, err)
					return false
				}
				defer rows.Close()
				var v string
				if !rows.Next() {
					fail(true, "[%s] %s 无数据 rows.Err=%v", path, sz.name, rows.Err())
					return false
				}
				if err := rows.Scan(&v); err != nil {
					fail(false, "[%s] %s Scan 失败: %v", path, sz.name, err)
					return false
				}
				switch {
				case len(v) != sz.n:
					fail(false, "[%s] %s 长度不符: 读 %d 期望 %d", path, sz.name, len(v), sz.n)
					return false
				case strings.Count(v, "x") != sz.n:
					fail(true, "[%s] %s 内容有非 x 字符", path, sz.name)
					return false
				}
				observe(t, "[%s] %s 读回一致", path, sz.name)
				return true
			}
			// afterCheck 读完之后在同一个单连接池上跑 SELECT 1，看连接有没有被弄坏
			afterCheck := func(path string, conn *sql.DB) {
				var one int
				if err := conn.QueryRow("SELECT 1").Scan(&one); err != nil {
					observe(t, "[%s] %s 读取出错后，同一连接上 SELECT 1 失败: %v", path, sz.name, err)
				} else if one != 1 {
					observe(t, "[%s] %s 读取出错后，同一连接上 SELECT 1 返回 %d", path, sz.name, one)
				} else {
					observe(t, "[%s] %s 读取出错后，同一连接池上 SELECT 1 正常（也可能是驱动已丢弃坏连接、新建了一条）", path, sz.name)
				}
			}

			// text：独立单连接池，无参查询 → COM_QUERY
			textDB := openIsolatedDB(t, cfg.DSN(ProtoText))
			start := time.Now()
			rowsText, errText := textDB.Query(fmt.Sprintf("SELECT v FROM %s WHERE id = %d", tbl, id))
			okText := read("text", rowsText, errText)
			if !okText {
				afterCheck("text", textDB)
			}
			t.Logf("text 路径耗时 %v", time.Since(start))

			// binary：另一个独立单连接池，Prepare + Query → COM_STMT_EXECUTE
			binDB := openIsolatedDB(t, cfg.DSN(ProtoBinary))
			st, err := binDB.Prepare("SELECT v FROM " + tbl + " WHERE id = ?")
			if err != nil {
				t.Fatalf("Prepare 失败: %v", err)
			}
			defer st.Close()
			start = time.Now()
			rowsBin, errBin := st.Query(int64(id))
			okBin := read("binary", rowsBin, errBin)
			if !okBin {
				afterCheck("binary", binDB)
			}
			t.Logf("binary 路径耗时 %v", time.Since(start))

			if sz.issue != "" && okText && okBin {
				t.Logf("注意：已立案问题 %s 本次未复现，确认是否已被修复", sz.issue)
			}
		})
	}
}

// 多列多行混合类型一次读出——模拟真实业务查询，看双路径是否一致
func TestTypes_MixedRows(t *testing.T) {
	const tbl = "t_mixed"
	db := openDB(t, cfg.DSNWith(ProtoBinary, "parseTime=true&loc=UTC"))
	mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, db, "CREATE TABLE "+tbl+` (id INT PRIMARY KEY, name VARCHAR(20), score DECIMAL(5,2),
		ratio DOUBLE, born DATE, active TINYINT(1), note TEXT NULL)`)
	mustExec(t, db, "INSERT INTO "+tbl+` VALUES
		(1, '张三', 95.50, 0.5, '1990-01-01', 1, 'first'),
		(2, 'Bob',  0.00, 1e-5, '2000-02-29', 0, NULL),
		(3, '',     100.00, -1.5, '1970-01-01', 1, '')`)
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

	type row struct {
		ID     int64
		Name   string
		Score  string
		Ratio  float64
		Born   time.Time
		Active bool
		Note   sql.NullString
	}
	want := []row{
		{1, "张三", "95.50", 0.5, time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC), true, sql.NullString{String: "first", Valid: true}},
		{2, "Bob", "0.00", 1e-5, time.Date(2000, 2, 29, 0, 0, 0, 0, time.UTC), false, sql.NullString{}},
		{3, "", "100.00", -1.5, time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), true, sql.NullString{String: "", Valid: true}},
	}
	readAll := func(rows *sql.Rows, err error) ([]row, error) {
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.ID, &r.Name, &r.Score, &r.Ratio, &r.Born, &r.Active, &r.Note); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	compare := func(path string, got []row, err error) {
		if err != nil {
			diff(t, "[%s] 读取失败: %v", path, err)
			return
		}
		if len(got) != len(want) {
			diff(t, "[%s] 行数 %d，期望 %d", path, len(got), len(want))
			return
		}
		for i := range want {
			g, w := got[i], want[i]
			if g.ID != w.ID || g.Name != w.Name || g.Score != w.Score || g.Ratio != w.Ratio ||
				!g.Born.Equal(w.Born) || g.Active != w.Active || g.Note != w.Note {
				diff(t, "[%s] 第 %d 行不符:\n  实际 %+v\n  期望 %+v", path, i+1, g, w)
			}
		}
	}
	q := "SELECT id, name, score, ratio, born, active, note FROM " + tbl + " ORDER BY id"
	got, err := readAll(db.Query(q))
	compare("text", got, err)
	st, err := db.Prepare(q + " LIMIT ?")
	if err != nil {
		t.Fatalf("Prepare 失败: %v", err)
	}
	defer st.Close()
	got, err = readAll(st.Query(int64(10)))
	compare("binary", got, err)
}
