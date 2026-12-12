//go:build integration

package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/ioformat"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tiles/mysql"
	"github.com/arunksoman/tessera/internal/tiles/postgres"
	"github.com/arunksoman/tessera/tile"
)

// These run the engine against the compose servers, through the same calls every front-end
// makes. They took over from the end-to-end tests of the removed tess query.

var servers = []struct{ name, tile, port, tlsMode, sleep string }{
	{"postgres", "postgres", "55418", "disable", "SELECT pg_sleep(30)"},
	{"mysql", "mysql", "53384", "DISABLED", "SELECT SLEEP(30)"},
	{"mariadb", "mysql", "53114", "DISABLED", "SELECT SLEEP(30)"},
}

type fixture struct {
	e     *engine.Engine
	st    *store.Store
	sleep string
	isPG  bool
}

// open connects to the dev profile for the rest of the test.
func (f *fixture) open(t *testing.T) *engine.Conn {
	t.Helper()
	c, err := f.e.Open(context.Background(), "dev")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func eachIn(t *testing.T, database string, edit func(*store.Profile), password string, f func(t *testing.T, fx *fixture)) {
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			vault, err := secrets.OpenVault(dir, make([]byte, secrets.KeySize))
			if err != nil {
				t.Fatal(err)
			}
			e := engine.New(st, vault, "tester", postgres.Tile{}, mysql.Tile{})
			p := store.Profile{Name: "dev", Tile: s.tile, Values: map[string]string{
				"host": "127.0.0.1", "port": s.port, "user": "tessera", "database": database, "tlsmode": s.tlsMode,
			}}
			if s.tile == "postgres" {
				delete(p.Values, "tlsmode")
				p.Values["sslmode"] = s.tlsMode
			}
			if edit != nil {
				edit(&p)
			}
			if err := e.SaveProfile(p, store.SaveOptions{}, map[string][]byte{"password": []byte(password)}); err != nil {
				t.Fatal(err)
			}
			f(t, &fixture{e: e, st: st, sleep: s.sleep, isPG: s.tile == "postgres"})
		})
	}
}

func each(t *testing.T, f func(t *testing.T, fx *fixture)) {
	eachIn(t, "tessera_test", nil, "tessera_dev", f)
}

var yes = func(engine.Prompt) bool { return true }

// csvOf runs text and returns every statement's rows as CSV, one block after another.
func csvOf(t *testing.T, c *engine.Conn, text string, confirm engine.Confirm) (string, error) {
	t.Helper()
	var b strings.Builder
	var w ioformat.Writer
	err := c.Run(context.Background(), text, engine.RunOptions{Confirm: confirm}, func(_ int, f tile.Frame) error {
		switch {
		case f.Schema != nil:
			w = ioformat.NewCSV(&b, true)
			return w.Begin(f.Schema.Fields)
		case f.Batch != nil && w != nil:
			cols := len(f.Batch.Cells) / max(f.Batch.Rows, 1)
			for r := range f.Batch.Rows {
				if err := w.Row(f.Batch.Cells[r*cols : (r+1)*cols]); err != nil {
					return err
				}
			}
		case f.Done != nil && w != nil:
			err := w.End()
			w = nil
			return err
		}
		return nil
	})
	return strings.ReplaceAll(b.String(), "\r\n", "\n"), err
}

func TestServerLosslessValuesAndJSON(t *testing.T) {
	each(t, func(t *testing.T, fx *fixture) {
		c := fx.open(t)
		got, err := csvOf(t, c, "SELECT email, name FROM customers ORDER BY id", nil)
		if err != nil || !strings.HasPrefix(got, "email,name\nada@example.com,") {
			t.Fatalf("%v %q", err, got)
		}
		var b strings.Builder
		if _, err := ioformat.Copy(ioformat.NewJSON(&b), func(sink func(tile.Frame) error) error {
			return c.Run(context.Background(), "SELECT total FROM orders", engine.RunOptions{}, func(_ int, f tile.Frame) error { return sink(f) })
		}); err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(strings.NewReader(b.String()))
		dec.UseNumber()
		var out []map[string]any
		if err := dec.Decode(&out); err != nil {
			t.Fatalf("%v in %s", err, b.String())
		}
		if out[0]["total"].(json.Number).String() != "12345678901234.5678" {
			t.Fatalf("decimal changed: %v", out[0])
		}
	})
}

// The compose databases also load the Sakila sample database, a realistic schema with
// views, enums, and thousands of rows, for trying tess by hand.
func TestServerSakila(t *testing.T) {
	eachIn(t, "sakila", nil, "tessera_dev", func(t *testing.T, fx *fixture) {
		got, err := csvOf(t, fx.open(t), `SELECT
  (SELECT count(*) FROM film) AS films,
  (SELECT count(*) FROM actor) AS actors,
  (SELECT count(*) FROM rental) AS rentals,
  (SELECT count(*) FROM film_actor fa JOIN actor a ON a.actor_id = fa.actor_id
     WHERE a.first_name = 'PENELOPE' AND a.last_name = 'GUINESS') AS penelope,
  (SELECT count(*) FROM film_list) AS listed`, nil)
		if err != nil {
			t.Fatal(err)
		}
		row := strings.Split(strings.Split(got, "\n")[1], ",")
		if strings.Join(row[:4], ",") != "1000,200,16044,19" || row[4] == "0" {
			t.Fatalf("films,actors,rentals,penelope,listed = %v", row)
		}
	})
}

func TestServerScriptRunsEveryStatement(t *testing.T) {
	each(t, func(t *testing.T, fx *fixture) {
		got, err := csvOf(t, fx.open(t), "SELECT 1 AS a; SELECT 2 AS b;", nil)
		if err != nil || got != "a\n1\nb\n2\n" {
			t.Fatalf("%v %q", err, got)
		}
	})
}

// A procedure body holds semicolons, so MySQL scripts change the terminator with DELIMITER,
// which tess applies itself and never sends.
func TestServerDelimiter(t *testing.T) {
	each(t, func(t *testing.T, fx *fixture) {
		if fx.isPG {
			t.Skip("DELIMITER is a mysql client command")
		}
		got, err := csvOf(t, fx.open(t), `DROP PROCEDURE IF EXISTS engine_delim;
DELIMITER $$
CREATE PROCEDURE engine_delim()
BEGIN
  SELECT 41 AS a;
  SELECT 42 AS b;
END$$
DELIMITER ;
CALL engine_delim();
DROP PROCEDURE engine_delim;
`, yes)
		if err != nil || !strings.Contains(got, "a\n41\n") {
			t.Fatalf("%v %q", err, got)
		}
	})
}

func TestServerSafetyGateAndAudit(t *testing.T) {
	each(t, func(t *testing.T, fx *fixture) {
		c := fx.open(t)
		if _, err := csvOf(t, c, "DROP TABLE IF EXISTS engine_safety; CREATE TABLE engine_safety (id INT)", yes); err != nil {
			t.Fatal(err)
		}
		before, err := fx.st.VerifyAudit()
		if err != nil {
			t.Fatal(err)
		}
		// Nobody answers, so the gate refuses, and nothing in the script runs.
		if _, err := csvOf(t, c, "INSERT INTO engine_safety VALUES (1); DROP TABLE engine_safety", nil); !errors.Is(err, engine.ErrNeedsConfirm) {
			t.Fatalf("got %v", err)
		}
		if got, err := csvOf(t, c, "SELECT COUNT(*) AS n FROM engine_safety", nil); err != nil || got != "n\n0\n" {
			t.Fatalf("the refused script ran in part: %v %q", err, got)
		}
		if _, err := csvOf(t, c, "DROP TABLE engine_safety", func(engine.Prompt) bool { return false }); !errors.Is(err, engine.ErrDeclined) {
			t.Fatalf("got %v", err)
		}
		if _, err := csvOf(t, c, "DROP TABLE engine_safety", yes); err != nil {
			t.Fatal(err)
		}
		if _, err := csvOf(t, c, "SELECT COUNT(*) FROM engine_safety", nil); err == nil {
			t.Fatal("the table should be gone")
		}
		after, err := fx.st.VerifyAudit()
		if err != nil || after != before+1 {
			t.Fatalf("audit has %d entries, want %d: %v", after, before+1, err)
		}
	})
}

func TestServerReadOnlyProfile(t *testing.T) {
	eachIn(t, "tessera_test", func(p *store.Profile) { p.ReadOnly = true }, "tessera_dev", func(t *testing.T, fx *fixture) {
		c := fx.open(t)
		if _, err := csvOf(t, c, "SELECT email FROM customers", nil); err != nil {
			t.Fatal(err)
		}
		// A SELECT that changes state is refused before anything runs, set_config among them,
		// since it would lift the read-only mode the session runs in.
		stmts := []string{
			"DELETE FROM customers WHERE id = 1",
			"SELECT nextval('customers_id_seq')",
			"SELECT set_config('default_transaction_read_only', 'off', false); SHOW default_transaction_read_only",
		}
		if fx.isPG {
			// The same call with its name in Unicode escapes, which only PostgreSQL reads as a name.
			stmts = append(stmts, `SELECT U&"\0073et_config"('default_transaction_read_only', 'off', false); SHOW default_transaction_read_only`)
		}
		for _, stmt := range stmts {
			if got, err := csvOf(t, c, stmt, yes); !errors.Is(err, engine.ErrReadOnly) || got != "" {
				t.Fatalf("%s: %v %q", stmt, err, got)
			}
		}
	})
}

// A deadline stops the statement on the server, not only the wait for it.
func TestServerDeadlineCancels(t *testing.T) {
	each(t, func(t *testing.T, fx *fixture) {
		c := fx.open(t)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := c.Run(ctx, fx.sleep, engine.RunOptions{}, func(int, tile.Frame) error { return nil })
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
			t.Fatalf("%v after %v", err, time.Since(start))
		}
		// The connection is still usable, so the server is not stuck in the sleep.
		if got, err := csvOf(t, c, "SELECT 1 AS one", nil); err != nil || got != "one\n1\n" {
			t.Fatalf("%v %q", err, got)
		}
	})
}

func TestServerWrongPasswordStaysOutOfErrors(t *testing.T) {
	eachIn(t, "tessera_test", nil, "not-the-password", func(t *testing.T, fx *fixture) {
		_, err := fx.e.Open(context.Background(), "dev")
		if err == nil || strings.Contains(err.Error(), "not-the-password") {
			t.Fatalf("%v", err)
		}
	})
}

func TestServerHistoryRedacts(t *testing.T) {
	each(t, func(t *testing.T, fx *fixture) {
		c := fx.open(t)
		// Fails on the server for lack of privileges or syntax, which is fine: it must still be redacted.
		csvOf(t, c, "ALTER USER nobody IDENTIFIED BY 'hunter2'", yes)
		csvOf(t, c, "CREATE ROLE nobody PASSWORD 'hunter2'", yes)
		h, err := fx.st.History("dev", 10)
		if err != nil || len(h) != 2 {
			t.Fatalf("%+v %v", h, err)
		}
		for _, e := range h {
			if strings.Contains(e.Statement+e.Error, "hunter2") || !strings.Contains(e.Statement, "***") {
				t.Fatalf("stored %+v", e)
			}
		}
	})
}

// Servers quote statements in errors. Neither a redacted literal nor a password the statement
// gave in a form redaction cannot read may reach the stored error.
func TestServerStoredErrorsHidePasswords(t *testing.T) {
	each(t, func(t *testing.T, fx *fixture) {
		c := fx.open(t)
		// A syntax error that quotes the password, which is not in a string, so not redacted.
		unparsed := "ALTER USER tessera IDENTIFIED BY hunter2"
		if fx.isPG {
			unparsed = "ALTER ROLE tessera PASSWORD hunter2"
		}
		stmts := []struct {
			sql         string
			redactsText bool // the statement itself is stored without the password
		}{
			// PostgreSQL quotes the value it cannot convert; MySQL and MariaDB only warn.
			{"SELECT CAST('host=h password=''hunter2 x''' AS DECIMAL(5,2))", true},
			{unparsed, false},
		}
		for _, s := range stmts {
			_, err := csvOf(t, c, s.sql, yes)
			if !s.redactsText && (err == nil || !strings.Contains(err.Error(), "hunter2")) {
				t.Fatalf("%q should fail and quote the password to the caller: %v", s.sql, err)
			}
		}
		h, err := fx.st.History("dev", 10)
		if err != nil || len(h) != len(stmts) {
			t.Fatalf("%+v %v", h, err)
		}
		for i, e := range h {
			s := stmts[len(stmts)-1-i]
			if !s.redactsText && e.Error == "" || strings.Contains(e.Error, "hunter2") || s.redactsText && strings.Contains(e.Statement, "hunter2") {
				t.Errorf("stored %+v", e)
			}
		}
	})
}
