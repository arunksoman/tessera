//go:build integration

package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/arunksoman/tessera/tile"
	"github.com/arunksoman/tessera/tile/tiletest"
)

func TestMain(m *testing.M) {
	tiletest.ServeIfChild(Tile{})
	os.Exit(m.Run())
}

// TestConformanceOutOfProcess runs the same suite with the tile behind the plugin protocol.
func TestConformanceOutOfProcess(t *testing.T) {
	tl := tiletest.OutOfProcess(t)
	for name, port := range map[string]string{"mysql84": "53384", "mariadb114": "53114"} {
		t.Run(name, func(t *testing.T) { tiletest.Run(t, harnessFor(tl, port)) })
	}
}

func TestConformance(t *testing.T) {
	servers := map[string]string{"mysql84": "53384", "mariadb114": "53114"}
	if os.Getenv("TESSERA_TEST_MATRIX") != "" {
		servers["mysql80"] = "53380"
		servers["mariadb1011"] = "53111"
	}
	for name, port := range servers {
		t.Run(name, func(t *testing.T) { tiletest.Run(t, harness(port)) })
	}
}

// MySQL generates a self-signed certificate at first boot, which makes the modes observable.
func TestTLSModesAgainstSelfSignedServer(t *testing.T) {
	env := tile.Env{Secret: func(context.Context, string) ([]byte, error) { return []byte("tessera_dev"), nil }}
	for mode, wantOK := range map[string]bool{
		"DISABLED": true, "PREFERRED": true, "REQUIRED": true, "VERIFY_CA": false, "VERIFY_IDENTITY": false,
	} {
		t.Run(mode, func(t *testing.T) {
			c, err := Tile{}.Open(context.Background(), tile.ConnConfig{Values: map[string]string{
				"host": "127.0.0.1", "port": "53384", "user": "tessera", "database": "tessera_test", "tlsmode": mode,
			}}, env)
			if (err == nil) != wantOK {
				t.Fatalf("err = %v, want ok = %v", err, wantOK)
			}
			if err != nil {
				return
			}
			defer c.Close()
			s, err := c.Session(context.Background(), tile.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			st, err := s.Execute(context.Background(), tile.Request{Text: "SHOW SESSION STATUS LIKE 'Ssl_cipher'"})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var cipher string
			for {
				f, err := st.Next(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if f.Batch != nil {
					cipher = string(f.Batch.Cells[1].Raw)
				}
				if f.Done != nil {
					break
				}
			}
			if (cipher != "") != (mode != "DISABLED") {
				t.Fatalf("mode %s gave cipher %q", mode, cipher)
			}
		})
	}
}

// BenchmarkSession is what a browse page costs besides its query: a read-only session of its own.
func BenchmarkSession(b *testing.B) {
	for name, port := range map[string]string{"mysql84": "53384", "mariadb114": "53114"} {
		for _, mode := range []string{"DISABLED", "REQUIRED"} {
			if name == "mariadb114" && mode == "REQUIRED" {
				continue // no certificate
			}
			b.Run(name+"/"+mode, func(b *testing.B) {
				env := tile.Env{Secret: func(context.Context, string) ([]byte, error) { return []byte("tessera_dev"), nil }}
				c, err := Tile{}.Open(context.Background(), tile.ConnConfig{Values: map[string]string{
					"host": "127.0.0.1", "port": port, "user": "tessera", "database": "tessera_test", "tlsmode": mode,
				}}, env)
				if err != nil {
					b.Fatal(err)
				}
				defer c.Close()
				for b.Loop() {
					s, err := c.Session(context.Background(), tile.SessionOptions{ReadOnly: true})
					if err != nil {
						b.Fatal(err)
					}
					s.Close()
				}
			})
		}
	}
}

func harness(port string) tiletest.Harness { return harnessFor(Tile{}, port) }

func harnessFor(tl tile.Tile, port string) tiletest.Harness {
	return tiletest.Harness{
		BytesType: "varbinary(16)",
		// The default collations of MySQL and MariaDB ignore case and accents, and MariaDB's
		// ignore trailing spaces too.
		NoCaseType:    func(*testing.T, tile.Session) string { return "varchar(20)" },
		GeneratedType: "INT GENERATED ALWAYS AS (a * 2) VIRTUAL",
		Open: func(t *testing.T) tile.Conn {
			t.Helper()
			env := tile.Env{Secret: func(context.Context, string) ([]byte, error) { return []byte("tessera_dev"), nil }}
			c, err := tl.Open(context.Background(), tile.ConnConfig{Values: map[string]string{
				"host": "127.0.0.1", "port": port, "user": "tessera", "database": "tessera_test", "tlsmode": "DISABLED",
			}}, env)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Close() })
			return c
		},
		Schema:    tile.ObjectRef{}.Child("schema", "tessera_test"),
		ArgMark:   "?",
		LargeType: "longtext",
		ManyRowsSQL: func(n int) string {
			return fmt.Sprintf(`WITH RECURSIVE d(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM d WHERE n<9),
				g AS (SELECT a.n + b.n*10 + c.n*100 + e.n*1000 + f.n*10000 + h.n*100000 AS n FROM d a, d b, d c, d e, d f, d h)
				SELECT n, MD5(n) FROM g LIMIT %d`, n)
		},
		SleepSQL: `SELECT SLEEP(30)`,
		RunningSQL: func(marker string) string {
			return fmt.Sprintf(`SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE INFO LIKE '%s%%' AND ID <> CONNECTION_ID()`, marker)
		},
		State: []tiletest.StateCheck{
			{Name: "sql_mode", Set: `SET sql_mode = 'ANSI_QUOTES'`, Probe: `SELECT @@sql_mode`},
			{Name: "foreign keys", Set: `SET FOREIGN_KEY_CHECKS = 0`, Probe: `SELECT @@foreign_key_checks`},
			{Name: "autocommit", Set: `SET autocommit = 0`, Probe: `SELECT @@autocommit`},
			{Name: "database", Set: `USE information_schema`, Probe: `SELECT DATABASE()`},
			{Name: "user variable", Set: `SET @tt_state = 7`, Probe: `SELECT @tt_state`},
			{Name: "temporary table", Set: `CREATE TEMPORARY TABLE tt_state AS SELECT 1 AS n`, Probe: `SELECT n FROM tt_state`},
			{Name: "lock", Set: `DO GET_LOCK('tt_state', 0)`, Probe: `SELECT IS_USED_LOCK('tt_state') IS NOT NULL`},
		},
		Begin: []string{"BEGIN", "START TRANSACTION READ ONLY", "START TRANSACTION WITH CONSISTENT SNAPSHOT"},
		// A deadlock, which the transaction that changed fewer rows loses.
		LoseTx: func(t *testing.T, c tile.Conn, s tile.Session) {
			other, err := c.Session(context.Background(), tile.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			exec(t, s, `DROP TABLE IF EXISTS tt_tx`)
			exec(t, s, `CREATE TABLE tt_tx (id int PRIMARY KEY, n int)`)
			t.Cleanup(func() { exec(t, s, `DROP TABLE tt_tx`) })
			exec(t, s, `INSERT INTO tt_tx VALUES (1, 0), (2, 0)`)
			exec(t, s, "BEGIN")
			exec(t, other, "BEGIN")
			exec(t, s, `UPDATE tt_tx SET n = 1 WHERE id = 1`)
			exec(t, other, `INSERT INTO tt_tx WITH RECURSIVE g(n) AS (SELECT 100 UNION ALL SELECT n + 1 FROM g WHERE n < 600) SELECT n, 0 FROM g`)
			exec(t, other, `UPDATE tt_tx SET n = 2 WHERE id = 2`)
			waiting := make(chan error, 1)
			go func() { waiting <- execErr(other, `UPDATE tt_tx SET n = 2 WHERE id = 1`) }()
			time.Sleep(300 * time.Millisecond)
			if execErr(s, `UPDATE tt_tx SET n = 1 WHERE id = 2`) == nil {
				t.Fatal("no deadlock")
			}
			if err := <-waiting; err != nil {
				t.Fatal(err)
			}
			exec(t, other, "ROLLBACK")
		},
		Design: &tiletest.Design{
			IntType:       "int",
			TriggerAction: "SET NEW.name = UPPER(NEW.name)",
			Create: func(t *testing.T, s tile.Session) {
				drop := func() { exec(t, s, "DROP TABLE IF EXISTS tt_design, tt_design_renamed, tt_design_ref") }
				drop()
				exec(t, s, "CREATE TABLE tt_design_ref (id int PRIMARY KEY)")
				exec(t, s, "CREATE TABLE tt_design (id int PRIMARY KEY, name varchar(50))")
				t.Cleanup(drop)
			},
		},
		CreateRoutine: func(t *testing.T, s tile.Session) {
			exec(t, s, `DROP FUNCTION IF EXISTS tt_add`)
			exec(t, s, `CREATE FUNCTION tt_add(a INT, b INT) RETURNS INT DETERMINISTIC RETURN a + b`)
			t.Cleanup(func() { exec(t, s, `DROP FUNCTION IF EXISTS tt_add`) })
		},
		HostileTable: func(t *testing.T, s tile.Session) string {
			name := "we\"ird`; DROP TABLE orders;--'x"
			quoted := "`we\"ird``; DROP TABLE orders;--'x`"
			exec(t, s, `CREATE TABLE `+quoted+` (id int)`)
			t.Cleanup(func() { exec(t, s, `DROP TABLE IF EXISTS `+quoted) })
			return name
		},
	}
}

func exec(t *testing.T, s tile.Session, text string) {
	t.Helper()
	if err := execErr(s, text); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
}

func execErr(s tile.Session, text string) error {
	ctx := context.Background()
	st, err := s.Execute(ctx, tile.Request{Text: text})
	if err != nil {
		return err
	}
	defer st.Close()
	for {
		f, err := st.Next(ctx)
		if err != nil || f.Done != nil {
			return err
		}
	}
}

// Work goes on after the server drops a connection idle in the pool. Sessions never return their
// connection to the pool, so the conformance case cannot reach one; tree reads and sessions do.
func TestDroppedIdleConnection(t *testing.T) {
	servers := map[string]string{"mysql84": "53384", "mariadb114": "53114"}
	if os.Getenv("TESSERA_TEST_MATRIX") != "" {
		servers["mysql80"] = "53380"
		servers["mariadb1011"] = "53111"
	}
	for name, port := range servers {
		t.Run(name, func(t *testing.T) {
			c := harness(port).Open(t).(*conn)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			uses := map[string]func() error{
				"session": func() error {
					s, err := c.Session(ctx, tile.SessionOptions{})
					if err == nil {
						s.Close()
					}
					return err
				},
				"tree": func() error {
					_, _, err := c.Tree().Children(ctx, tile.ObjectRef{}, tile.Page{})
					return err
				},
				"ping": func() error { return c.Ping(ctx) },
			}
			for use, run := range uses {
				killer, err := c.db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				victim, err := c.db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var id int64
				if err := victim.QueryRowContext(ctx, `SELECT CONNECTION_ID()`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				victim.Close() // back to the pool, idle
				if _, err := killer.ExecContext(ctx, fmt.Sprintf(`KILL %d`, id)); err != nil {
					t.Fatal(err)
				}
				waitGone(ctx, t, killer, id)
				if err := run(); err != nil {
					t.Errorf("%s after the server dropped an idle connection: %v", use, err)
				}
				killer.Close()
			}
		})
	}
}

// waitGone waits until the server has ended connection id: KILL returns before it has.
func waitGone(ctx context.Context, t *testing.T, sc *sql.Conn, id int64) {
	t.Helper()
	for {
		var n int
		if err := sc.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.PROCESSLIST WHERE ID = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("connection not ended")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
