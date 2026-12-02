package gausstest

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// ============================================================
// 阶段 5-A：事务测试（开发方案 3.3 测试矩阵"事务"行）
//
// 覆盖：Begin/Commit/Rollback 与跨连接可见性、隔离级别（默认值 + 四种显式级别 + 只读）、
//       事务内语句报错后的行为（继续执行 / 直接 Commit / SAVEPOINT 恢复）、行锁等待、
//       死锁检测、并发事务累加、context 取消/超时回滚、DDL 是否隐式提交、
//       autocommit=0 手动事务、事务与物理连接的绑定关系。
//
// 写入一律用 SQL 字面量（不带参数），避免阶段 2/3 已立案的参数编码问题
// （A-2a/A-3/A-4/A-6）把事务语义的结论污染掉；只在专门验证 A-1 的用例里用 ? 传参。
//
// 事务语义上 MySQL 与 openGauss（PostgreSQL 内核）有两处根本差异，本文件会把它们量化出来：
//   1. 事务内某条语句失败后：MySQL 只回滚那一条，事务可继续；PG 把整个事务置为中止态
//   2. DDL：MySQL 隐式提交当前事务；PG 的 DDL 是事务性的，可以回滚
// 这两条都不是 dolphin 协议层的 bug，但对 Go 应用迁移影响很大，是指导文档必写的内容。
//
// 阶段 5 首轮立案：
//   B-18 事务内语句报错后事务整体中止（上面第 1 条，PG 语义，行为差异）
//   A-9  事务已中止时 COMMIT 返回成功、数据实际被回滚：PG 原生协议会返回 ROLLBACK 命令标签，
//        客户端能察觉；MySQL 协议的 OK 包没有这个信息，dolphin 应返回错误而不是 OK
// ============================================================

const txTable = "t_tx"

// txCtx 给每个可能阻塞的操作一个兜底超时，避免锁等待或协议错位把整个 go test 挂死
func txCtx(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// *sql.DB / *sql.Tx / *sql.Conn 都实现这两个接口
type txExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type txQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func setupTxTable(t *testing.T, db *sql.DB, seedIDs ...int) {
	t.Helper()
	mustExec(t, db, "DROP TABLE IF EXISTS "+txTable)
	mustExec(t, db, "CREATE TABLE "+txTable+` (
		id   INT PRIMARY KEY,
		name VARCHAR(50) NOT NULL,
		n    INT NOT NULL DEFAULT 0
	)`)
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + txTable) })
	for _, id := range seedIDs {
		mustExec(t, db, fmt.Sprintf("INSERT INTO %s (id, name, n) VALUES (%d, 'seed%d', 0)", txTable, id, id))
	}
}

// txInsert 用字面量插入一行：不带参数，走 COM_QUERY，避开二进制参数编码的已知问题
func txInsert(ex txExecer, id int, name string) error {
	ctx, cancel := txCtx(10 * time.Second)
	defer cancel()
	_, err := ex.ExecContext(ctx, fmt.Sprintf("INSERT INTO %s (id, name, n) VALUES (%d, '%s', 0)", txTable, id, name))
	return err
}

func txCountErr(q txQueryer) (int64, error) {
	ctx, cancel := txCtx(10 * time.Second)
	defer cancel()
	var c int64
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+txTable).Scan(&c)
	return c, err
}

// txCount 只能在测试主协程里调用（内部有 t.Fatalf）
func txCount(t *testing.T, q txQueryer) int64 {
	t.Helper()
	c, err := txCountErr(q)
	if err != nil {
		t.Fatalf("COUNT(*) 失败: %v", err)
	}
	return c
}

func txBegin(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("Begin 失败: %v", err)
	}
	return tx
}

// PG 内核在事务中止后的报错："current transaction is aborted, commands ignored until end of transaction block"
func txIsAbortErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "abort")
}

// ------------------------------------------------------------
// 提交 / 回滚 / 可见性
// ------------------------------------------------------------

func TestTx_CommitRollback(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db)
		obs := openDB(t, cfg.DSN(proto)) // 独立连接池，扮演"另一个客户端"观察可见性

		// —— 提交 ——
		tx := txBegin(t, db)
		if err := txInsert(tx, 1, "commit_me"); err != nil {
			t.Fatalf("事务内 INSERT 失败: %v", err)
		}
		inside, err := txCountErr(tx)
		if err != nil {
			t.Fatalf("事务内 COUNT 失败: %v", err)
		}
		assertEq(t, "事务内能看到自己未提交的写入", inside, int64(1))
		assertEq(t, "提交前其他连接看不到", txCount(t, obs), int64(0))
		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit 失败: %v", err)
		}
		assertEq(t, "提交后其他连接可见", txCount(t, obs), int64(1))

		// —— 回滚 ——
		tx = txBegin(t, db)
		if err := txInsert(tx, 2, "rollback_me"); err != nil {
			t.Fatalf("事务内 INSERT 失败: %v", err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatalf("Rollback 失败: %v", err)
		}
		assertEq(t, "回滚后其他连接看不到", txCount(t, obs), int64(1))
		assertEq(t, "回滚后本连接池也看不到", txCount(t, db), int64(1))

		// —— 带参数的写入（binary 走 EXECUTE，text 走客户端拼接）——
		tx = txBegin(t, db)
		if _, err := tx.Exec("INSERT INTO "+txTable+" (id, name, n) VALUES (?, ?, ?)", 3, "param", 7); err != nil {
			t.Fatalf("事务内带参 INSERT 失败: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("带参写入后 Commit 失败: %v", err)
		}
		var n int64
		if err := obs.QueryRow("SELECT n FROM " + txTable + " WHERE id = 3").Scan(&n); err != nil {
			diff(t, "带参写入提交后读不到: %v", err)
		} else {
			assertEq(t, "带参写入提交后的值", n, int64(7))
		}

		// —— 事务结束后再用：database/sql 应返回 sql.ErrTxDone，不应碰服务端 ——
		if err := tx.Commit(); err != sql.ErrTxDone {
			diff(t, "重复 Commit 应返回 sql.ErrTxDone，实际: %v", err)
		}
		if err := tx.Rollback(); err != sql.ErrTxDone {
			diff(t, "Commit 后 Rollback 应返回 sql.ErrTxDone，实际: %v", err)
		}
		if _, err := tx.Exec("SELECT 1"); err != sql.ErrTxDone {
			diff(t, "Commit 后 Exec 应返回 sql.ErrTxDone，实际: %v", err)
		}

		// —— 空事务 ——
		tx = txBegin(t, db)
		if err := tx.Commit(); err != nil {
			diff(t, "空事务 Commit 失败: %v", err)
		}
		tx = txBegin(t, db)
		if err := tx.Rollback(); err != nil {
			diff(t, "空事务 Rollback 失败: %v", err)
		}

		// —— 事务后连接池应正常 ——
		var one int
		if err := db.QueryRow("SELECT 1").Scan(&one); err != nil || one != 1 {
			diff(t, "一连串事务之后连接池异常: err=%v one=%d", err, one)
		}
	})
}

// ------------------------------------------------------------
// 隔离级别
// ------------------------------------------------------------

// txSnapshotProbe：事务 A 读一次行数 → 另一连接插入并自动提交 → A 再读一次。
// 返回两次行数、事务内读到的隔离级别变量值。c2 == c1 表示快照隔离（读不到并发提交）。
func txSnapshotProbe(db, obs *sql.DB, opts *sql.TxOptions, newID int, isoQ string) (c1, c2 int64, iso string, err error) {
	ctx, cancel := txCtx(20 * time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return 0, 0, "", fmt.Errorf("BeginTx 失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // 成功路径已 Commit，这里只兜底

	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+txTable).Scan(&c1); err != nil {
		return 0, 0, "", fmt.Errorf("事务内第一次读失败: %w", err)
	}
	if err = txInsert(obs, newID, "concurrent"); err != nil {
		return c1, 0, "", fmt.Errorf("另一连接插入失败（可能被事务内的读阻塞）: %w", err)
	}
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+txTable).Scan(&c2); err != nil {
		return c1, 0, "", fmt.Errorf("事务内第二次读失败: %w", err)
	}
	if isoQ != "" {
		var v sql.NullString
		if qerr := tx.QueryRowContext(ctx, isoQ).Scan(&v); qerr == nil {
			iso = v.String
		} else {
			iso = "读取失败: " + qerr.Error()
		}
	}
	if err = tx.Commit(); err != nil {
		return c1, c2, iso, fmt.Errorf("Commit 失败: %w", err)
	}
	return c1, c2, iso, nil
}

func TestTx_Isolation(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db, 1)
		obs := openDB(t, cfg.DSN(proto))

		// 先在事务外探测哪个变量名可读；事务里读一个不存在的变量会把 PG 事务置为中止态，所以不能在事务里试错
		isoQ := ""
		for _, q := range []string{"SELECT @@transaction_isolation", "SELECT @@tx_isolation"} {
			var v sql.NullString
			if err := db.QueryRow(q).Scan(&v); err == nil {
				isoQ = q
				observe(t, "会话默认隔离级别 %s = %q (MySQL 8.0 默认为 REPEATABLE-READ)", q, v.String)
				break
			}
		}
		if isoQ == "" {
			observe(t, "@@transaction_isolation / @@tx_isolation 均不可读，只能从行为判断隔离级别")
		}

		levels := []struct {
			name   string
			opts   *sql.TxOptions
			expect string // same: 第二次读应与第一次相同；more: 应多 1 行；observe: 只记录
			note   string
		}{
			{"默认级别", nil, "observe",
				"MySQL 默认 REPEATABLE READ 读不到并发插入；openGauss 默认 READ COMMITTED 读得到。取决于服务端 default_transaction_isolation"},
			{"READ_COMMITTED", &sql.TxOptions{Isolation: sql.LevelReadCommitted}, "more", ""},
			{"REPEATABLE_READ", &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, "same", ""},
			{"SERIALIZABLE", &sql.TxOptions{Isolation: sql.LevelSerializable}, "same",
				"openGauss 的 SERIALIZABLE 等价于 REPEATABLE READ"},
			{"READ_UNCOMMITTED", &sql.TxOptions{Isolation: sql.LevelReadUncommitted}, "observe",
				"openGauss 把 READ UNCOMMITTED 当 READ COMMITTED 处理，预期读得到"},
		}
		nextID := 100
		for _, lv := range levels {
			lv := lv
			nextID++
			id := nextID
			t.Run(lv.name, func(t *testing.T) {
				c1, c2, iso, err := txSnapshotProbe(db, obs, lv.opts, id, isoQ)
				if err != nil {
					if lv.expect == "observe" {
						observe(t, "%s: %v", lv.name, err)
					} else {
						diff(t, "%s: %v", lv.name, err)
					}
					return
				}
				behave := "读到了并发插入"
				if c2 == c1 {
					behave = "未读到并发插入（快照隔离）"
				}
				switch lv.expect {
				case "same":
					if c2 != c1 {
						diff(t, "显式 %s 未生效：第一次 %d 行，另一连接插入并提交后第二次 %d 行，事务内不应看到（事务内 %s=%q）",
							lv.name, c1, c2, isoQ, iso)
					} else {
						observe(t, "%s: %s（%d → %d），事务内 %s=%q", lv.name, behave, c1, c2, isoQ, iso)
					}
				case "more":
					if c2 != c1+1 {
						diff(t, "显式 %s 未生效：第一次 %d 行，另一连接插入并提交后第二次 %d 行，应读到新行（事务内 %s=%q）",
							lv.name, c1, c2, isoQ, iso)
					} else {
						observe(t, "%s: %s（%d → %d），事务内 %s=%q", lv.name, behave, c1, c2, isoQ, iso)
					}
				default:
					observe(t, "%s: %s（%d → %d），事务内 %s=%q。%s", lv.name, behave, c1, c2, isoQ, iso, lv.note)
				}
			})
		}

		// —— 只读事务：驱动发 START TRANSACTION READ ONLY，写入必须被拒 ——
		before := txCount(t, obs)
		t.Run("READ_ONLY", func(t *testing.T) {
			ctx, cancel := txCtx(10 * time.Second)
			defer cancel()
			tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				diff(t, "BeginTx(ReadOnly) 失败: %v", err)
				return
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := txCountErr(tx); err != nil {
				diff(t, "只读事务内 SELECT 失败: %v", err)
				return
			}
			err = txInsert(tx, 999, "readonly")
			if err == nil {
				diff(t, "只读事务内 INSERT 居然成功 (MySQL 报 1792)")
				return
			}
			code, msg, _ := mysqlErrCode(err)
			observe(t, "只读事务内 INSERT 被拒绝: code=%d msg=%q (MySQL 为 1792)", code, msg)
		})
		assertEq(t, "只读事务未写入任何数据", txCount(t, obs), before)
	})
}

// ------------------------------------------------------------
// 事务内语句报错之后（MySQL 与 PG 语义差异最大的地方，也是 A-1 的高危区）
// ------------------------------------------------------------

func TestTx_ErrorHandling(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			obs := openDB(t, cfg.DSN(proto))

			// 每个子用例用独立连接池：A-1 会污染事务所在的连接，不能让它传染给下一个子用例
			t.Run("字面量报错后继续执行", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				setupTxTable(t, db, 1)
				tx := txBegin(t, db)
				defer func() { _ = tx.Rollback() }()

				err := txInsert(tx, 1, "dup")
				if err == nil {
					diff(t, "主键冲突的 INSERT 居然成功")
					return
				}
				code, msg, _ := mysqlErrCode(err)
				observe(t, "事务内主键冲突: code=%d msg=%q (MySQL 为 1062)", code, msg)

				err = txInsert(tx, 2, "after_error")
				switch {
				case err == nil:
					observe(t, "报错后同一事务继续 INSERT 成功（与 MySQL 一致：单条语句失败不影响事务）")
				case txIsAbortErr(err):
					known(t, "B-18", "报错后事务被整体置为中止态，后续语句一律失败: %v（MySQL 只回滚失败的那条语句，事务本身可继续）", err)
				default:
					diff(t, "报错后同一事务继续 INSERT 失败，且不是中止态错误: %v", err)
				}
				if err := tx.Rollback(); err != nil {
					diff(t, "报错后 Rollback 失败: %v", err)
				}
				assertEq(t, "回滚后行数", txCount(t, obs), int64(1))
			})

			t.Run("带参数报错_EXECUTE阶段", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				setupTxTable(t, db, 1)
				tx := txBegin(t, db)
				defer func() { _ = tx.Rollback() }()
				ctx, cancel := txCtx(10 * time.Second)
				defer cancel()

				_, err := tx.ExecContext(ctx, "INSERT INTO "+txTable+" (id, name, n) VALUES (?, ?, ?)", 1, "dup", 0)
				if err == nil {
					diff(t, "带参主键冲突的 INSERT 居然成功")
					return
				}
				code, msg, _ := mysqlErrCode(err)
				observe(t, "事务内带参主键冲突: code=%d msg=%q", code, msg)

				// 事务连接上紧接着发一条文本查询。A-1 的症状是"返回空值/空结果集且不报错"
				var name sql.NullString
				qerr := tx.QueryRowContext(ctx, "SELECT name FROM "+txTable+" WHERE id = 1").Scan(&name)
				switch {
				case qerr == nil && name.Valid && name.String == "seed1":
					observe(t, "带参报错后事务内文本查询正常返回（与 MySQL 一致）")
				case qerr == nil:
					known(t, "A-1", "带参 EXECUTE 报错后，事务内文本查询返回异常值 valid=%v %q 且无错误", name.Valid, name.String)
				case txIsAbortErr(qerr):
					observe(t, "带参报错后事务内查询返回中止态错误（同上一用例，事务已被整体中止）: %v", qerr)
				case proto == ProtoBinary:
					known(t, "A-1", "带参 EXECUTE 报错后事务内文本查询失败: %v", qerr)
				default:
					diff(t, "带参报错后事务内查询失败: %v", qerr)
				}

				if rerr := tx.Rollback(); rerr != nil {
					if proto == ProtoBinary {
						known(t, "A-1", "带参 EXECUTE 报错后 Rollback 失败: %v", rerr)
					} else {
						diff(t, "带参报错后 Rollback 失败: %v", rerr)
					}
				}
				assertEq(t, "无论中间发生什么，都不应有数据被提交", txCount(t, obs), int64(1))
			})

			t.Run("报错后直接Commit", func(t *testing.T) {
				db := openIsolatedDB(t, cfg.DSN(proto))
				setupTxTable(t, db, 1)
				tx := txBegin(t, db)
				defer func() { _ = tx.Rollback() }()

				if err := txInsert(tx, 1, "dup"); err == nil {
					diff(t, "主键冲突的 INSERT 居然成功")
					return
				}
				err2 := txInsert(tx, 2, "after_error")
				cerr := tx.Commit()
				got := txCount(t, obs)
				switch {
				case cerr == nil && got == 2:
					observe(t, "报错后 Commit 成功且 id=2 已持久化（与 MySQL 一致）")
				case cerr == nil && got == 1:
					known(t, "A-9", "Commit 返回 nil，但事务实际被回滚（id=2 未持久化；第二条 INSERT 的错误为 %v）：应用层拿不到任何报错就丢了数据", err2)
				case cerr != nil:
					observe(t, "报错后 Commit 返回错误 %v，持久化行数=%d（MySQL: Commit 成功且行数=2）", cerr, got)
				default:
					diff(t, "报错后 Commit=%v 行数=%d，不在预期范围", cerr, got)
				}
			})

			// SAVEPOINT 是两种语义下都能用的"局部回滚"写法，指导文档要推荐它；
			// 带参数版本用来看 A-1 会不会把这条恢复路径也打断
			for _, withParam := range []bool{false, true} {
				withParam := withParam
				name := "SAVEPOINT恢复_字面量"
				if withParam {
					name = "SAVEPOINT恢复_带参数"
				}
				t.Run(name, func(t *testing.T) {
					db := openIsolatedDB(t, cfg.DSN(proto))
					setupTxTable(t, db, 1)
					tx := txBegin(t, db)
					defer func() { _ = tx.Rollback() }()
					ctx, cancel := txCtx(10 * time.Second)
					defer cancel()

					report := func(format string, args ...any) {
						if withParam && proto == ProtoBinary {
							known(t, "A-1", format, args...)
						} else {
							diff(t, format, args...)
						}
					}

					if _, err := tx.ExecContext(ctx, "SAVEPOINT sp1"); err != nil {
						diff(t, "SAVEPOINT 失败: %v", err)
						return
					}
					var err error
					if withParam {
						_, err = tx.ExecContext(ctx, "INSERT INTO "+txTable+" (id, name, n) VALUES (?, ?, ?)", 1, "dup", 0)
					} else {
						err = txInsert(tx, 1, "dup")
					}
					if err == nil {
						diff(t, "主键冲突的 INSERT 居然成功")
						return
					}
					if _, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT sp1"); err != nil {
						report("ROLLBACK TO SAVEPOINT 失败: %v", err)
						return
					}
					if err := txInsert(tx, 2, "recovered"); err != nil {
						report("ROLLBACK TO SAVEPOINT 之后 INSERT 失败: %v", err)
						return
					}
					if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT sp1"); err != nil {
						observe(t, "RELEASE SAVEPOINT 失败: %v", err)
					}
					if err := tx.Commit(); err != nil {
						report("SAVEPOINT 恢复后 Commit 失败: %v", err)
						return
					}
					assertEq(t, "SAVEPOINT 恢复后提交的行数", txCount(t, obs), int64(2))
				})
			}
		})
	}
}

// ------------------------------------------------------------
// 锁：行锁等待与死锁检测
// ------------------------------------------------------------

// 事务 A 用 SELECT ... FOR UPDATE 锁住一行并持有一段时间，事务 B 更新同一行必须等 A 提交
func TestTx_LockWait(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db, 1)
		obs := openDB(t, cfg.DSN(proto))
		ctx, cancel := txCtx(30 * time.Second)
		defer cancel()

		txA, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("Begin A 失败: %v", err)
		}
		defer func() { _ = txA.Rollback() }()
		var n int64
		if err := txA.QueryRowContext(ctx, "SELECT n FROM "+txTable+" WHERE id = 1 FOR UPDATE").Scan(&n); err != nil {
			diff(t, "SELECT ... FOR UPDATE 失败: %v", err)
			return
		}

		const hold = 800 * time.Millisecond
		type result struct {
			elapsed time.Duration
			err     error
		}
		done := make(chan result, 1)
		go func() {
			start := time.Now()
			txB, err := obs.BeginTx(ctx, nil)
			if err != nil {
				done <- result{0, err}
				return
			}
			_, err = txB.ExecContext(ctx, "UPDATE "+txTable+" SET n = n + 10 WHERE id = 1")
			if err == nil {
				err = txB.Commit()
			} else {
				_ = txB.Rollback()
			}
			done <- result{time.Since(start), err}
		}()

		time.Sleep(hold)
		if _, err := txA.ExecContext(ctx, "UPDATE "+txTable+" SET n = n + 1 WHERE id = 1"); err != nil {
			diff(t, "持锁事务 A 自己更新失败: %v", err)
		}
		if err := txA.Commit(); err != nil {
			diff(t, "事务 A Commit 失败: %v", err)
		}

		r := <-done
		if r.err != nil {
			diff(t, "被阻塞的事务 B 最终失败: %v", r.err)
			return
		}
		if r.elapsed < hold-100*time.Millisecond {
			diff(t, "事务 B 只用了 %v 就完成，未被 A 的行锁阻塞（A 持锁 %v）", r.elapsed, hold)
		} else {
			observe(t, "事务 B 被行锁阻塞，%v 后完成（A 持锁 %v）", r.elapsed, hold)
		}
		var final int64
		if err := obs.QueryRow("SELECT n FROM " + txTable + " WHERE id = 1").Scan(&final); err != nil {
			diff(t, "读取最终值失败: %v", err)
			return
		}
		assertEq(t, "两个事务串行执行后的 n", final, int64(11))
	})
}

// A 锁 1 再锁 2，B 锁 2 再锁 1：服务端必须检测到死锁并终止其中一个
func TestTx_Deadlock(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db, 1, 2)
		obs := openDB(t, cfg.DSN(proto))
		ctx, cancel := txCtx(30 * time.Second)
		defer cancel()

		txA, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("Begin A 失败: %v", err)
		}
		defer func() { _ = txA.Rollback() }()
		txB, err := obs.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("Begin B 失败: %v", err)
		}
		defer func() { _ = txB.Rollback() }()

		upd := func(tx *sql.Tx, id int) error {
			_, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE %s SET n = n + 1 WHERE id = %d", txTable, id))
			return err
		}
		if err := upd(txA, 1); err != nil {
			t.Fatalf("A 锁行 1 失败: %v", err)
		}
		if err := upd(txB, 2); err != nil {
			t.Fatalf("B 锁行 2 失败: %v", err)
		}

		errA := make(chan error, 1)
		go func() { errA <- upd(txA, 2) }() // 阻塞等 B
		time.Sleep(300 * time.Millisecond)
		start := time.Now()
		eB := upd(txB, 1) // 形成环
		if eB != nil {
			_ = txB.Rollback() // 先结束 B，A 才能拿到锁
		}
		eA := <-errA
		detect := time.Since(start)

		switch {
		case eA == nil && eB == nil:
			diff(t, "两个事务互相等待却都成功了，服务端未检测到死锁")
		case eA != nil && eB != nil:
			diff(t, "死锁后两个事务都失败了: A=%v B=%v（MySQL 只回滚其中一个）", eA, eB)
		default:
			victim, verr := "B", eB
			if eA != nil {
				victim, verr = "A", eA
			}
			code, msg, _ := mysqlErrCode(verr)
			observe(t, "死锁在 %v 内被检测到，牺牲事务 %s: code=%d msg=%q (MySQL 为 1213)", detect, victim, code, msg)
		}

		// 收尾：出错的回滚（已回滚的再回滚会得到 ErrTxDone，无害），幸存的提交
		if eA != nil {
			_ = txA.Rollback()
		} else if err := txA.Commit(); err != nil {
			diff(t, "幸存事务 A Commit 失败: %v", err)
		}
		if eB != nil {
			_ = txB.Rollback()
		} else if err := txB.Commit(); err != nil {
			diff(t, "幸存事务 B Commit 失败: %v", err)
		}

		// 幸存者改了两行各 +1，牺牲者的改动全部回滚 → 合计 2；两个都死则为 0
		var sum int64
		if err := obs.QueryRow("SELECT SUM(n) FROM " + txTable).Scan(&sum); err != nil {
			diff(t, "读取最终值失败: %v", err)
			return
		}
		if eA == nil || eB == nil {
			assertEq(t, "死锁处理后 SUM(n)", sum, int64(2))
		}
		var one int
		if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
			diff(t, "死锁之后连接池异常: %v", err)
		}
	})
}

// 8 个协程各跑 10 个事务，对同一行 n = n + 1，最终应恰好等于 80
func TestTx_Concurrent(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db, 1)
		db.SetMaxOpenConns(8)
		const workers, perWorker = 8, 10

		var wg sync.WaitGroup
		errs := make(chan error, workers*perWorker)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < perWorker; i++ {
					ctx, cancel := txCtx(20 * time.Second)
					tx, err := db.BeginTx(ctx, nil)
					if err != nil {
						cancel()
						errs <- fmt.Errorf("worker %d #%d Begin: %w", w, i, err)
						return
					}
					_, err = tx.ExecContext(ctx, "UPDATE "+txTable+" SET n = n + 1 WHERE id = 1")
					if err == nil {
						err = tx.Commit()
					} else {
						_ = tx.Rollback()
					}
					cancel()
					if err != nil {
						errs <- fmt.Errorf("worker %d #%d: %w", w, i, err)
						return
					}
				}
			}(w)
		}
		wg.Wait()
		close(errs)
		fails := 0
		for err := range errs {
			fails++
			observe(t, "并发事务失败: %v", err)
		}

		var n int64
		if err := db.QueryRow("SELECT n FROM " + txTable + " WHERE id = 1").Scan(&n); err != nil {
			diff(t, "读取最终值失败: %v", err)
			return
		}
		if fails > 0 {
			diff(t, "%d 个并发事务失败，最终 n=%d（期望 %d）", fails, n, workers*perWorker)
		} else {
			assertEq(t, "8 协程 × 10 事务并发累加后的 n", n, int64(workers*perWorker))
		}
	})
}

// ------------------------------------------------------------
// context 取消 / 超时
// ------------------------------------------------------------

func TestTx_ContextCancel(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db)
		obs := openDB(t, cfg.DSN(proto))

		// —— 取消：database/sql 会在 ctx 结束时自动回滚 ——
		ctx, cancel := context.WithCancel(context.Background())
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			cancel()
			t.Fatalf("BeginTx 失败: %v", err)
		}
		if err := txInsert(tx, 1, "cancel_me"); err != nil {
			cancel()
			t.Fatalf("事务内 INSERT 失败: %v", err)
		}
		cancel()
		time.Sleep(200 * time.Millisecond) // database/sql 的 ctx 监听协程需要一点时间执行回滚
		if err := tx.Commit(); err == nil {
			diff(t, "context 取消后 Commit 居然成功")
		} else {
			observe(t, "context 取消后 Commit 返回: %v（期望 sql.ErrTxDone 或 context canceled）", err)
		}
		assertEq(t, "context 取消后其他连接看不到数据", txCount(t, obs), int64(0))
		var one int
		if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
			diff(t, "context 取消后连接池不可用: %v", err)
		}

		// —— 超时：事务里跑一条慢查询，ctx 到期后驱动应中断并回滚 ——
		sleep := poolSleepExpr(t, db)
		if sleep == "" {
			observe(t, "SLEEP()/pg_sleep() 均不可用，跳过超时子场景")
			return
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel2()
		tx2, err := db.BeginTx(ctx2, nil)
		if err != nil {
			diff(t, "BeginTx(timeout) 失败: %v", err)
			return
		}
		if err := txInsert(tx2, 2, "timeout_me"); err != nil {
			diff(t, "超时事务内 INSERT 失败: %v", err)
			return
		}
		start := time.Now()
		_, err = tx2.ExecContext(ctx2, "SELECT "+fmt.Sprintf(sleep, 3))
		elapsed := time.Since(start)
		switch {
		case err == nil:
			diff(t, "500ms 超时的 ctx 下事务内 3 秒慢查询居然成功返回（耗时 %v）", elapsed)
		case elapsed > 2*time.Second:
			diff(t, "ctx 超时后驱动未及时中断，%v 才返回: %v", elapsed, err)
		default:
			observe(t, "事务内慢查询 %v 后被 ctx 中断: %v", elapsed, err)
		}
		if err := tx2.Commit(); err == nil {
			diff(t, "ctx 超时后 Commit 居然成功")
		}
		assertEq(t, "ctx 超时后事务数据未提交", txCount(t, obs), int64(0))
		if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
			diff(t, "ctx 超时后连接池不可用: %v", err)
		}
	})
}

// ------------------------------------------------------------
// DDL 与事务：MySQL 隐式提交，PG 可回滚
// ------------------------------------------------------------

func TestTx_DDL(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db)
		obs := openDB(t, cfg.DSN(proto))
		const ddlTable = "t_tx_ddl"
		mustExec(t, db, "DROP TABLE IF EXISTS "+ddlTable)
		t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + ddlTable) })

		tx := txBegin(t, db)
		defer func() { _ = tx.Rollback() }()
		if err := txInsert(tx, 1, "before_ddl"); err != nil {
			t.Fatalf("事务内 INSERT 失败: %v", err)
		}
		ctx, cancel := txCtx(10 * time.Second)
		defer cancel()
		if _, err := tx.ExecContext(ctx, "CREATE TABLE "+ddlTable+" (id INT PRIMARY KEY)"); err != nil {
			diff(t, "事务内 CREATE TABLE 失败: %v", err)
			return
		}
		if err := tx.Rollback(); err != nil {
			diff(t, "DDL 之后 Rollback 报错: %v", err)
		}

		rows := txCount(t, obs)
		_, terr := obs.Exec("SELECT 1 FROM " + ddlTable + " WHERE 1 = 0")
		tblExists := terr == nil
		switch {
		case rows == 1 && tblExists:
			observe(t, "DDL 触发隐式提交：之前的 INSERT 已持久化、表已创建，之后的 Rollback 无效（与 MySQL 一致）")
		case rows == 0 && !tblExists:
			observe(t, "DDL 可回滚：INSERT 与 CREATE TABLE 一起被回滚（PostgreSQL 语义；MySQL 会隐式提交，迁移时依赖隐式提交的代码要改）")
		default:
			diff(t, "DDL 回滚后状态不一致: 行数=%d 表存在=%v", rows, tblExists)
		}
	})
}

// ------------------------------------------------------------
// autocommit=0：不经 database/sql 的 Tx，靠会话变量手动管理事务
// ------------------------------------------------------------

func TestTx_Autocommit(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		setupTxTable(t, db)
		obs := openDB(t, cfg.DSN(proto))
		ctx, cancel := txCtx(20 * time.Second)
		defer cancel()

		conn, err := db.Conn(ctx) // 固定一条物理连接，会话变量才有意义
		if err != nil {
			t.Fatalf("db.Conn 失败: %v", err)
		}
		defer conn.Close()

		readAC := func() string {
			var v sql.NullString
			if err := conn.QueryRowContext(ctx, "SELECT @@autocommit").Scan(&v); err != nil {
				return "读取失败: " + err.Error()
			}
			return v.String
		}
		observe(t, "初始 @@autocommit = %s (MySQL 为 1)", readAC())

		if _, err := conn.ExecContext(ctx, "SET autocommit = 0"); err != nil {
			diff(t, "SET autocommit = 0 失败: %v", err)
			return
		}
		observe(t, "SET autocommit = 0 后 @@autocommit = %s", readAC())

		if err := txInsert(conn, 1, "ac0"); err != nil {
			diff(t, "autocommit=0 下 INSERT 失败: %v", err)
			return
		}
		assertEq(t, "autocommit=0 且未 COMMIT，其他连接不可见", txCount(t, obs), int64(0))
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			diff(t, "手动 COMMIT 失败: %v", err)
			return
		}
		assertEq(t, "手动 COMMIT 后其他连接可见", txCount(t, obs), int64(1))

		if err := txInsert(conn, 2, "ac0_rollback"); err != nil {
			diff(t, "autocommit=0 下第二次 INSERT 失败: %v", err)
			return
		}
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			diff(t, "手动 ROLLBACK 失败: %v", err)
			return
		}
		assertEq(t, "手动 ROLLBACK 后其他连接看不到", txCount(t, obs), int64(1))

		if _, err := conn.ExecContext(ctx, "SET autocommit = 1"); err != nil {
			diff(t, "SET autocommit = 1 失败: %v", err)
			return
		}
		if err := txInsert(conn, 3, "ac1"); err != nil {
			diff(t, "恢复 autocommit=1 后 INSERT 失败: %v", err)
			return
		}
		assertEq(t, "恢复 autocommit=1 后 INSERT 立即可见", txCount(t, obs), int64(2))
	})
}

// ------------------------------------------------------------
// 事务与物理连接的绑定
// ------------------------------------------------------------

func TestTx_ConnPinning(t *testing.T) {
	forEachProto(t, func(t *testing.T, db *sql.DB, proto string) {
		poolIDInit(db)
		tx := txBegin(t, db)
		defer func() { _ = tx.Rollback() }()

		p1, err := poolSessID(tx)
		if err != nil {
			diff(t, "查询会话标识失败: %v", err)
			return
		}
		p2, err := poolSessID(tx)
		if err != nil {
			diff(t, "事务内第二次查询会话标识失败: %v", err)
			return
		}
		assertEq(t, "事务内两次查询落在同一条物理连接", p2, p1)

		// 事务进行中从连接池再取一条：不能拿到事务正在用的那条
		p3, err := poolSessID(db)
		if err != nil {
			observe(t, "事务进行中从连接池再取一条连接失败: %v（连接池上限可能为 1）", err)
		} else if p3 == p1 {
			diff(t, "事务进行中 db.QueryRow 复用了事务的连接 %v，违反 database/sql 的连接独占语义", p1)
		} else {
			observe(t, "事务占用 %v，事务外查询走了另一条连接 %v", p1, p3)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit 失败: %v", err)
		}
		p4, err := poolSessID(db)
		if err != nil {
			diff(t, "事务结束后查询失败: %v", err)
			return
		}
		observe(t, "事务结束后连接池分配到 %v（事务用过的 %v，事务外用过的 %v）", p4, p1, p3)
	})
}
