//go:build integration

package mysql

import (
	"context"
	"testing"

	"github.com/arunksoman/tessera/tile"
	"github.com/arunksoman/tessera/tile/tiletest"
)

// Plans and loads on a table whose engine cannot roll back say that each item stands alone, so
// no front-end claims that a failure applied nothing.
func TestNonTransactionalEnginesPlanPerItem(t *testing.T) {
	engines := map[string][]string{
		"mysql84":    {"InnoDB", "MyISAM", "MEMORY"},
		"mariadb114": {"InnoDB", "MyISAM", "Aria", "MEMORY"},
	}
	for _, tl := range []struct {
		name string
		tile tile.Tile
	}{{"in process", Tile{}}, {"out of process", tiletest.OutOfProcess(t)}} {
		for server, port := range map[string]string{"mysql84": "53384", "mariadb114": "53114"} {
			for _, engine := range engines[server] {
				t.Run(tl.name+"/"+server+"/"+engine, func(t *testing.T) {
					h := harnessFor(tl.tile, port)
					c := h.Open(t)
					s, err := c.Session(context.Background(), tile.SessionOptions{})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { s.Close() })
					exec(t, s, `DROP TABLE IF EXISTS tt_engine`)
					exec(t, s, `CREATE TABLE tt_engine (id INT PRIMARY KEY, v VARCHAR(10)) ENGINE = `+engine)
					t.Cleanup(func() { exec(t, s, `DROP TABLE IF EXISTS tt_engine`) })

					want := tile.AtomicPerItem
					if engine == "InnoDB" {
						want = tile.AtomicAll
					}
					ref := h.Schema.Child("table", "tt_engine")
					l, err := c.(tile.Browser).Layout(context.Background(), ref)
					if err != nil {
						t.Fatal(err)
					}
					p, err := c.(tile.Editor).Plan(ref, l, tile.ChangeSet{Changes: []tile.Change{{
						Key: []tile.Value{tile.Text("1")}, Old: map[string]tile.Value{"v": tile.Text("a")}, Set: map[string]tile.Value{"v": tile.Text("b")},
					}}})
					if err != nil || p.Atomicity != want {
						t.Fatalf("edit plan atomicity %v, want %v (%v)", p.Atomicity, want, err)
					}
					p, err = c.(tile.Loader).InsertPlan(ref, []string{"id", "v"}, [][]tile.Value{{tile.Text("1"), tile.Text("a")}})
					if err != nil || p.Atomicity != want {
						t.Fatalf("insert plan atomicity %v, want %v (%v)", p.Atomicity, want, err)
					}
				})
			}
		}
	}
}
