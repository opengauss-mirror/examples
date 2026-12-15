package gausstest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// ============================================================
// 阶段 5-B：连接池与并发测试（开发方案 3.3 测试矩阵"连接池与并发"行）
//
// 连接池本身是 database/sql 实现的，跟 dolphin 无关；本文件真正要验证的是池的每一种
// 行为落到服务端时是否正确：
//   - 复用：多次查询是否真的走同一条物理连接（服务端 pg_backend_pid 不变）
//   - 关闭：客户端 COM_QUIT / 到期关闭 / 取消关闭之后，服务端会话是否及时结束（不结束 = 会话泄漏）
//   - 上限：MaxOpenConns 是否被服务端看到的连接数印证
//   - 恢复：服务端主动断开后，池能否透明重建连接
//   - 并发：多协程混合 Query/Exec/Stmt/Tx 时结果是否正确
//   - 会话状态：复用连接时用户变量 / 会话变量 / 临时表是否保留（MySQL 亦保留，文档要提醒）
//   - 建连风暴：频繁握手 + COM_QUIT 是否稳定、是否泄漏会话
//
// 每个测试都自己 openDB 并显式设置全部池参数，不依赖 forEachProto 给的默认池。
//
// 【连接身份怎么认】（阶段 5 首轮后修正，问题清单 C-8）
// openGauss 一个连接一个线程，pg_backend_pid() / CONNECTION_ID() 返回的是线程 ID
// （线程描述符的内存地址）。连接断开、线程退出后，新建的线程很可能拿到同一个地址，
// 所以 pid 会被先后建立的不同连接复用。首轮只用 pid 认连接，把"新连接复用了旧 pid"
// 误判成"没换连接 / 会话泄漏 / 被杀的会话还活着"，10 条 DIFF 全是这个原因。
// 现在用 pid + backend_start（会话启动时间，精确到微秒）组合认连接：同一时刻 pid 唯一，
// 先后复用同一 pid 的两个会话启动时间不同。
// ============================================================

const poolTable = "t_pool"

func setupPoolTable(t *testing.T, db *sql.DB, rows int) {
	t.Helper()
	mustExec(t, db, "DROP TABLE IF EXISTS "+poolTable)
	mustExec(t, db, "CREATE TABLE "+poolTable+" (id INT PRIMARY KEY, v INT NOT NULL)")
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + poolTable) })
	var b strings.Builder
	b.WriteString("INSERT INTO " + poolTable + " (id, v) VALUES ")
	for i := 1; i <= rows; i++ {
		if i > 1 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "(%d, %d)", i, i)
	}
	mustExec(t, db, b.String())
}

// poolOpen 打开一个全新的连接池并显式设定所有池参数
func poolOpen(t *testing.T, proto string, maxOpen, maxIdle int) *sql.DB {
	t.Helper()
	db := openDB(t, cfg.DSN(proto))
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	return db
}

// poolSess 是一个服务端会话的身份：pid 在同一时刻唯一，start 区分先后复用同一 pid 的会话。
// 两个字段都可比较，poolSess 可以直接用 == 比较、当 map 的 key。
type poolSess struct {
	PID   int64
	Start string // pg_stat_activity.backend_start，格式见 poolStartFmt；探测失败时为空串
}

func (s poolSess) String() string {
	if s.Start == "" {
		return fmt.Sprintf("pid=%d", s.PID)
	}
	return fmt.Sprintf("pid=%d@%s", s.PID, s.Start)
}

const poolStartFmt = "YYYY-MM-DD HH24:MI:SS.US"

// 会话标识列：默认 pid（对应 pg_backend_pid()）；服务端开了线程池（enable_thread_pool=on）时
// 多个会话共用线程，改用 sessionid（对应 pg_current_sessid()）。
// poolStartExpr 为空表示 backend_start 不可用，退化为只用 pid（并在日志里提示）。只探测一次。
var (
	poolIDOnce    sync.Once
	poolIDExpr    = "pg_backend_pid()"
	poolIDCol     = "pid"
	poolStartExpr = "to_char(backend_start, '" + poolStartFmt + "')"
	poolIDNote    string
)

func poolIDInit(db *sql.DB) {
	poolIDOnce.Do(func() {
		var v sql.NullString
		if err := db.QueryRow("SELECT current_setting('enable_thread_pool')").Scan(&v); err == nil && v.String == "on" {
			var sid int64
			if err := db.QueryRow("SELECT pg_current_sessid()").Scan(&sid); err == nil {
				poolIDExpr, poolIDCol = "pg_current_sessid()", "sessionid"
			}
		}
		var st sql.NullString
		q := fmt.Sprintf("SELECT %s FROM pg_stat_activity WHERE %s = %s", poolStartExpr, poolIDCol, poolIDExpr)
		if err := db.QueryRow(q).Scan(&st); err != nil || !st.Valid {
			poolIDNote = fmt.Sprintf("backend_start 不可用（%v），退化为只用 %s 认连接，pid 复用会导致误判", err, poolIDCol)
			poolStartExpr = ""
			fmt.Println("!! " + poolIDNote)
		}
	})
}

// poolSessID 返回当前语句所在服务端会话的身份。
// 用来判断两条语句是否落在同一条物理连接上，也用于跟 pg_stat_activity 关联。
// 不带参数 → 走 COM_QUERY，不会触发二进制参数编码的已知问题。
func poolSessID(q txQueryer) (poolSess, error) {
	ctx, cancel := txCtx(5 * time.Second)
	defer cancel()
	var s poolSess
	if poolStartExpr == "" {
		err := q.QueryRowContext(ctx, "SELECT "+poolIDExpr).Scan(&s.PID)
		return s, err
	}
	var start sql.NullString
	err := q.QueryRowContext(ctx, fmt.Sprintf("SELECT %s, %s FROM pg_stat_activity WHERE %s = %s",
		poolIDCol, poolStartExpr, poolIDCol, poolIDExpr)).Scan(&s.PID, &start)
	s.Start = start.String
	return s, err
}

// poolSessionState 查某个会话在 pg_stat_activity 里是否还在，以及它的 state。
// 同时匹配 pid 和启动时间：同 pid 的新会话不算"旧会话还活着"。
func poolSessionState(db *sql.DB, s poolSess) (alive bool, state string, err error) {
	ctx, cancel := txCtx(5 * time.Second)
	defer cancel()
	q := fmt.Sprintf("SELECT state FROM pg_stat_activity WHERE %s = %d", poolIDCol, s.PID)
	if poolStartExpr != "" && s.Start != "" {
		q += fmt.Sprintf(" AND %s = '%s'", poolStartExpr, s.Start)
	}
	var st sql.NullString
	err = db.QueryRowContext(ctx, q).Scan(&st)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, st.String, nil
}

// poolDistinctPIDs 统计一组会话里有多少个不同的 pid（用来在日志里量化 pid 复用）
func poolDistinctPIDs(ss []poolSess) int {
	m := map[int64]bool{}
	for _, s := range ss {
		m[s.PID] = true
	}
	return len(m)
}

// poolSessionCount 当前用户在服务端的会话总数（用 pid 反查 usename，避免 current_user 在 B 模式下的语义歧义）
func poolSessionCount(db *sql.DB) (int64, error) {
	ctx, cancel := txCtx(5 * time.Second)
	defer cancel()
	var c int64
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity
		WHERE usename = (SELECT usename FROM pg_stat_activity WHERE pid = pg_backend_pid() LIMIT 1)`).Scan(&c)
	return c, err
}

// poolSleepExpr 探测服务端可用的休眠函数：MySQL 风格 SLEEP(n) 优先，其次 pg_sleep(n)。
// 返回带 %d 的格式串，两个都不可用返回 ""。
func poolSleepExpr(t *testing.T, db *sql.DB) string {
	t.Helper()
	for _, cand := range []string{"SLEEP(%d)", "pg_sleep(%d)"} {
		if _, err := db.Exec("SELECT " + fmt.Sprintf(cand, 0)); err == nil {
			return cand
		}
	}
	return ""
}

// poolWaitGone 轮询等待一组会话从 pg_stat_activity 消失，返回超时后仍存活的会话
func poolWaitGone(t *testing.T, checker *sql.DB, sess []poolSess, timeout time.Duration) ([]poolSess, error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var lingering []poolSess
		for _, p := range sess {
			alive, _, err := poolSessionState(checker, p)
			if err != nil {
				return nil, err
			}
			if alive {
				lingering = append(lingering, p)
			}
		}
		if len(lingering) == 0 || time.Now().After(deadline) {
			return lingering, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ------------------------------------------------------------
// 复用与关闭
// ------------------------------------------------------------

func TestPool_Reuse(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := poolOpen(t, proto, 1, 1)
			poolIDInit(db)

			// CONNECTION_ID() 是 MySQL 应用常用的函数，只观察一次可不可用
			var cid sql.NullString
			if err := db.QueryRow("SELECT CONNECTION_ID()").Scan(&cid); err != nil {
				observe(t, "CONNECTION_ID() 不可用: %v", err)
			} else {
				observe(t, "CONNECTION_ID() = %s", cid.String)
			}

			// MaxOpen=1 MaxIdle=1：30 次查询必须复用同一条连接
			seen := map[poolSess]int{}
			for i := 0; i < 30; i++ {
				s, err := poolSessID(db)
				if err != nil {
					t.Fatalf("第 %d 次查询失败: %v", i+1, err)
				}
				seen[s]++
			}
			assertEq(t, "MaxOpen=1 MaxIdle=1 时 30 次查询用到的物理连接数", len(seen), 1)
			st := db.Stats()
			assertEq(t, "Stats.OpenConnections", st.OpenConnections, 1)
			assertEq(t, "Stats.Idle", st.Idle, 1)
			observe(t, "Stats: MaxOpen=%d Open=%d InUse=%d Idle=%d WaitCount=%d",
				st.MaxOpenConnections, st.OpenConnections, st.InUse, st.Idle, st.WaitCount)

			// MaxIdle=0：每次查询都新建连接，用完立刻 COM_QUIT
			db.SetMaxIdleConns(0)
			var sess []poolSess
			for i := 0; i < 5; i++ {
				s, err := poolSessID(db)
				if err != nil {
					t.Fatalf("MaxIdle=0 下第 %d 次查询失败: %v", i+1, err)
				}
				sess = append(sess, s)
			}
			distinct := map[poolSess]bool{}
			for _, s := range sess {
				distinct[s] = true
			}
			assertEq(t, "MaxIdle=0 时 5 次查询用到的物理连接数", len(distinct), 5)
			if n := poolDistinctPIDs(sess); n < len(distinct) {
				observe(t, "5 条不同的连接只用到 %d 个不同的 pid：连接关闭后线程 ID 被新连接复用（CONNECTION_ID() 同理，不能单独当连接身份）", n)
			}

			// 客户端已经发过 COM_QUIT，服务端会话应随之结束
			checker := poolOpen(t, proto, 1, 1)
			lingering, err := poolWaitGone(t, checker, sess, 3*time.Second)
			if err != nil {
				observe(t, "pg_stat_activity 不可查，跳过服务端会话检查: %v", err)
				return
			}
			if len(lingering) > 0 {
				diff(t, "客户端关闭连接（COM_QUIT）3 秒后，服务端仍有 %d 个会话存活: %v", len(lingering), lingering)
			} else {
				observe(t, "5 条连接关闭后服务端会话全部结束")
			}
		})
	}
}

func TestPool_MaxOpen(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			const limit, workers = 3, 10
			db := poolOpen(t, proto, limit, limit)
			poolIDInit(db)

			var mu sync.Mutex
			pids := map[poolSess]int{}
			var wg sync.WaitGroup
			errs := make(chan error, workers)
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					ctx, cancel := txCtx(20 * time.Second)
					defer cancel()
					conn, err := db.Conn(ctx)
					if err != nil {
						errs <- err
						return
					}
					defer conn.Close()
					s, err := poolSessID(conn)
					if err != nil {
						errs <- err
						return
					}
					mu.Lock()
					pids[s]++
					mu.Unlock()
					time.Sleep(300 * time.Millisecond) // 占着连接不放，逼后来者排队
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				diff(t, "并发获取连接失败: %v", err)
			}
			if len(pids) > limit {
				diff(t, "MaxOpenConns=%d 但服务端看到 %d 条不同连接: %v", limit, len(pids), pids)
			} else {
				observe(t, "%d 个协程争抢 MaxOpen=%d 的池，实际用了 %d 条物理连接", workers, limit, len(pids))
			}
			st := db.Stats()
			assertEq(t, "Stats.MaxOpenConnections", st.MaxOpenConnections, limit)
			if st.WaitCount == 0 {
				diff(t, "%d 个协程争抢 %d 条连接，Stats.WaitCount 却为 0", workers, limit)
			} else {
				observe(t, "WaitCount=%d WaitDuration=%v", st.WaitCount, st.WaitDuration)
			}

			// 池满时带超时的等待应返回 context.DeadlineExceeded，释放后立即恢复
			ctx, cancel := txCtx(20 * time.Second)
			defer cancel()
			holders := make([]*sql.Conn, 0, limit)
			for i := 0; i < limit; i++ {
				c, err := db.Conn(ctx)
				if err != nil {
					t.Fatalf("占满连接池时第 %d 条 Conn 失败: %v", i+1, err)
				}
				holders = append(holders, c)
			}
			wctx, wcancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			var one int
			err := db.QueryRowContext(wctx, "SELECT 1").Scan(&one)
			wcancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				diff(t, "池满时等待超时应返回 context.DeadlineExceeded，实际: %v", err)
			}
			for _, c := range holders {
				c.Close()
			}
			if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
				diff(t, "释放连接后池仍不可用: %v", err)
			}
		})
	}
}

func TestPool_Lifetime(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := poolOpen(t, proto, 1, 1)
			poolIDInit(db)
			checker := poolOpen(t, proto, 1, 1)

			// —— ConnMaxLifetime：到期后取连接时被换掉 ——
			db.SetConnMaxLifetime(300 * time.Millisecond)
			p1, err := poolSessID(db)
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			p1b, err := poolSessID(db)
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			assertEq(t, "寿命内连续两次查询复用同一连接", p1b, p1)

			time.Sleep(500 * time.Millisecond)
			p2, err := poolSessID(db)
			if err != nil {
				diff(t, "连接到期后重新建连失败: %v", err)
				return
			}
			if p2 == p1 {
				diff(t, "ConnMaxLifetime=300ms，500ms 后仍在用同一连接 %v", p1)
			} else {
				observe(t, "ConnMaxLifetime 到期后换了新连接: %v → %v", p1, p2)
			}
			if st := db.Stats(); st.MaxLifetimeClosed < 1 {
				diff(t, "Stats.MaxLifetimeClosed=%d，期望 ≥ 1", st.MaxLifetimeClosed)
			}
			if lingering, err := poolWaitGone(t, checker, []poolSess{p1}, 2*time.Second); err != nil {
				observe(t, "pg_stat_activity 不可查: %v", err)
			} else if len(lingering) > 0 {
				diff(t, "到期连接 %v 已被客户端关闭，2 秒后服务端会话仍存活", p1)
			}

			// —— ConnMaxIdleTime：空闲超时后被清理协程关闭 ——
			db.SetConnMaxLifetime(0)
			db.SetConnMaxIdleTime(300 * time.Millisecond)
			p3, err := poolSessID(db)
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			time.Sleep(1500 * time.Millisecond) // database/sql 的清理协程最短 1 秒跑一次
			p4, err := poolSessID(db)
			if err != nil {
				diff(t, "空闲连接被清理后重新建连失败: %v", err)
				return
			}
			if p4 == p3 {
				diff(t, "ConnMaxIdleTime=300ms，空闲 1.5s 后仍在用同一连接 %v", p3)
			} else {
				observe(t, "ConnMaxIdleTime 到期后换了新连接: %v → %v", p3, p4)
			}
			if st := db.Stats(); st.MaxIdleTimeClosed < 1 {
				diff(t, "Stats.MaxIdleTimeClosed=%d，期望 ≥ 1", st.MaxIdleTimeClosed)
			}
			if lingering, err := poolWaitGone(t, checker, []poolSess{p3}, 2*time.Second); err != nil {
				observe(t, "pg_stat_activity 不可查: %v", err)
			} else if len(lingering) > 0 {
				diff(t, "空闲超时连接 %v 已被客户端关闭，2 秒后服务端会话仍存活", p3)
			}
		})
	}
}

// ------------------------------------------------------------
// 并发混合操作
// ------------------------------------------------------------

func TestPool_Concurrent(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := poolOpen(t, proto, 8, 8)
			const rowsN = 100
			setupPoolTable(t, db, rowsN)
			const workers, perWorker = 32, 30

			shared := mustPrepare(t, db, "SELECT v FROM "+poolTable+" WHERE id = ?")

			var wg sync.WaitGroup
			errs := make(chan error, workers)
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					for i := 0; i < perWorker; i++ {
						id := (w*perWorker+i)%rowsN + 1
						ctx, cancel := txCtx(20 * time.Second)
						var err error
						switch i % 3 {
						case 0: // 带参点查（binary 走 EXECUTE，text 走拼接）
							var got int64
							err = db.QueryRowContext(ctx, "SELECT id FROM "+poolTable+" WHERE id = ?", id).Scan(&got)
							if err == nil && got != int64(id) {
								err = fmt.Errorf("点查 id=%d 读回 %d", id, got)
							}
						case 1: // 多协程共用的预处理语句
							var v int64
							err = shared.QueryRowContext(ctx, id).Scan(&v)
							if err == nil && v < int64(id) {
								err = fmt.Errorf("id=%d 读回 v=%d 小于初值", id, v)
							}
						default: // 带参 UPDATE
							_, err = db.ExecContext(ctx, "UPDATE "+poolTable+" SET v = v + 1 WHERE id = ?", id)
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
				if fails <= 5 {
					observe(t, "并发操作失败: %v", err)
				}
			}
			if fails > 0 {
				diff(t, "%d/%d 个协程在并发混合操作中失败", fails, workers)
			}

			var sum int64
			if err := db.QueryRow("SELECT SUM(v) FROM " + poolTable).Scan(&sum); err != nil {
				diff(t, "SUM(v) 失败: %v", err)
				return
			}
			base := int64(rowsN * (rowsN + 1) / 2)
			updates := int64(workers * (perWorker / 3)) // i%3==2 的次数
			assertEq(t, "并发 UPDATE 之后 SUM(v)", sum, base+updates)
			st := db.Stats()
			observe(t, "并发结束后 Stats: Open=%d Idle=%d WaitCount=%d", st.OpenConnections, st.Idle, st.WaitCount)
		})
	}
}

// ------------------------------------------------------------
// 服务端主动断开 / 客户端取消慢查询
// ------------------------------------------------------------

// 服务端 pg_terminate_backend 杀掉池里的连接后，驱动的存活检查应发现并透明重建
func TestPool_ServerKill(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := poolOpen(t, proto, 1, 1)
			poolIDInit(db)
			killer := poolOpen(t, proto, 1, 1)
			if poolIDCol == "sessionid" {
				observe(t, "服务端为线程池模式，pg_terminate_backend 按线程终止会误伤其他会话，本用例跳过")
				return
			}

			victim, err := poolSessID(db)
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}
			var ok sql.NullString
			if err := killer.QueryRow(fmt.Sprintf("SELECT pg_terminate_backend(%d)", victim.PID)).Scan(&ok); err != nil {
				observe(t, "pg_terminate_backend 不可用（可能需要更高权限）: %v；本用例无法继续", err)
				return
			}
			observe(t, "pg_terminate_backend(%d) 返回 %q，被终止会话 %v", victim.PID, ok.String, victim)
			time.Sleep(300 * time.Millisecond)

			var outcomes []string
			var last poolSess
			gotAny := false
			for i := 1; i <= 3; i++ {
				s, err := poolSessID(db)
				if err != nil {
					outcomes = append(outcomes, fmt.Sprintf("第%d次: 失败 %v", i, err))
					continue
				}
				outcomes = append(outcomes, fmt.Sprintf("第%d次: 成功 %v", i, s))
				last, gotAny = s, true
			}
			observe(t, "服务端终止会话后连续 3 次查询: %s", strings.Join(outcomes, "; "))
			switch {
			case !gotAny:
				diff(t, "服务端终止会话后连接池 3 次查询全部失败，未能重建连接")
			case last == victim:
				diff(t, "被终止的会话 %v 居然还在服务查询", victim)
			case last.PID == victim.PID:
				observe(t, "驱动已透明重建连接；新会话 %v 复用了被终止会话的 pid（启动时间不同，是另一个会话）", last)
			default:
				observe(t, "驱动已透明重建连接，新会话 %v", last)
			}
		})
	}
}

// MySQL 协议没有"取消查询"命令：ctx 超时后驱动只能关闭 TCP 连接。
// 验证：客户端及时返回、池立即可用；再看服务端那条会话什么时候结束。
func TestPool_QueryCancel(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := poolOpen(t, proto, 1, 1)
			poolIDInit(db)
			sleep := poolSleepExpr(t, db)
			if sleep == "" {
				observe(t, "SLEEP()/pg_sleep() 均不可用，跳过")
				return
			}
			observe(t, "使用休眠函数: %s", fmt.Sprintf(sleep, 3))
			sess, err := poolSessID(db)
			if err != nil {
				t.Fatalf("查询失败: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			start := time.Now()
			var r sql.NullString
			err = db.QueryRowContext(ctx, "SELECT "+fmt.Sprintf(sleep, 3)).Scan(&r)
			elapsed := time.Since(start)
			cancel()
			switch {
			case err == nil:
				diff(t, "500ms 超时的 ctx 下 3 秒慢查询居然成功返回（耗时 %v）", elapsed)
			case elapsed > 2*time.Second:
				diff(t, "ctx 超时后驱动未及时中断，%v 才返回: %v", elapsed, err)
			default:
				observe(t, "慢查询在 %v 后被 ctx 中断: %v", elapsed, err)
			}

			var one int
			if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
				diff(t, "慢查询被取消后连接池不可用: %v", err)
			}

			checker := poolOpen(t, proto, 1, 1)
			time.Sleep(300 * time.Millisecond)
			alive, state, serr := poolSessionState(checker, sess)
			switch {
			case serr != nil:
				observe(t, "pg_stat_activity 不可查: %v", serr)
				return
			case alive:
				observe(t, "客户端关闭连接 0.3s 后，服务端会话 %v 仍在（state=%q）：服务端要等 SLEEP 跑完才会发现连接已断", sess, state)
			default:
				observe(t, "客户端关闭连接 0.3s 后，服务端会话 %v 已结束", sess)
			}
			// SLEEP(3) 跑完之后服务端向已关闭的连接写结果失败，会话必须退出
			if lingering, err := poolWaitGone(t, checker, []poolSess{sess}, 4*time.Second); err != nil {
				observe(t, "pg_stat_activity 不可查: %v", err)
			} else if len(lingering) > 0 {
				diff(t, "慢查询早已结束，服务端会话 %v 仍未退出，疑似会话泄漏", sess)
			} else {
				observe(t, "SLEEP 结束后服务端会话 %v 已退出", sess)
			}
		})
	}
}

// ------------------------------------------------------------
// 会话状态随连接复用而保留
// ------------------------------------------------------------

func TestPool_SessionState(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			db := poolOpen(t, proto, 1, 1)

			// 用户变量
			userVarOK := false
			if _, err := db.Exec("SET @pool_v = 42"); err != nil {
				observe(t, "用户变量 SET @v 不可用: %v", err)
			} else {
				var v sql.NullString
				if err := db.QueryRow("SELECT @pool_v").Scan(&v); err != nil {
					diff(t, "SET @pool_v 成功但 SELECT @pool_v 失败: %v", err)
				} else {
					userVarOK = true
					assertEq(t, "同一连接复用时用户变量保留", v.String, "42")
				}
			}

			// 会话变量
			if _, err := db.Exec("SET SESSION time_zone = '+08:00'"); err != nil {
				observe(t, "SET SESSION time_zone 不可用: %v", err)
			} else {
				var tz sql.NullString
				if err := db.QueryRow("SELECT @@session.time_zone").Scan(&tz); err != nil {
					observe(t, "SET SESSION time_zone 成功，但读 @@session.time_zone 失败: %v", err)
				} else {
					observe(t, "SET SESSION time_zone 后读回 %q（MySQL 为 \"+08:00\"）", tz.String)
				}
			}

			// 临时表
			if _, err := db.Exec("CREATE TEMPORARY TABLE t_pool_tmp (id INT)"); err != nil {
				observe(t, "临时表不可用: %v", err)
			} else {
				if _, err := db.Exec("INSERT INTO t_pool_tmp VALUES (1), (2)"); err != nil {
					diff(t, "临时表写入失败: %v", err)
				} else {
					var c int64
					if err := db.QueryRow("SELECT COUNT(*) FROM t_pool_tmp").Scan(&c); err != nil {
						diff(t, "同一连接上临时表不可见: %v", err)
					} else {
						assertEq(t, "同一连接复用时临时表保留", c, int64(2))
					}
				}
				_, _ = db.Exec("DROP TABLE IF EXISTS t_pool_tmp")
			}

			// 换一条新连接后状态应消失（MySQL 亦然）——文档里要提醒"连接池不重置会话状态，别依赖它"
			if userVarOK {
				db.SetMaxIdleConns(0) // 立刻关掉空闲连接，下一条查询必定新建
				var v sql.NullString
				err := db.QueryRow("SELECT @pool_v").Scan(&v)
				observe(t, "新连接上读 @pool_v: valid=%v value=%q err=%v（MySQL: NULL）", v.Valid, v.String, err)
			}
		})
	}
}

// ------------------------------------------------------------
// 建连风暴：频繁握手 + COM_QUIT
// ------------------------------------------------------------

func TestPool_ConnectStorm(t *testing.T) {
	for _, proto := range AllProtos {
		proto := proto
		t.Run(proto, func(t *testing.T) {
			checker := poolOpen(t, proto, 1, 1)
			poolIDInit(checker)
			before, berr := poolSessionCount(checker)

			// 顺序：建连 → 握手认证 → COM_PING → COM_QUIT，50 次
			const seq = 50
			start := time.Now()
			fails := 0
			for i := 0; i < seq; i++ {
				d, err := sql.Open("mysql", cfg.DSN(proto))
				if err != nil {
					t.Fatalf("sql.Open 失败: %v", err)
				}
				if err := d.Ping(); err != nil {
					fails++
					if fails <= 3 {
						observe(t, "第 %d 次建连失败: %v", i+1, err)
					}
				}
				d.Close()
			}
			per := time.Since(start) / seq
			if fails > 0 {
				diff(t, "顺序建连/断连 %d 次中 %d 次失败", seq, fails)
			} else {
				observe(t, "顺序建连→握手→COM_QUIT %d 次全部成功，平均 %v/次", seq, per)
			}

			// 并发：16 协程各 5 次
			const par, each = 16, 5
			var wg sync.WaitGroup
			errs := make(chan error, par*each)
			for g := 0; g < par; g++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := 0; i < each; i++ {
						d, err := sql.Open("mysql", cfg.DSN(proto))
						if err != nil {
							errs <- err
							return
						}
						ctx, cancel := txCtx(15 * time.Second)
						err = d.PingContext(ctx)
						cancel()
						d.Close()
						if err != nil {
							errs <- err
						}
					}
				}()
			}
			wg.Wait()
			close(errs)
			n := 0
			for err := range errs {
				n++
				if n <= 3 {
					observe(t, "并发建连失败: %v", err)
				}
			}
			if n > 0 {
				diff(t, "%d 协程并发建连 %d 次中 %d 次失败", par, par*each, n)
			} else {
				observe(t, "%d 协程并发建连 %d 次全部成功", par, par*each)
			}

			// 会话泄漏检查
			time.Sleep(500 * time.Millisecond)
			after, aerr := poolSessionCount(checker)
			switch {
			case berr != nil || aerr != nil:
				observe(t, "pg_stat_activity 不可查，跳过泄漏检查: before=%v after=%v", berr, aerr)
			case after > before+2:
				diff(t, "建连风暴后服务端会话数从 %d 涨到 %d，疑似会话泄漏", before, after)
			default:
				observe(t, "服务端会话数: 风暴前 %d，风暴后 %d", before, after)
			}
		})
	}
}
