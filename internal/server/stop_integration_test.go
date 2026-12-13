//go:build integration

package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tiles/postgres"
)

// TestRunStopsPostgresStatement stops the server while PostgreSQL runs a long statement: Run
// returns cleanly at once, and the statement no longer runs on the server.
func TestRunStopsPostgresStatement(t *testing.T) {
	p := store.Profile{Name: "dev", Tile: "postgres", Values: map[string]string{
		"host": "127.0.0.1", "port": "55418", "user": "tessera", "database": "tessera_test", "sslmode": "disable",
	}}
	f := tileFixture(t, postgres.Tile{}, p, "tessera_dev", "")
	watch := tileFixture(t, postgres.Tile{}, p, "tessera_dev", "")
	sleeping := func() bool {
		t.Helper()
		code, evs, body := watch.exec("dev", "watch", "SELECT count(*) FROM pg_stat_activity WHERE state = 'active' AND query LIKE 'SELECT pg_sleep%'")
		if code != 200 || len(evs) < 2 || len(evs[1].Rows) != 1 {
			t.Fatalf("watch: %d %v %v", code, evs, body)
		}
		return fmt.Sprint(evs[1].Rows[0][0]) != "0"
	}
	if sleeping() {
		t.Fatal("a pg_sleep already runs, so the check below would prove nothing")
	}
	stop, execDone := runWithStatement(t, f, "SELECT pg_sleep(40)", sleeping)
	start := time.Now()
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("stopping took %v", d)
	}
	<-execDone
	if sleeping() {
		t.Fatal("the statement kept running on the server")
	}
}
