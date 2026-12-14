//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arunksoman/tessera/tile"
	"github.com/arunksoman/tessera/tile/tiletest"
)

func TestMain(m *testing.M) {
	// Check every reused connection, so the conformance case that drops one need not wait.
	probeAfter = 0
	tiletest.ServeIfChild(Tile{})
	os.Exit(m.Run())
}

// TestConformanceOutOfProcess runs the same suite with the tile behind the plugin protocol.
func TestConformanceOutOfProcess(t *testing.T) {
	tl := tiletest.OutOfProcess(t)
	for name, port := range map[string]string{"pg18": "55418"} {
		t.Run(name, func(t *testing.T) { tiletest.Run(t, harnessFor(tl, port)) })
	}
}

func TestConformance(t *testing.T) {
	servers := map[string]string{"pg18": "55418"}
	if os.Getenv("TESSERA_TEST_MATRIX") != "" {
		servers["pg14"] = "55414"
	}
	for name, port := range servers {
		t.Run(name, func(t *testing.T) { tiletest.Run(t, harness(port)) })
	}
}

// The first browse after the server drops an idle connection must succeed.
func TestTreeRecoversAfterIdleConnectionTerminates(t *testing.T) {
	c := harness("55418").Open(t).(*conn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Open leaves its successfully tested connection idle in the pool.
	if len(c.idle) != 1 {
		t.Fatalf("expected one idle connection, got %d", len(c.idle))
	}
	stale := c.idle[0].pg
	other, err := pgconn.ConnectConfig(ctx, c.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	results, err := other.Exec(ctx, fmt.Sprintf("SELECT pg_terminate_backend(%d, 5000)", stale.PID())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 ||
		string(results[0].Rows[0][0]) != "t" {
		t.Fatal("server did not confirm termination of the idle connection")
	}

	nodes, _, err := c.Tree().Children(ctx, tile.ObjectRef{}, tile.Page{})
	if err != nil {
		t.Fatalf("browse after termination: %v", err)
	}
	if len(nodes) == 0 || !stale.IsClosed() {
		t.Fatalf("expected browse results and a discarded connection, got %d results and closed=%t",
			len(nodes), stale.IsClosed())
	}
}

// A connection released a moment ago is handed out without a round trip to check it.
func TestRecentConnectionNotProbed(t *testing.T) {
	c := harness("55418").Open(t).(*conn)
	c.probeAfter = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recent := c.idle[0].pg
	terminate(ctx, t, c, recent.PID())
	pg, err := c.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.release(pg)
	if pg != recent {
		t.Fatal("a recently used connection was checked")
	}
}

// A connection that stopped answering without being closed, as one a firewall dropped, is given
// up on after probeWait instead of waiting for TCP.
func TestSilentIdleConnectionReplaced(t *testing.T) {
	var mu sync.Mutex
	var conns []*silentConn
	env := tile.Env{
		Secret: func(context.Context, string) ([]byte, error) { return []byte("tessera_dev"), nil },
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			nc, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			sc := &silentConn{Conn: nc}
			mu.Lock()
			conns = append(conns, sc)
			mu.Unlock()
			return sc, nil
		},
	}
	tc, err := Tile{}.Open(context.Background(), tile.ConnConfig{Values: map[string]string{
		"host": "127.0.0.1", "port": "55418", "user": "tessera", "database": "tessera_test", "sslmode": "disable",
	}}, env)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	mu.Lock()
	conns[0].silent.Store(true)
	mu.Unlock()
	start := time.Now()
	if _, _, err := tc.Tree().Children(context.Background(), tile.ObjectRef{}, tile.Page{}); err != nil {
		t.Fatal(err)
	}
	// The probe's own bound, then the cancel request's grace before the deadline, and slack.
	if d := time.Since(start); d > 4*probeWait {
		t.Fatalf("took %v to give up on a silent connection", d)
	}
}

// silentConn stops delivering in either direction once silent, as a dropped route does.
type silentConn struct {
	net.Conn
	silent atomic.Bool
}

func (c *silentConn) Write(b []byte) (int, error) {
	if c.silent.Load() {
		return len(b), nil
	}
	return c.Conn.Write(b)
}

func terminate(ctx context.Context, t *testing.T, c *conn, pid uint32) {
	t.Helper()
	other, err := pgconn.ConnectConfig(ctx, c.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	if _, err := other.Exec(ctx, fmt.Sprintf("SELECT pg_terminate_backend(%d, 5000)", pid)).ReadAll(); err != nil {
		t.Fatal(err)
	}
}

func harness(port string) tiletest.Harness { return harnessFor(Tile{}, port) }

func harnessFor(tl tile.Tile, port string) tiletest.Harness {
	return tiletest.Harness{
		BytesType: "bytea",
		NoCaseType: func(t *testing.T, s tile.Session) string {
			exec(t, s, `CREATE COLLATION IF NOT EXISTS tt_nocase (provider = icu, locale = 'und-u-ks-level1', deterministic = false)`)
			return "text COLLATE tt_nocase"
		},
		GeneratedType: "INT GENERATED ALWAYS AS (a * 2) STORED",
		Open: func(t *testing.T) tile.Conn {
			t.Helper()
			env := tile.Env{Secret: func(context.Context, string) ([]byte, error) { return []byte("tessera_dev"), nil }}
			c, err := tl.Open(context.Background(), tile.ConnConfig{Values: map[string]string{
				"host": "127.0.0.1", "port": port, "user": "tessera", "database": "tessera_test", "sslmode": "disable",
			}}, env)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Close() })
			return c
		},
		Schema:  tile.ObjectRef{}.Child("schema", "public"),
		ArgMark: "$1",
		ManyRowsSQL: func(n int) string {
			return fmt.Sprintf(`SELECT g, md5(g::text) FROM generate_series(1, %d) g`, n)
		},
		SleepSQL:  `SELECT pg_sleep(30)`,
		ConnIDSQL: `SELECT pg_backend_pid()`,
		KillSQL:   func(id string) string { return `SELECT pg_terminate_backend(` + id + `, 5000)` },
		RunningSQL: func(marker string) string {
			return fmt.Sprintf(`SELECT count(*) FROM pg_stat_activity WHERE state = 'active' AND query LIKE '%s%%' AND pid <> pg_backend_pid()`, marker)
		},
		State: []tiletest.StateCheck{
			{Name: "setting", Set: `SET search_path = pg_catalog`, Probe: `SHOW search_path`},
			{Name: "access mode", Set: `SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY`, Probe: `SHOW default_transaction_read_only`},
			{Name: "temporary table", Set: `CREATE TEMP TABLE tt_state AS SELECT 1 AS n`, Probe: `SELECT n FROM tt_state`},
			{Name: "prepared statement", Set: `PREPARE tt_state AS SELECT 1`, Probe: `SELECT count(*) FROM pg_prepared_statements WHERE name = 'tt_state'`},
			{Name: "lock", Set: `SELECT pg_advisory_lock(424242)`, Probe: `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = 424242`},
			{Name: "role", Set: `SET ROLE pg_read_all_stats`, Probe: `SELECT current_user`},
		},
		Begin: []string{"BEGIN", "BEGIN ISOLATION LEVEL SERIALIZABLE", "START TRANSACTION READ ONLY"},
		LoseTx: func(t *testing.T, c tile.Conn, s tile.Session) {
			exec(t, s, `DROP TABLE IF EXISTS tt_tx`)
			exec(t, s, `CREATE TABLE tt_tx (n int UNIQUE DEFERRABLE INITIALLY DEFERRED)`)
			t.Cleanup(func() { exec(t, s, `DROP TABLE tt_tx`) })
			exec(t, s, "BEGIN")
			exec(t, s, `INSERT INTO tt_tx VALUES (1), (1)`)
			if execErr(s, "COMMIT") == nil {
				t.Fatal("the commit did not fail")
			}
		},
		Design: &tiletest.Design{
			IntType:       "integer",
			TriggerAction: "EXECUTE FUNCTION tt_upper_name()",
			Create: func(t *testing.T, s tile.Session) {
				drop := func() {
					exec(t, s, `DROP TABLE IF EXISTS tt_design, tt_design_renamed, tt_design_ref`)
					exec(t, s, `DROP FUNCTION IF EXISTS tt_upper_name()`)
				}
				drop()
				exec(t, s, `CREATE FUNCTION tt_upper_name() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN NEW.name := upper(NEW.name); RETURN NEW; END'`)
				exec(t, s, `CREATE TABLE tt_design_ref (id integer PRIMARY KEY)`)
				exec(t, s, `CREATE TABLE tt_design (id integer PRIMARY KEY, name varchar(50))`)
				t.Cleanup(drop)
			},
		},
		CreateRoutine: func(t *testing.T, s tile.Session) {
			exec(t, s, `CREATE OR REPLACE FUNCTION tt_add(a int, b int) RETURNS int LANGUAGE sql AS 'SELECT a + b'`)
			t.Cleanup(func() { exec(t, s, `DROP FUNCTION IF EXISTS tt_add(int, int)`) })
		},
		HostileTable: func(t *testing.T, s tile.Session) string {
			name := "we\"ird`; DROP TABLE orders;--'x"
			quoted := `"we""ird` + "`" + `; DROP TABLE orders;--'x"`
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

// A failed transaction can only roll back: PostgreSQL answers COMMIT with the tag ROLLBACK.
func TestCommitOfFailedTransaction(t *testing.T) {
	servers := map[string]string{"pg18": "55418"}
	if os.Getenv("TESSERA_TEST_MATRIX") != "" {
		servers["pg14"] = "55414"
	}
	for name, port := range servers {
		for _, commit := range []string{"COMMIT", "end work", "COMMIT AND CHAIN", "PREPARE TRANSACTION 'tt_tx'"} {
			t.Run(name+"/"+commit, func(t *testing.T) {
				s, err := harness(port).Open(t).Session(context.Background(), tile.SessionOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				exec(t, s, "BEGIN")
				if execErr(s, "SELECT 1 / 0") == nil {
					t.Fatal("want an error")
				}
				if err := execErr(s, commit); !errors.Is(err, errRolledBack) {
					t.Fatalf("%s of a failed transaction: %v", commit, err)
				}
				in, err := s.(tile.TxReporter).InTx(context.Background())
				if err != nil || in != strings.Contains(commit, "CHAIN") {
					t.Fatalf("in transaction = %v, err = %v", in, err)
				}
				exec(t, s, "ROLLBACK")
				exec(t, s, "BEGIN")
				exec(t, s, "ROLLBACK")
				exec(t, s, "BEGIN")
				exec(t, s, "COMMIT")
			})
		}
	}
}
