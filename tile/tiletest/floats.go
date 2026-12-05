package tiletest

import (
	"slices"
	"strconv"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// floatValues are large, small, whole, and fractional, so a store's text for them differs from
// the shortest form Go would print: 1e+06 against 1000000, or 3 against 3.0.
var floatValues = []string{"1000000", "3", "-2.5", "0.1", "1e20", "1e-7", "123456789.125", "0.30000000000000004", "0"}

// testFloats checks that floating-point values browsed from a table page in order and can be
// edited, which needs the guard to compare the same text the browse showed.
func testFloats(t *testing.T, h Harness) {
	c := h.Open(t)
	s := session(t, c, tile.SessionOptions{})
	exec := func(text string, args ...tile.Value) collected { return mustCollect(t, s, text, args...) }
	exec(`DROP TABLE IF EXISTS tt_float`)
	// FLOAT is single precision on MySQL and DuckDB, and double on PostgreSQL.
	exec(`CREATE TABLE tt_float (id INT PRIMARY KEY, d DOUBLE PRECISION, f FLOAT)`)
	t.Cleanup(func() { exec(`DROP TABLE IF EXISTS tt_float`) })
	for i, v := range floatValues {
		exec(`INSERT INTO tt_float (id, d, f) VALUES (` + strconv.Itoa(i) + `, ` + v + `, ` + v + `)`)
	}
	exec(`INSERT INTO tt_float (id, d, f) VALUES (` + strconv.Itoa(len(floatValues)) + `, NULL, NULL)`)
	n := len(floatValues) + 1

	ref := h.Schema.Child("table", "tt_float")
	l := layoutOf(t, c, ref)
	for _, field := range []string{"d", "f"} {
		for _, desc := range []bool{false, true} {
			rows := browseAll(t, c, s, ref, l, tile.BrowseQuery{Limit: 1, Sort: []tile.SortKey{{Field: field, Desc: desc}}})
			ids := column(rows, 0)
			if len(ids) != n || len(slices.Compact(slices.Sorted(slices.Values(ids)))) != n {
				t.Fatalf("sorted by %s (desc %v), paging read ids %v, want each of %d once", field, desc, ids, n)
			}
		}
	}

	rows := browseAll(t, c, s, ref, l, tile.BrowseQuery{})
	for _, r := range rows {
		for i, field := range []string{"d", "f"} {
			old := r[i+1]
			if old.Kind == tile.KindNull {
				continue
			}
			st := planFor(t, c, ref, l, tile.Change{
				Key: []tile.Value{r[0]},
				Old: map[string]tile.Value{field: old},
				Set: map[string]tile.Value{field: tile.Value{Kind: tile.KindFloat, Raw: []byte("7")}},
			}).Steps[0]
			if got := exec(st.Request.Text, st.Request.Args...).done.RowsAffected; got != 1 {
				t.Errorf("editing %s of id %s from %q matched %d rows", field, r[0].Raw, old.Raw, got)
			}
		}
	}
}
