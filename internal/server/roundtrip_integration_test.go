//go:build integration

package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tiles/mysql"
	"github.com/arunksoman/tessera/internal/tiles/postgres"
)

// TestRoundTripServers runs the export and import round trip on the compose servers.
func TestRoundTripServers(t *testing.T) {
	login := map[string]string{"host": "127.0.0.1", "user": "tessera", "database": "tessera_test"}
	with := func(extra ...string) map[string]string {
		v := map[string]string{}
		for k, s := range login {
			v[k] = s
		}
		for i := 0; i+1 < len(extra); i += 2 {
			v[extra[i]] = extra[i+1]
		}
		return v
	}
	t.Run("postgres", func(t *testing.T) {
		f := tileFixture(t, postgres.Tile{}, store.Profile{Name: "dev", Tile: "postgres", Values: with("port", "55418", "sslmode", "disable")}, "tessera_dev", "")
		// A domain over bytea, and a JSON string, which must stay a string.
		dropDomain := func() {
			f.exec("dev", "rt", "DROP DOMAIN IF EXISTS rt_blob CASCADE", "DROP DOMAIN IF EXISTS rt_blob CASCADE")
		}
		dropDomain()
		t.Cleanup(dropDomain)
		// An identity column refuses values unless an insert overrides it.
		checkRoundTrip(t, f, "public", "CREATE DOMAIN rt_blob AS bytea",
			"CREATE TABLE rt (id int PRIMARY KEY, n int GENERATED ALWAYS AS IDENTITY, b rt_blob, t text, j jsonb, g int GENERATED ALWAYS AS (id * 2) STORED)",
			`INSERT INTO rt (id, b, t, j) VALUES (1, '\x00ff6180', 'x', '"abc"'), (2, NULL, NULL, NULL)`)
	})
	for _, s := range []struct{ name, port string }{{"mysql", "53384"}, {"mariadb", "53114"}} {
		t.Run(s.name, func(t *testing.T) {
			f := tileFixture(t, mysql.Tile{}, store.Profile{Name: "dev", Tile: "mysql", Values: with("port", s.port, "tlsmode", "DISABLED")}, "tessera_dev", "")
			checkRoundTrip(t, f, "tessera_test", "CREATE TABLE rt (id int PRIMARY KEY, b longblob, t text, g int AS (id * 2) VIRTUAL)",
				"INSERT INTO rt (id, b, t) VALUES (1, X'00FF6180', 'x'), (2, NULL, NULL)")
		})
	}
}

// MySQL keeps the records of a refused multi-row INSERT before the bad one on a table without
// transactions, so a failed import there cannot say that nothing was added.
func TestImportFailureOnMyISAMSaysSomeMayStay(t *testing.T) {
	login := map[string]string{"host": "127.0.0.1", "user": "tessera", "database": "tessera_test", "tlsmode": "DISABLED"}
	for _, s := range []struct{ name, port string }{{"mysql", "53384"}, {"mariadb", "53114"}} {
		t.Run(s.name, func(t *testing.T) {
			v := map[string]string{"port": s.port}
			for k, x := range login {
				v[k] = x
			}
			f := tileFixture(t, mysql.Tile{}, store.Profile{Name: "dev", Tile: "mysql", Values: v}, "tessera_dev", "")
			run := func(stmt string) []execEvent {
				t.Helper()
				code, evs, body := f.exec("dev", "rt", stmt, stmt)
				if code != 200 || evs[len(evs)-1].T != "end" {
					t.Fatalf("%s: %d %v %v", stmt, code, evs, body)
				}
				return evs
			}
			run("DROP TABLE IF EXISTS rt_myisam")
			t.Cleanup(func() { run("DROP TABLE IF EXISTS rt_myisam") })
			run("CREATE TABLE rt_myisam (id int PRIMARY KEY) ENGINE = MyISAM")

			// Record 50 repeats record 1, in the middle of the first batch.
			var csv strings.Builder
			csv.WriteString("id\n")
			for i := 1; i <= 100; i++ {
				fmt.Fprintln(&csv, cmp.Or(i%50, 1))
			}
			ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": "tessera_test"}, {"kind": "table", "name": "rt_myisam"}})
			w := f.raw("POST", "/api/conns/dev/import?ref="+url.QueryEscape(string(ref)), "text/csv", csv.String())
			if w.Code == 200 || strings.Contains(w.Body.String(), "nothing was added") || !strings.Contains(w.Body.String(), "some records of the failing batch may have been added") {
				t.Fatalf("import: %d %s", w.Code, w.Body)
			}
			if evs := run("SELECT COUNT(*) FROM rt_myisam"); fmt.Sprint(evs[1].Rows[0][0]) != "49" {
				t.Fatalf("rows left = %v, want the 49 before the duplicate", evs[1].Rows)
			}
		})
	}
}

// Loading identity and serial values moves their sequences past them, so the next insert without
// a value does not take one already in the table. A later load of smaller values does not move
// the sequence back.
func TestImportAdvancesPostgresSequences(t *testing.T) {
	f := tileFixture(t, postgres.Tile{}, store.Profile{Name: "dev", Tile: "postgres", Values: map[string]string{
		"host": "127.0.0.1", "user": "tessera", "database": "tessera_test", "port": "55418", "sslmode": "disable",
	}}, "tessera_dev", "")
	run := func(stmt string) []execEvent {
		t.Helper()
		code, evs, body := f.exec("dev", "rt", stmt, stmt)
		if code != 200 || evs[len(evs)-1].T != "end" {
			t.Fatalf("%s: %d %v %v", stmt, code, evs, body)
		}
		return evs
	}
	run("DROP TABLE IF EXISTS rt_ident")
	t.Cleanup(func() { run("DROP TABLE IF EXISTS rt_ident") })
	run(`CREATE TABLE rt_ident (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, "S" serial, v text)`)

	ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": "public"}, {"kind": "table", "name": "rt_ident"}})
	load := func(csv string) {
		t.Helper()
		if w := f.raw("POST", "/api/conns/dev/import?ref="+url.QueryEscape(string(ref)), "text/csv", csv); w.Code != 200 {
			t.Fatalf("import: %d %s", w.Code, w.Body)
		}
	}
	load("id,S,v\n1,10,a\n3,12,b\n2,11,c\n")
	load("id,S,v\n-4,-4,d\n")
	if evs := run(`INSERT INTO rt_ident (v) VALUES ('next') RETURNING id, "S"`); len(evs) < 2 || len(evs[1].Rows) != 1 || fmt.Sprint(evs[1].Rows[0]) != "[4 13]" {
		t.Fatalf("next insert: %+v, want [4 13]", evs)
	}
}

// A role that may insert into a table but not change its sequence still imports identity values,
// as it could before imports moved sequences; only the sequence stays where it was.
func TestImportWithoutSequenceRights(t *testing.T) {
	login := func(user, password string) *fixture {
		return tileFixture(t, postgres.Tile{}, store.Profile{Name: "dev", Tile: "postgres", Values: map[string]string{
			"host": "127.0.0.1", "user": user, "database": "tessera_test", "port": "55418", "sslmode": "disable",
		}}, password, "")
	}
	owner := login("tessera", "tessera_dev")
	run := func(stmt string) []execEvent {
		t.Helper()
		code, evs, body := owner.exec("dev", "rt", stmt, stmt)
		if code != 200 || evs[len(evs)-1].T != "end" {
			t.Fatalf("%s: %d %v %v", stmt, code, evs, body)
		}
		return evs
	}
	cleanup := func() {
		run("DROP TABLE IF EXISTS rt_ident_ins")
		run("DO $$ BEGIN IF EXISTS (SELECT FROM pg_roles WHERE rolname = 'rt_insert_only') THEN REVOKE ALL ON SCHEMA public FROM rt_insert_only; DROP ROLE rt_insert_only; END IF; END $$")
	}
	cleanup()
	t.Cleanup(cleanup)
	run("CREATE TABLE rt_ident_ins (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, v text)")
	run("CREATE ROLE rt_insert_only LOGIN PASSWORD 'insert_only'")
	run("GRANT USAGE ON SCHEMA public TO rt_insert_only")
	run("GRANT SELECT, INSERT ON rt_ident_ins TO rt_insert_only")

	f := login("rt_insert_only", "insert_only")
	ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": "public"}, {"kind": "table", "name": "rt_ident_ins"}})
	if w := f.raw("POST", "/api/conns/dev/import?ref="+url.QueryEscape(string(ref)), "text/csv", "id,v\n7,a\n"); w.Code != 200 {
		t.Fatalf("import: %d %s", w.Code, w.Body)
	}
	if evs := run("SELECT id FROM rt_ident_ins"); len(evs) < 2 || fmt.Sprint(evs[1].Rows) != "[[7]]" {
		t.Fatalf("rows: %+v", evs)
	}
}
