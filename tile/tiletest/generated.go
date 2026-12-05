package tiletest

import (
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// testGenerated checks that a layout marks the fields the store computes, which inserts and
// exports for loading back must leave out.
func testGenerated(t *testing.T, h Harness) {
	if h.GeneratedType == "" {
		t.Skip("no generated fields")
	}
	c := h.Open(t)
	s := session(t, c, tile.SessionOptions{})
	exec := func(text string) { mustCollect(t, s, text) }
	exec(`DROP TABLE IF EXISTS tt_generated`)
	exec(`CREATE TABLE tt_generated (id INT PRIMARY KEY, a INT, g ` + h.GeneratedType + `)`)
	t.Cleanup(func() { exec(`DROP TABLE IF EXISTS tt_generated`) })
	l := layoutOf(t, c, h.Schema.Child("table", "tt_generated"))
	got := map[string]bool{}
	for _, f := range l.Fields {
		got[f.Name] = f.Generated
	}
	if len(got) != 3 || got["id"] || got["a"] || !got["g"] {
		t.Fatalf("generated fields = %v, want only g", got)
	}
}
