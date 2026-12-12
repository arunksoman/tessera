package tui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tiles/sqlite"
	"github.com/arunksoman/tessera/tile"
)

// Large values on a real tile: previews in the grid, the whole value on view and edit, and the
// limits past which an edit is refused rather than cut short.
func TestLargeValues(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := secrets.OpenVault(dir, make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveProfile(store.Profile{Name: "dev", Tile: "sqlite", Values: map[string]string{"path": filepath.Join(dir, "x.db"), "create": "true"}}, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	e := engine.New(st, vault, "tester", sqlite.Tile{})
	run := func(sql string) string {
		t.Helper()
		c, err := e.Open(t.Context(), "dev")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		out := ""
		err = c.Run(t.Context(), sql, engine.RunOptions{Confirm: func(engine.Prompt) bool { return true }}, func(_ int, f tile.Frame) error {
			if f.Batch != nil {
				out = string(f.Batch.Cells[0].Raw)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// 100 KB on lines of 50, ending in a word of its own; then one past the edit limit, one past
	// what the viewer loads, and one with more lines than a text box keeps.
	run(`CREATE TABLE docs (id INTEGER PRIMARY KEY, body TEXT);
		INSERT INTO docs VALUES (1, replace(hex(zeroblob(1000)), '00', 'START' || substr(hex(zeroblob(50)), 1, 94) || char(10)) || 'THEEND');
		INSERT INTO docs VALUES (2, hex(zeroblob(200000)) || 'SECONDEND');
		INSERT INTO docs VALUES (3, hex(zeroblob(1000000)));
		INSERT INTO docs VALUES (4, replace(hex(zeroblob(30000)), '0', 'x' || char(10)));`)
	first := run(`SELECT body FROM docs WHERE id = 1`)

	a := startWith(t, e, st, setup{start: "dev"})
	a.see("main")
	a.keys("alt+1", "enter")
	a.see("docs")
	a.keys("down", "enter")
	a.see("row 1 of 4")
	cells := func() (cut int) {
		done := make(chan int)
		a.p.Send(func(m *Model) tea.Cmd {
			n := 0
			for _, r := range m.activeTab().grid().rows {
				if r[1].Truncated {
					n++
				}
			}
			done <- n
			return nil
		})
		return <-done
	}
	if n := cells(); n != 4 {
		t.Fatalf("%d previews, want 4", n)
	}

	// Viewing fetches all of it: the last line is there.
	a.keys("right", "v")
	a.see("START", "lines 1-")
	for range 220 {
		a.keys("pgdown")
	}
	a.see("THEEND")
	a.keys("esc")
	a.gone("THEEND")
	if n := cells(); n != 3 {
		t.Fatalf("%d previews after one fetch, want 3", n)
	}
	// Sorting by the key reads the page again, with previews.
	a.keys("left", "s")
	a.see("id ▲", "row 1 of 4")

	// Editing fetches it too, and the change is guarded by the whole old value.
	a.keys("right", "enter")
	a.see("Edit body")
	a.typeText("X")
	a.keys("enter")
	a.see("1 pending")
	a.keys("ctrl+s")
	a.see("Apply 1 change?")
	a.keys("y")
	a.see("applied 1 change")
	got := run(`SELECT body FROM docs WHERE id = 1`)
	if len(got) != len(first)+1 || strings.Replace(got, "X", "", 1) != first {
		t.Fatalf("stored %d bytes, had %d", len(got), len(first))
	}

	// Past the limits an edit is refused, and nothing is pending.
	a.see("row 1 of 4")
	a.keys("down", "enter")
	a.see("too large to edit here")
	a.keys("down", "v")
	a.see("The first 1048576 of 2000000 bytes")
	a.keys("esc", "down", "enter")
	a.see("a text box here would change this value")
	if strings.Contains(a.screen(), "pending") {
		t.Fatal("a refused edit is pending")
	}
}
