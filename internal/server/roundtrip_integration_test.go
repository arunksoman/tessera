//go:build integration

package server

import (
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
		checkRoundTrip(t, f, "public", "CREATE DOMAIN rt_blob AS bytea", "CREATE TABLE rt (id int PRIMARY KEY, b rt_blob, t text, j jsonb)",
			`INSERT INTO rt VALUES (1, '\x00ff6180', 'x', '"abc"'), (2, NULL, NULL, NULL)`)
	})
	for _, s := range []struct{ name, port string }{{"mysql", "53384"}, {"mariadb", "53114"}} {
		t.Run(s.name, func(t *testing.T) {
			f := tileFixture(t, mysql.Tile{}, store.Profile{Name: "dev", Tile: "mysql", Values: with("port", s.port, "tlsmode", "DISABLED")}, "tessera_dev", "")
			checkRoundTrip(t, f, "tessera_test", "CREATE TABLE rt (id int PRIMARY KEY, b longblob, t text)",
				"INSERT INTO rt VALUES (1, X'00FF6180', 'x'), (2, NULL, NULL)")
		})
	}
}
