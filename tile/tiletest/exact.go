package tiletest

import (
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// testExactGuard checks that a guard compares the exact text, not text under the column's
// collation, so a change to case, accents, or trailing spaces made by someone else is a conflict.
func testExactGuard(t *testing.T, h Harness) {
	if h.NoCaseType == nil {
		t.Skip("no case-insensitive text type")
	}
	c := h.Open(t)
	s := session(t, c, tile.SessionOptions{})
	exec := func(text string, args ...tile.Value) collected { return mustCollect(t, s, text, args...) }
	exec(`DROP TABLE IF EXISTS tt_exact`)
	exec(`CREATE TABLE tt_exact (id INT PRIMARY KEY, v ` + h.NoCaseType(t, s) + `)`)
	t.Cleanup(func() { exec(`DROP TABLE IF EXISTS tt_exact`) })
	exec(`INSERT INTO tt_exact (id, v) VALUES (1, 'abc')`)
	ref := h.Schema.Child("table", "tt_exact")
	l := layoutOf(t, c, ref)
	edit := func(old, set string) int64 {
		t.Helper()
		st := planFor(t, c, ref, l, tile.Change{
			Key: []tile.Value{tile.Text("1")},
			Old: map[string]tile.Value{"v": tile.Text(old)},
			Set: map[string]tile.Value{"v": tile.Text(set)},
		}).Steps[0]
		return exec(st.Request.Text, st.Request.Args...).done.RowsAffected
	}
	for _, now := range []string{"ABC", "àbc", "abc "} {
		// Someone else changes the value to one the collation calls equal.
		exec(`UPDATE tt_exact SET v = `+h.ArgMark+` WHERE id = 1`, tile.Text(now))
		if got := edit("abc", "mine"); got != 0 {
			t.Fatalf("a guard made from %q matched the value %q: %d rows", "abc", now, got)
		}
		if got := edit(now, "abc"); got != 1 {
			t.Fatalf("a guard made from %q matched %d rows", now, got)
		}
	}
}
