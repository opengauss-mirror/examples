package gausstest

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
)

// ============================================================
// 定位专用测试。不属于开发方案的测试矩阵，只在需要缩小问题范围时跑：
//
//   ./run_tests.sh TestRepro
//
// 已定位的问题用 known(...) 记录，所以这两个用例现在应该全绿。
// 一旦出现 [DIFF]，说明有清单之外的新情况。
// ============================================================

// TestRepro_ErrorPoisonsConn 定位 A-1：哪一类报错会让同一条物理连接之后返回错误数据。
//
// 相比第一版的两个改动：
//  1. 每个 case 用 openIsolatedDB 开独立的单连接池，用完即销毁。
//     第一版用的是共享池，被污染的连接会回到池里给下一个 case，
//     导致 text 路径下"Prepare阶段语法错误"和"对照_无报错"跟着一起红，
//     那两个红是级联出来的假象，不是它们自己的问题。
//  2. 健康检查从 3 步扩到 4 步，H4 重复 H1，用来验证
//     "中间插一次预处理语句(H3)能否让连接恢复正常"。
func TestRepro_ErrorPoisonsConn(t *testing.T) {
	const tbl = "t_repro_err"
	ctx := context.Background()

	steps := []struct {
		name string
		run  func(c *sql.Conn) error
	}{
		// —— 不带参数，走 COM_QUERY ——
		{"语法错误", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "SELEC 1")
			return err
		}},
		{"表不存在", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "SELECT * FROM no_such_table_xyz")
			return err
		}},
		{"列不存在", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "SELECT no_such_col FROM "+tbl)
			return err
		}},
		{"主键冲突_无参", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "INSERT INTO "+tbl+" (id, name) VALUES (1, 'dup')")
			return err
		}},
		{"NOT_NULL_无参", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "INSERT INTO "+tbl+" (name) VALUES ('x')")
			return err
		}},

		// —— 带参数；binary 路径下走 COM_STMT_PREPARE / EXECUTE / CLOSE ——
		{"主键冲突_带参", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "INSERT INTO "+tbl+" (id, name) VALUES (?, ?)", 1, "dup")
			return err
		}},
		{"参数个数不符", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "SELECT * FROM "+tbl+" WHERE id = ?", 1, 2)
			return err
		}},

		// —— 显式 Prepare：无论 DSN 怎么设，都走二进制协议 ——
		{"Prepare后直接Close", func(c *sql.Conn) error {
			st, err := c.PrepareContext(ctx, "SELECT id FROM "+tbl+" WHERE id = ?")
			if err != nil {
				return err
			}
			return st.Close()
		}},
		{"Prepare后Execute报错", func(c *sql.Conn) error {
			st, err := c.PrepareContext(ctx, "INSERT INTO "+tbl+" (id, name) VALUES (?, ?)")
			if err != nil {
				return err
			}
			defer st.Close()
			_, err = st.ExecContext(ctx, 1, "dup")
			return err
		}},
		{"Prepare阶段语法错误", func(c *sql.Conn) error {
			st, err := c.PrepareContext(ctx, "SELEC ?")
			if err != nil {
				return err
			}
			return st.Close()
		}},

		// —— 对照组：全程无报错，四项检查必须全过 ——
		{"对照_无报错", func(c *sql.Conn) error {
			_, err := c.ExecContext(ctx, "SELECT 1")
			return err
		}},
	}

	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			setup := openDB(t, cfg.DSN(proto))
			mustExec(t, setup, "DROP TABLE IF EXISTS "+tbl)
			mustExec(t, setup, "CREATE TABLE "+tbl+" (id INT PRIMARY KEY, name VARCHAR(50) NOT NULL)")
			mustExec(t, setup, "INSERT INTO "+tbl+" (id, name) VALUES (1, 'seed')")
			t.Cleanup(func() { _, _ = setup.Exec("DROP TABLE IF EXISTS " + tbl) })

			for _, s := range steps {
				s := s
				t.Run(s.name, func(t *testing.T) {
					db := openIsolatedDB(t, cfg.DSN(proto))
					conn, err := db.Conn(ctx)
					if err != nil {
						t.Fatalf("取连接失败: %v", err)
					}
					defer conn.Close()

					t.Logf("触发语句返回: %v", s.run(conn))

					// 文本查询：SELECT 1（无参数，两种 DSN 下都走 COM_QUERY）
					textQuery := func() error {
						var v int
						if err := conn.QueryRowContext(ctx, "SELECT 1").Scan(&v); err != nil {
							return err
						}
						if v != 1 {
							return fmt.Errorf("返回 %d，期望 1", v)
						}
						return nil
					}
					// 文本查表
					textTable := func() error {
						var v string
						if err := conn.QueryRowContext(ctx, "SELECT name FROM "+tbl+" WHERE id = 1").Scan(&v); err != nil {
							return err
						}
						if v != "seed" {
							return fmt.Errorf("返回 %q，期望 seed", v)
						}
						return nil
					}
					// 预处理查询：显式 Prepare，强制走二进制协议
					preparedQuery := func() error {
						st, err := conn.PrepareContext(ctx, "SELECT name FROM "+tbl+" WHERE id = ?")
						if err != nil {
							return err
						}
						defer st.Close()
						var v string
						if err := st.QueryRowContext(ctx, 1).Scan(&v); err != nil {
							return err
						}
						if v != "seed" {
							return fmt.Errorf("返回 %q，期望 seed", v)
						}
						return nil
					}

					check := func(label string, fn func() error) string {
						if err := fn(); err != nil {
							t.Logf("    %s → 失败: %v", label, err)
							return "✗"
						}
						return "✓"
					}

					h1 := check("H1 文本查询", textQuery)
					h2 := check("H2 文本查表", textTable)
					h3 := check("H3 预处理查询", preparedQuery)
					h4 := check("H4 文本查询重试", textQuery)

					t.Logf("健康检查  H1=%s H2=%s H3=%s H4=%s  (H1/H2/H4 走 COM_QUERY, H3 走 PREPARE+EXECUTE)",
						h1, h2, h3, h4)

					if h1 == "✗" || h2 == "✗" || h3 == "✗" || h4 == "✗" {
						known(t, "A-1", "此步骤后连接进入异常状态: H1=%s H2=%s H3=%s H4=%s", h1, h2, h3, h4)
					}
				})
			}
		})
	}
}

// TestRepro_CrossProtocol 交叉验证：用一种协议写、用另一种协议读，四种组合全跑。
//
// 目的是把"写坏了"和"读坏了"分开。同一张表、同一个值：
//   - 写binary/读text 出错 → 问题在写入侧（参数编码）
//   - 写text/读binary 出错 → 问题在读取侧（结果集编码）
//   - 两种读法都对但写法不同结果不同 → 确认在写入侧
//
// 全部用 observe 记录，不判失败——这是一张诊断矩阵，不是断言。
func TestRepro_CrossProtocol(t *testing.T) {
	const tbl = "t_crossproto"

	values := []struct{ name, val string }{
		{"中文", "张三"},
		{"emoji", "emoji😀🚀"},
		{"反斜杠", `a\b`},
		{"反斜杠加n", `a\nb`},
		{"空字符串", ""},
		{"单引号", "it's"},
	}

	setup := openDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, setup, "DROP TABLE IF EXISTS "+tbl)
	mustExec(t, setup, "CREATE TABLE "+tbl+" (id INT AUTO_INCREMENT PRIMARY KEY, v VARCHAR(100))")
	t.Cleanup(func() { _, _ = setup.Exec("DROP TABLE IF EXISTS " + tbl) })

	for _, wp := range AllProtos {
		for _, rp := range AllProtos {
			wp, rp := wp, rp
			t.Run("写"+wp+"_读"+rp, func(t *testing.T) {
				wdb := openDB(t, cfg.DSN(wp))
				rdb := openDB(t, cfg.DSN(rp))

				for _, v := range values {
					v := v
					t.Run(v.name, func(t *testing.T) {
						res, err := wdb.Exec("INSERT INTO "+tbl+" (v) VALUES (?)", v.val)
						if err != nil {
							observe(t, "写入失败(%s): %v  原值字节=%X", wp, err, v.val)
							return
						}
						id, _ := res.LastInsertId()

						// 服务端视角：存进去的到底是什么字节
						var hexv sql.NullString
						_ = setup.QueryRow("SELECT HEX(v) FROM "+tbl+" WHERE id = ?", id).Scan(&hexv)

						var got sql.NullString
						if err := rdb.QueryRow("SELECT v FROM "+tbl+" WHERE id = ?", id).Scan(&got); err != nil {
							observe(t, "读取失败(%s): %v  服务端HEX=%s", rp, err, hexv.String)
							return
						}

						status := "一致"
						if !got.Valid {
							status = "读回NULL"
						} else if got.String != v.val {
							status = "不一致"
						}
						observe(t, "%s  原值字节=%X  服务端HEX=%s  读出字节=%X(valid=%v)",
							status, v.val, hexv.String, got.String, got.Valid)
					})
				}
			})
		}
	}
}
