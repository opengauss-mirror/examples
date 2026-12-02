package gausstest

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"
)

// ============================================================
// 阶段 2：基础操作测试（开发方案 3.3 测试矩阵第二行）
//
// 覆盖：Query / QueryRow / Exec、带 ? 参数的查询、LastInsertId()、
//       RowsAffected()（重点）、NULL、列名/别名、错误码、Context、中文与 emoji。
//
// 所有用例都通过 forEachProto 在 binary / text 两条协议路径各跑一遍。
// 每个用例使用自己的临时表 t_crud，用完即删，不碰 user 表。
// ============================================================

//创建临时表的部分

const crudTable = "t_crud"

type crudRow struct {
	ID   int64
	Name string
	Age  sql.NullInt64
}

// setupCRUDTable 建一张干净的临时表，测试结束自动删除
func setupCRUDTable(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, "DROP TABLE IF EXISTS "+crudTable)
	mustExec(t, db, "CREATE TABLE "+crudTable+` (
		id   INT AUTO_INCREMENT PRIMARY KEY,
		name VARCHAR(50) NOT NULL,
		age  INT NULL
	)`)
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + crudTable) })
}

// seedCRUDTable 插入固定的 3 行数据
func seedCRUDTable(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, "INSERT INTO "+crudTable+" (name, age) VALUES ('alice', 20), ('bob', 25), ('carol', NULL)")
}

func readAll(t *testing.T, rows *sql.Rows) []crudRow {
	t.Helper()
	defer rows.Close()
	var out []crudRow
	for rows.Next() {
		var r crudRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Age); err != nil {
			t.Fatalf("Scan 失败: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}
	return out
}

func nullInt(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: true} }

// ------------------------------------------------------------
// Exec + LastInsertId
// ------------------------------------------------------------

//具体的测试用例函数
//单行插入测试

func TestCRUD_Insert_LastInsertId(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)

		// 单行插入：LastInsertId 应依次为 1、2、3，RowsAffected 均为 1
		for i, name := range []string{"a", "b", "c"} {
			res := mustExec(t, db, "INSERT INTO "+crudTable+" (name, age) VALUES (?, ?)", name, i)
			id, err := res.LastInsertId()
			if err != nil {
				t.Fatalf("LastInsertId 报错: %v", err)
			}
			assertEq(t, "单行插入 LastInsertId", id, int64(i+1))
			n, _ := res.RowsAffected()
			assertEq(t, "单行插入 RowsAffected", n, int64(1))
		}

		// 多行插入：MySQL 的 LastInsertId 返回本批第一行的 id（=4），RowsAffected=2
		res := mustExec(t, db, "INSERT INTO "+crudTable+" (name, age) VALUES ('d', 3), ('e', 4)")
		id, _ := res.LastInsertId()
		n, _ := res.RowsAffected()
		assertEq(t, "多行插入 RowsAffected", n, int64(2))
		if id != 4 {
			diff(t, "多行插入 LastInsertId: 实际=%d, MySQL 返回本批第一行 id=4", id)
		}

		// 显式指定 id=100 后，下一次自增应从 101 开始（MySQL 行为）
		mustExec(t, db, "INSERT INTO "+crudTable+" (id, name) VALUES (100, 'x')")
		res = mustExec(t, db, "INSERT INTO "+crudTable+" (name) VALUES ('y')")
		id, _ = res.LastInsertId()
		assertEq(t, "显式 id=100 之后的自增值", id, int64(101))

		// UPDATE 的 LastInsertId：MySQL 返回 0，只记录
		res = mustExec(t, db, "UPDATE "+crudTable+" SET age = 9 WHERE id = 1")
		id, _ = res.LastInsertId()
		observe(t, "UPDATE 语句的 LastInsertId=%d (MySQL 为 0)", id)
	})
}

// ------------------------------------------------------------
// Query / QueryRow
// ------------------------------------------------------------

//全表查询测试
func TestCRUD_Query_Select(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		seedCRUDTable(t, db)

		rows, err := db.Query("SELECT id, name, age FROM " + crudTable + " ORDER BY id")
		if err != nil {
			t.Fatalf("Query 失败: %v", err)
		}
		got := readAll(t, rows)
		want := []crudRow{
			{1, "alice", nullInt(20)},
			{2, "bob", nullInt(25)},
			{3, "carol", sql.NullInt64{}},
		}
		if !reflect.DeepEqual(got, want) {
			diff(t, "全表查询结果不符\n  实际=%+v\n  期望=%+v", got, want)
		}
	})
}

//单行查询测试
func TestCRUD_QueryRow(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		seedCRUDTable(t, db)

		// 命中一行
		var r crudRow
		err := db.QueryRow("SELECT id, name, age FROM "+crudTable+" WHERE id = ?", 2).Scan(&r.ID, &r.Name, &r.Age)
		if err != nil {
			t.Fatalf("QueryRow 失败: %v", err)
		}
		assertEq(t, "QueryRow name", r.Name, "bob")
		assertEq(t, "QueryRow age", r.Age.Int64, int64(25))

		// 没有命中：必须是 sql.ErrNoRows
		err = db.QueryRow("SELECT id, name, age FROM "+crudTable+" WHERE id = ?", 999).Scan(&r.ID, &r.Name, &r.Age)
		if !errors.Is(err, sql.ErrNoRows) {
			diff(t, "无匹配行时应返回 sql.ErrNoRows，实际: %v", err)
		}

		// 聚合：COUNT(*) 扫进 int64
		var cnt int64
		if err := db.QueryRow("SELECT COUNT(*) FROM " + crudTable).Scan(&cnt); err != nil {
			t.Fatalf("COUNT(*) 失败: %v", err)
		}
		assertEq(t, "COUNT(*)", cnt, int64(3))

		// 表达式列
		var sum int64
		if err := db.QueryRow("SELECT 1 + 2").Scan(&sum); err != nil {
			t.Fatalf("SELECT 1+2 失败: %v", err)
		}
		assertEq(t, "SELECT 1+2", sum, int64(3))
	})
}

//带参数的查询测试
// 带 ? 占位符的各种查询。binary 路径下走 COM_STMT_PREPARE/EXECUTE，text 路径下由驱动拼串。
func TestCRUD_Query_WithArgs(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		seedCRUDTable(t, db)

		cases := []struct {
			name    string
			query   string
			args    []any
			wantIDs []int64
		}{
			{"int 参数", "SELECT id, name, age FROM " + crudTable + " WHERE age > ? ORDER BY id", []any{21}, []int64{2}},
			{"string 参数", "SELECT id, name, age FROM " + crudTable + " WHERE name = ? ORDER BY id", []any{"alice"}, []int64{1}},
			{"两个参数", "SELECT id, name, age FROM " + crudTable + " WHERE age >= ? AND name <> ? ORDER BY id", []any{20, "bob"}, []int64{1}},
			{"IN 列表", "SELECT id, name, age FROM " + crudTable + " WHERE id IN (?, ?) ORDER BY id", []any{1, 3}, []int64{1, 3}},
			{"IS NULL 无参", "SELECT id, name, age FROM " + crudTable + " WHERE age IS NULL ORDER BY id", nil, []int64{3}},
			{"LIMIT 参数", "SELECT id, name, age FROM " + crudTable + " ORDER BY id LIMIT ?", []any{2}, []int64{1, 2}},
			{"LIMIT OFFSET 参数", "SELECT id, name, age FROM " + crudTable + " ORDER BY id LIMIT ? OFFSET ?", []any{1, 1}, []int64{2}},
			{"LIKE 参数", "SELECT id, name, age FROM " + crudTable + " WHERE name LIKE ? ORDER BY id", []any{"%o%"}, []int64{2, 3}},
			{"int64 参数", "SELECT id, name, age FROM " + crudTable + " WHERE id = ? ORDER BY id", []any{int64(1)}, []int64{1}},
			{"NULL 参数比较", "SELECT id, name, age FROM " + crudTable + " WHERE age <=> ? ORDER BY id", []any{nil}, []int64{3}},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				rows, err := db.Query(tc.query, tc.args...)
				if err != nil {
					diff(t, "查询失败: %v\n  SQL: %s args=%v", err, tc.query, tc.args)
					return
				}
				got := readAll(t, rows)
				var ids []int64
				for _, r := range got {
					ids = append(ids, r.ID)
				}
				if !reflect.DeepEqual(ids, tc.wantIDs) {
					diff(t, "命中的 id 不符: 实际=%v 期望=%v\n  SQL: %s args=%v", ids, tc.wantIDs, tc.query, tc.args)
				}
			})
		}
	})
}
//空表查询测试
func TestCRUD_Query_Empty(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		rows, err := db.Query("SELECT id, name, age FROM " + crudTable)
		if err != nil {
			t.Fatalf("Query 失败: %v", err)
		}
		got := readAll(t, rows)
		assertEq(t, "空表行数", len(got), 0)
	})
}

// ------------------------------------------------------------
// RowsAffected
// ------------------------------------------------------------

// 官方文档：useAffectedRows 不支持，openGauss 始终返回"找到的行数"。
// MySQL 默认返回"实际改变的行数"（更新为相同值不计），加 CLIENT_FOUND_ROWS 后返回"匹配的行数"。
// 本用例把两种口径的期望值都列出来，分别在默认 DSN 和 clientFoundRows=true 下验证。
func TestCRUD_Update_RowsAffected(t *testing.T) {
	type tc struct {
		name      string
		sql       string
		wantMySQL int64 // MySQL 默认（changed rows）
		wantFound int64 // MySQL + CLIENT_FOUND_ROWS（matched rows）＝ 官方文档描述的 openGauss 行为
	}
	// 注意：各条按顺序在同一张表上依次执行，后一条的期望值依赖前一条改完的状态
	cases := []tc{
		{"改变值", "UPDATE " + crudTable + " SET age = age + 1 WHERE id = 1", 1, 1},
		{"更新为相同值", "UPDATE " + crudTable + " SET name = 'alice' WHERE id = 1", 0, 1},
		{"无匹配行", "UPDATE " + crudTable + " SET age = 0 WHERE id = 999", 0, 0},
		{"多行全部改变", "UPDATE " + crudTable + " SET age = 99 WHERE id IN (1, 2, 3)", 3, 3},
		{"多行全部相同", "UPDATE " + crudTable + " SET age = 99 WHERE id IN (1, 2, 3)", 0, 3},
		{"改为 NULL", "UPDATE " + crudTable + " SET age = NULL WHERE id = 3", 1, 1},
		{"NULL 更新为 NULL", "UPDATE " + crudTable + " SET age = NULL WHERE id = 3", 0, 1},
	}

	forEachProto(t, func(t *testing.T, _ *sql.DB, proto string) {
		t.Run("默认DSN", func(t *testing.T) {
			db := openDB(t, cfg.DSN(proto))
			setupCRUDTable(t, db)
			seedCRUDTable(t, db)
			for _, c := range cases {
				res := mustExec(t, db, c.sql)
				n, err := res.RowsAffected()
				if err != nil {
					t.Fatalf("[%s] RowsAffected 报错: %v", c.name, err)
				}
				switch {
				case n == c.wantMySQL && n == c.wantFound:
					t.Logf("[%s] RowsAffected=%d 与 MySQL 一致", c.name, n)
				case n == c.wantMySQL:
					t.Logf("[%s] RowsAffected=%d 与 MySQL 默认语义一致（changed rows）", c.name, n)
				case n == c.wantFound:
					observe(t, "[%s] RowsAffected=%d 为匹配行数，MySQL 默认返回 %d；与官方文档说明一致", c.name, n, c.wantMySQL)
				default:
					diff(t, "[%s] RowsAffected=%d，既不等于 MySQL 默认值 %d 也不等于匹配行数 %d", c.name, n, c.wantMySQL, c.wantFound)
				}
			}
		})

		t.Run("clientFoundRows", func(t *testing.T) {
			db := openDB(t, cfg.DSNWith(proto, "clientFoundRows=true"))
			setupCRUDTable(t, db)
			seedCRUDTable(t, db)
			for _, c := range cases {
				res := mustExec(t, db, c.sql)
				n, _ := res.RowsAffected()
				assertEq(t, "["+c.name+"] clientFoundRows=true 下 RowsAffected", n, c.wantFound)
			}
		})
	})
}

// INSERT ... ON DUPLICATE KEY UPDATE 的 RowsAffected：MySQL 新插入=1、更新=2、未变化=0。
// 这是 useAffectedRows 差异最典型的场景，只记录。
func TestCRUD_InsertOnDuplicateKey_RowsAffected(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		steps := []struct {
			name      string
			sql       string
			wantMySQL int64
		}{
			{"首次插入", "INSERT INTO " + crudTable + " (id, name, age) VALUES (1, 'a', 1) ON DUPLICATE KEY UPDATE age = VALUES(age)", 1},
			{"冲突且值改变", "INSERT INTO " + crudTable + " (id, name, age) VALUES (1, 'a', 2) ON DUPLICATE KEY UPDATE age = VALUES(age)", 2},
			{"冲突但值不变", "INSERT INTO " + crudTable + " (id, name, age) VALUES (1, 'a', 2) ON DUPLICATE KEY UPDATE age = VALUES(age)", 0},
		}
		for _, s := range steps {
			res, err := db.Exec(s.sql)
			if err != nil {
				diff(t, "[%s] 执行失败: %v", s.name, err)
				continue
			}
			n, _ := res.RowsAffected()
			id, _ := res.LastInsertId()
			if n == s.wantMySQL {
				t.Logf("[%s] RowsAffected=%d 与 MySQL 一致, LastInsertId=%d", s.name, n, id)
			} else {
				observe(t, "[%s] RowsAffected=%d (MySQL 为 %d), LastInsertId=%d", s.name, n, s.wantMySQL, id)
			}
		}
		var age int64
		if err := db.QueryRow("SELECT age FROM " + crudTable + " WHERE id = 1").Scan(&age); err != nil {
			t.Fatalf("回查失败: %v", err)
		}
		assertEq(t, "ON DUPLICATE KEY UPDATE 后 age", age, int64(2))
	})
}

func TestCRUD_Delete_RowsAffected(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		seedCRUDTable(t, db)

		res := mustExec(t, db, "DELETE FROM "+crudTable+" WHERE id = ?", 1)
		n, _ := res.RowsAffected()
		assertEq(t, "删除 1 行", n, int64(1))

		res = mustExec(t, db, "DELETE FROM "+crudTable+" WHERE id = ?", 999)
		n, _ = res.RowsAffected()
		assertEq(t, "删除 0 行", n, int64(0))

		res = mustExec(t, db, "DELETE FROM "+crudTable)
		n, _ = res.RowsAffected()
		assertEq(t, "全表删除", n, int64(2))

		var cnt int64
		_ = db.QueryRow("SELECT COUNT(*) FROM " + crudTable).Scan(&cnt)
		assertEq(t, "删除后 COUNT(*)", cnt, int64(0))
	})
}

// ------------------------------------------------------------
// NULL、列名、错误、Context、字符集
// ------------------------------------------------------------

func TestCRUD_Null(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		mustExec(t, db, "INSERT INTO "+crudTable+" (name, age) VALUES (?, ?)", "n", nil)

		// 用 sql.NullInt64 接收
		var age sql.NullInt64
		if err := db.QueryRow("SELECT age FROM " + crudTable + " WHERE id = 1").Scan(&age); err != nil {
			t.Fatalf("Scan NullInt64 失败: %v", err)
		}
		assertEq(t, "NullInt64.Valid", age.Valid, false)

		// 用 *int64 接收，应为 nil
		var p *int64
		if err := db.QueryRow("SELECT age FROM " + crudTable + " WHERE id = 1").Scan(&p); err != nil {
			t.Fatalf("Scan *int64 失败: %v", err)
		}
		assertEq(t, "*int64 为 nil", p == nil, true)

		// 用 int 接收 NULL，database/sql 应报错
		var i int
		if err := db.QueryRow("SELECT age FROM " + crudTable + " WHERE id = 1").Scan(&i); err == nil {
			diff(t, "把 NULL 扫进 int 应该报错，实际没报错")
		}

		// WHERE age IS NULL
		var cnt int64
		_ = db.QueryRow("SELECT COUNT(*) FROM " + crudTable + " WHERE age IS NULL").Scan(&cnt)
		assertEq(t, "IS NULL 计数", cnt, int64(1))
	})
}

func TestCRUD_Columns(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		seedCRUDTable(t, db)

		cases := []struct {
			name  string
			query string
			want  []string
			exact bool // false 表示只记录
		}{
			{"原列名", "SELECT id, name, age FROM " + crudTable + " LIMIT 1", []string{"id", "name", "age"}, true},
			{"列别名", "SELECT id AS uid, name AS uname FROM " + crudTable + " LIMIT 1", []string{"uid", "uname"}, true},
			{"表名限定", "SELECT " + crudTable + ".name FROM " + crudTable + " LIMIT 1", []string{"name"}, true},
			{"表别名限定", "SELECT t.name FROM " + crudTable + " t LIMIT 1", []string{"name"}, true},
			{"聚合列名", "SELECT COUNT(*) FROM " + crudTable, []string{"COUNT(*)"}, false},
			{"表达式列名", "SELECT 1 + 1", []string{"1 + 1"}, false},
			{"大写别名保留大小写", "SELECT id AS UserID FROM " + crudTable + " LIMIT 1", []string{"UserID"}, true},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				rows, err := db.Query(tc.query)
				if err != nil {
					diff(t, "查询失败: %v  SQL: %s", err, tc.query)
					return
				}
				defer rows.Close()
				cols, err := rows.Columns()
				if err != nil {
					t.Fatalf("Columns 失败: %v", err)
				}
				if reflect.DeepEqual(cols, tc.want) {
					return
				}
				if tc.exact {
					diff(t, "列名不符: 实际=%v 期望=%v  SQL: %s", cols, tc.want, tc.query)
				} else {
					observe(t, "列名: 实际=%v (MySQL 为 %v)  SQL: %s", cols, tc.want, tc.query)
				}
			})
		}
	})
}

// 各类出错语句应返回带错误码的 *mysql.MySQLError；错误码与 MySQL 是否一致只记录。
//
// 每个子用例用独立的单连接池（openIsolatedDB），有两个原因：
//  1. "报错之后连接还能不能用"这项检查必须落在同一条物理连接上；
//  2. 被污染的连接不会回到池里影响后面的子用例（第一版就是这样级联出假象的）。
func TestCRUD_Errors(t *testing.T) {
	cases := []struct {
		name      string
		sql       string
		args      []any
		mysqlCode uint16
	}{
		{"语法错误", "SELEC 1", nil, 1064},
		{"表不存在", "SELECT * FROM no_such_table_xyz", nil, 1146},
		{"列不存在", "SELECT no_such_col FROM " + crudTable, nil, 1054},
		{"主键冲突", "INSERT INTO " + crudTable + " (id, name) VALUES (1, 'dup')", nil, 1062},
		{"NOT NULL 约束", "INSERT INTO " + crudTable + " (name) VALUES (NULL)", nil, 1048},
		{"带参数的主键冲突", "INSERT INTO " + crudTable + " (id, name) VALUES (?, ?)", []any{2, "dup"}, 1062},
		{"参数个数不符", "SELECT * FROM " + crudTable + " WHERE id = ?", []any{1, 2}, 0}, // 驱动侧错误
	}

	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			for _, tc := range cases {
				tc := tc
				t.Run(tc.name, func(t *testing.T) {
					db := openIsolatedDB(t, cfg.DSN(proto))
					setupCRUDTable(t, db)
					seedCRUDTable(t, db)

					_, err := db.Exec(tc.sql, tc.args...)
					if err == nil {
						diff(t, "应报错却成功了  SQL: %s", tc.sql)
						return
					}

					code, msg, ok := mysqlErrCode(err)
					switch {
					case tc.mysqlCode == 0:
						observe(t, "驱动侧错误: %v", err)
					case !ok:
						diff(t, "错误不是 *mysql.MySQLError（服务端未返回标准 ERR 包？）: %T %v", err, err)
					case code == tc.mysqlCode:
						t.Logf("code=%d 与 MySQL 一致, msg=%q", code, msg)
					default:
						observe(t, "code=%d (MySQL 为 %d), msg=%q", code, tc.mysqlCode, msg)
					}

					// 报错之后，同一条连接必须还能查到正确的数据
					var name string
					switch qerr := db.QueryRow("SELECT name FROM " + crudTable + " WHERE id = 1").Scan(&name); {
					case qerr != nil:
						known(t, "A-1", "报错后同一连接查询失败: %v", qerr)
					case name != "alice":
						known(t, "A-1", "报错后同一连接返回了错误数据: %q，期望 alice", name)
					}
				})
			}
		})
	}
}

func TestCRUD_Context(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if _, err := db.ExecContext(ctx, "INSERT INTO "+crudTable+" (name, age) VALUES (?, ?)", "ctx", 1); err != nil {
			t.Fatalf("ExecContext 失败: %v", err)
		}
		var name string
		if err := db.QueryRowContext(ctx, "SELECT name FROM "+crudTable+" WHERE id = ?", 1).Scan(&name); err != nil {
			t.Fatalf("QueryRowContext 失败: %v", err)
		}
		assertEq(t, "QueryRowContext", name, "ctx")

		rows, err := db.QueryContext(ctx, "SELECT id, name, age FROM "+crudTable)
		if err != nil {
			t.Fatalf("QueryContext 失败: %v", err)
		}
		assertEq(t, "QueryContext 行数", len(readAll(t, rows)), 1)

		// 已取消的 context：驱动应直接返回 context 错误，不应挂死
		cctx, ccancel := context.WithCancel(context.Background())
		ccancel()
		if _, err := db.ExecContext(cctx, "SELECT 1"); err == nil {
			diff(t, "已取消的 context 仍执行成功")
		}
		// 取消后连接池应能恢复
		if err := db.Ping(); err != nil {
			diff(t, "context 取消后 Ping 失败: %v", err)
		}
	})
}

// TestCRUD_Unicode 只测多字节字符（中文/日文/韩文/希腊文/emoji/混排），
// 不含反斜杠、引号这类跟转义有关的字符——那些放在 TestCRUD_SpecialChars 里逐个测。
// 一个用例里只放一个变量，出问题才定位得了。
func TestCRUD_Unicode(t *testing.T) {
	names := []string{
		"张三",
		"李四·王五",
		"日本語テスト",
		"한국어테스트",
		"Ωμέγα Ünïcödé",
		"emoji😀🚀",
		"混合Mixed中文123",
	}

	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupCRUDTable(t, db)
		for _, n := range names {
			mustExec(t, db, "INSERT INTO "+crudTable+" (name) VALUES (?)", n)
		}

		rows, err := db.Query("SELECT id, name, age FROM " + crudTable + " ORDER BY id")
		if err != nil {
			t.Fatalf("Query 失败: %v", err)
		}
		got := readAll(t, rows)
		if len(got) != len(names) {
			t.Fatalf("行数不符: 实际 %d, 期望 %d", len(got), len(names))
		}
		for i, r := range got {
			if r.Name != names[i] {
				diff(t, "第 %d 行往返不一致: 写入=%q 读出=%q", i+1, names[i], r.Name)
			}
		}

		// 用中文做 WHERE 条件
		var id int64
		if err := db.QueryRow("SELECT id FROM "+crudTable+" WHERE name = ?", "张三").Scan(&id); err != nil {
			diff(t, "中文 WHERE 条件失败: %v", err)
		} else {
			assertEq(t, "中文 WHERE 命中 id", id, int64(1))
		}

		// CHAR_LENGTH 按字符数计，emoji 各算 1 个字符 → "emoji😀🚀" 应为 7
		var clen int64
		if err := db.QueryRow("SELECT CHAR_LENGTH(name) FROM "+crudTable+" WHERE name = ?", "emoji😀🚀").Scan(&clen); err != nil {
			observe(t, "CHAR_LENGTH 报错: %v", err)
		} else {
			assertEq(t, "CHAR_LENGTH('emoji😀🚀')", clen, int64(7))
		}
	})
}

// TestCRUD_SpecialChars 一次只测一个特殊字符，同时打印客户端字节与服务端 HEX()，
// 用来区分"写进去就错了"和"读出来才错"。
//
// knownBinary / knownText 填问题清单里的编号：
// 已立案的问题记成 [KNOWN-编号] 不判失败，只有清单之外的新情况才记 [DIFF]。
// 如果某个已立案的 case 突然通过了，会打一行提示，用来确认是不是被修复了。
//
// 预期以 UTF8 库为准（UTF8 库全量轮后调整）：
//   binary：VARCHAR 列里的反斜杠已能正确往返，A-2a 只剩 BLOB 类列（见 stmt / binparam），
//           这里只剩空串变 NULL（A-3）
//   text  ：凡是会被驱动加反斜杠的字符（' " \ 换行 0x00 等）都中 A-2b，
//           由 textEscapeAffected 自动标注，不在表里逐个写
// 在 SQL_ASCII 库（E-1）上跑，结论正好反过来（VARCHAR 被当成二进制类型），不要拿来对比。
func TestCRUD_SpecialChars(t *testing.T) {
	const tbl = "t_specialchar"

	cases := []struct {
		name        string
		val         string
		knownBinary string // 二进制协议下已立案的编号
		knownText   string // 文本协议下已立案的编号
	}{
		{name: "纯ASCII", val: "abc"},
		{name: "纯中文", val: "张三"},
		{name: "emoji", val: "emoji😀🚀"},
		{name: "单引号", val: "it's"},
		{name: "两个单引号", val: "a''b"},
		{name: "双引号", val: `say "hi"`},
		{name: "反斜杠", val: `a\b`},
		{name: "双反斜杠", val: `a\\b`},
		{name: "反斜杠加n", val: `a\nb`},
		{name: "反斜杠加单引号", val: `a\'b`},
		{name: "反斜杠在末尾", val: `abc\`},
		{name: "百分号下划线", val: "50%_x"},
		{name: "真换行", val: "line1\nline2"},
		{name: "制表符", val: "col1\tcol2"},
		{name: "空字符串", val: "", knownBinary: "A-3"},
		{name: "只有空格", val: "   "},
		{name: "美元符号", val: "$100 $$tag$$"},
		{name: "反引号", val: "a`b"},
		{name: "分号", val: "a;b"},
	}

	// 文本协议：会被驱动加反斜杠的值一律归入 A-2b
	for i := range cases {
		if cases[i].knownText == "" && textEscapeAffected(cases[i].val) {
			cases[i].knownText = "A-2b"
		}
	}

	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
		mustExec(t, db, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v VARCHAR(100))")
		t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

		for _, c := range cases {
			c := c
			t.Run(c.name, func(t *testing.T) {
				issue := c.knownBinary
				if proto == ProtoText {
					issue = c.knownText
				}
				// 已立案 → [KNOWN]；清单之外 → [DIFF]
				report := func(format string, args ...any) {
					if issue != "" {
						known(t, issue, format, args...)
						return
					}
					diff(t, format, args...)
				}

				res, err := db.Exec("INSERT INTO "+tbl+" (v) VALUES (?)", c.val)
				if err != nil {
					report("写入失败: %v\n  原值=%q 客户端字节=%X", err, c.val, c.val)
					return
				}
				id, _ := res.LastInsertId()

				// 用 NullString 接收，把"读回 NULL"和"读回空串"区分开
				var got sql.NullString
				if err := db.QueryRow("SELECT v FROM "+tbl+" WHERE id = ?", id).Scan(&got); err != nil {
					report("读取失败: %v  原值=%q", err, c.val)
					return
				}

				// 服务端视角的字节
				var hexv sql.NullString
				_ = db.QueryRow("SELECT HEX(v) FROM "+tbl+" WHERE id = ?", id).Scan(&hexv)

				switch {
				case !got.Valid:
					report("写入非 NULL 值，读回来是 NULL\n  写入=%q 客户端字节=%X  服务端 HEX()=%s",
						c.val, c.val, hexv.String)
				case got.String != c.val:
					report("往返不一致:\n  写入=%q 客户端字节=%X\n  读出=%q 客户端字节=%X\n  服务端 HEX()=%s",
						c.val, c.val, got.String, got.String, hexv.String)
				default:
					observe(t, "往返一致  值=%q 字节=%X 服务端HEX=%s", c.val, c.val, hexv.String)
					if issue != "" {
						t.Logf("注意：已立案问题 %s 本次未复现，确认是否已被修复", issue)
					}
				}
			})
		}
	})
}

// DDL 通过 Exec 执行
func TestCRUD_DDL(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		const tbl = "t_ddl"
		mustExec(t, db, "DROP TABLE IF EXISTS "+tbl)
		t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + tbl) })

		res := mustExec(t, db, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, v VARCHAR(10))")
		n, _ := res.RowsAffected()
		observe(t, "CREATE TABLE RowsAffected=%d (MySQL 为 0)", n)

		mustExec(t, db, "ALTER TABLE "+tbl+" ADD COLUMN extra INT DEFAULT 7")
		mustExec(t, db, "INSERT INTO "+tbl+" (id, v) VALUES (1, 'a')")
		var extra int64
		if err := db.QueryRow("SELECT extra FROM " + tbl + " WHERE id = 1").Scan(&extra); err != nil {
			t.Fatalf("查询新增列失败: %v", err)
		}
		assertEq(t, "ALTER ADD COLUMN 默认值", extra, int64(7))

		mustExec(t, db, "TRUNCATE TABLE "+tbl)
		var cnt int64
		_ = db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&cnt)
		assertEq(t, "TRUNCATE 后 COUNT(*)", cnt, int64(0))

		mustExec(t, db, "DROP TABLE "+tbl)
		if _, err := db.Query("SELECT * FROM " + tbl); err == nil {
			diff(t, "DROP 之后仍能查询")
		}
	})
}
