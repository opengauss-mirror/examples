package gausstest

import (
	"context"
	"fmt"
	"testing"
)

// TestRegressionTimeBinary asserts the A-7 fix instead of logging known failures.
// Run against a server containing PR #2656.
func TestRegressionTimeBinary(t *testing.T) {
	db := openIsolatedDB(t, cfg.DSN(ProtoBinary))
	mustExec(t, db, "DROP TABLE IF EXISTS pr_regression_time")
	mustExec(t, db, "CREATE TABLE pr_regression_time(id INT PRIMARY KEY, v TIME(6))")
	t.Cleanup(func() { db.Exec("DROP TABLE IF EXISTS pr_regression_time") })
	values := []string{
		"00:00:00.000000", "00:00:00.000001", "-00:00:00.000001",
		"12:34:56.123456", "-12:34:56.123456",
		"23:59:59.999999", "24:00:00.000000", "-24:00:00.000000",
		"24:00:00.000001", "25:01:02.123456", "-25:01:02.123456",
		"255:59:59.999999", "256:00:00.000000",
		"838:59:59.000000", "-838:59:59.000000",
	}
	stmt, err := db.Prepare("SELECT v FROM pr_regression_time WHERE id=?")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	for id, want := range values {
		t.Run(want, func(t *testing.T) {
			// Literal INSERT isolates result encoding from parameter input issues.
			mustExec(t, db, fmt.Sprintf("INSERT INTO pr_regression_time VALUES (%d,'%s')", id, want))
			var got string
			if err := stmt.QueryRow(id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("TIME bytes: got %q, want %q", got, want)
			}
		})
	}
}

// TestRegressionExecuteErrorEnumSet checks A-1 recovery on one physical
// connection, including use_parame-dependent numeric ENUM/SET assignments.
// Run against a server containing PR #2657.
func TestRegressionExecuteErrorEnumSet(t *testing.T) {
	db := openIsolatedDB(t, cfg.DSN(ProtoBinary))
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec("DROP TABLE IF EXISTS pr_regression_enum_set")
	exec("CREATE TABLE pr_regression_enum_set(id INT PRIMARY KEY, e ENUM('a','b'), s SET('a','b'))")
	defer conn.ExecContext(ctx, "DROP TABLE IF EXISTS pr_regression_enum_set")
	exec("INSERT INTO pr_regression_enum_set VALUES (0,2,3)")
	for id := 1; id <= 3; id++ {
		if _, err := conn.ExecContext(ctx, "INSERT INTO pr_regression_enum_set(id) VALUES (?)", 0); err == nil {
			t.Fatal("expected duplicate primary key error during execution")
		}
		// Do not execute a successful prepared statement before this text INSERT:
		// that would reset the state and conceal the regression.
		exec(fmt.Sprintf("INSERT INTO pr_regression_enum_set VALUES (%d,2,3)", id))
		var enum, set string
		if err := conn.QueryRowContext(ctx, fmt.Sprintf("SELECT e,s FROM pr_regression_enum_set WHERE id=%d", id)).Scan(&enum, &set); err != nil {
			t.Fatal(err)
		}
		if enum != "b" || set != "a,b" {
			t.Fatalf("after execution error: ENUM=%q SET=%q, want b and a,b", enum, set)
		}
	}
}
