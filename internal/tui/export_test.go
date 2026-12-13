package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// exportTo opens the export dialog, sets the path, and starts the export. formats is how many
// times to step the format from CSV.
func exportTo(a *app, path string, formats int) {
	a.t.Helper()
	a.gone("Esc cancels") // the run that made the result has ended
	a.keys("alt+e")
	a.see("Export", "Format", "csv")
	for range formats {
		a.keys("tab")
	}
	a.keys("ctrl+u")
	a.typeText(path)
	a.keys("enter")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func ranCount(db *fakeDB, substr string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	n := 0
	for _, s := range db.executed {
		if strings.Contains(s, substr) {
			n++
		}
	}
	return n
}

// A console result is exported by running its statement again, so the file has every row,
// not only those the grid holds.
func TestExportResultRunsTheStatementAgain(t *testing.T) {
	db := newFakeDB(3)
	a := connected(t, db, fakeProfile)
	a.typeText("SELECT 1;\nSELECT id, name FROM items")
	a.keys("f6")
	a.see("Result 2 of 2", "name3")
	path := filepath.Join(t.TempDir(), "out.csv")
	exportTo(a, path, 0)
	a.see("Exported 3 rows")
	if got, want := readFile(t, path), "id,name\n1,name1\n2,name2\n3,name3\n"; got != want {
		t.Fatalf("file:\n%s\nwant:\n%s", got, want)
	}
	if n := ranCount(db, "SELECT id, name FROM items"); n != 2 {
		t.Fatalf("the statement ran %d times, want 2", n)
	}
	if n := ranCount(db, "SELECT 1"); n != 1 {
		t.Fatalf("the other statement ran %d times, want 1: only the shown result is exported", n)
	}
}

func TestExportFormats(t *testing.T) {
	db := newFakeDB(2)
	a := connected(t, db, fakeProfile)
	a.typeText("SELECT id, name FROM items")
	a.keys("f5")
	a.see("name2")
	dir := t.TempDir()
	exportTo(a, filepath.Join(dir, "out.json"), 1)
	a.see("Exported 2 rows to " + filepath.Join(dir, "out.json"))
	if got := readFile(t, filepath.Join(dir, "out.json")); !strings.Contains(got, `"name": "name2"`) && !strings.Contains(got, `"name":"name2"`) {
		t.Fatalf("not JSON:\n%s", got)
	}
	exportTo(a, filepath.Join(dir, "out.jsonl"), 2)
	a.see("Exported 2 rows to " + filepath.Join(dir, "out.jsonl"))
	lines := strings.Split(strings.TrimSpace(readFile(t, filepath.Join(dir, "out.jsonl"))), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "{") {
		t.Fatalf("not JSON Lines: %q", lines)
	}
}

// A browsed table exports every record, past the pages the grid has loaded.
func TestExportBrowsedTableHasEveryRow(t *testing.T) {
	db := newFakeDB(1200)
	a := connected(t, db, fakeProfile)
	browseItems(t, a)
	a.see("of 500+")
	path := filepath.Join(t.TempDir(), "items.csv")
	exportTo(a, path, 0)
	a.see("Exported 1200 rows")
	if got := strings.Count(readFile(t, path), "\n"); got != 1201 {
		t.Fatalf("%d lines, want a header and 1200 rows", got)
	}
}

// The dialog suggests a file named after the result, with the format's extension.
func TestExportSuggestsAName(t *testing.T) {
	a := connected(t, newFakeDB(3), fakeProfile)
	browseItems(t, a)
	a.keys("alt+e")
	a.see("items.csv")
	a.keys("tab")
	a.see("items.json")
	a.keys("esc")
	a.gone("items.json")
}

func TestExportNeverOverwritesWithoutAsking(t *testing.T) {
	db := newFakeDB(2)
	a := connected(t, db, fakeProfile)
	a.typeText("SELECT id, name FROM items")
	a.keys("f5")
	a.see("name2")
	path := filepath.Join(t.TempDir(), "out.csv")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	exportTo(a, path, 0)
	a.see("Overwrite")
	a.keys("n")
	a.see("not exported")
	if got := readFile(t, path); got != "old" {
		t.Fatalf("file changed to %q", got)
	}
	exportTo(a, path, 0)
	a.see("Overwrite")
	a.keys("y")
	a.see("Exported 2 rows")
	if got := readFile(t, path); !strings.HasPrefix(got, "id,name\n") {
		t.Fatalf("file not replaced: %q", got)
	}
}

// Esc stops the export's statement on the server and leaves no partial file behind.
func TestEscCancelsAnExport(t *testing.T) {
	db := newFakeDB(1)
	a := connected(t, db, fakeProfile)
	a.typeText("SELECT id, name FROM items")
	a.keys("f5")
	a.see("name1")
	// The next run of the statement blocks, as a slow export would.
	a.p.Send(func(m *Model) tea.Cmd {
		m.activeTab().grid().script = "SELECT SLEEP(100)"
		return nil
	})
	path := filepath.Join(t.TempDir(), "out.csv")
	exportTo(a, path, 0)
	a.see("Esc cancels")
	a.keys("esc")
	a.see("cancelled")
	a.gone("Esc cancels")
	db.mu.Lock()
	stopped := db.stopped
	db.mu.Unlock()
	if !stopped {
		t.Fatal("the statement still runs on the server")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("partial file left behind: %v", err)
	}
}

// A result from a statement that writes cannot run again, so it is not exported.
func TestExportRefusesAWritingStatement(t *testing.T) {
	db := newFakeDB(1)
	a := connected(t, db, fakeProfile)
	a.typeText("INSERT INTO items VALUES (2) RETURNING id, name")
	a.keys("f5")
	a.see("name1")
	path := filepath.Join(t.TempDir(), "out.csv")
	exportTo(a, path, 0)
	a.see("only a statement that reads")
	if n := ranCount(db, "INSERT"); n != 1 {
		t.Fatalf("the insert ran %d times", n)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file created: %v", err)
	}
}

func TestExportNeedsAResult(t *testing.T) {
	a := connected(t, newFakeDB(1), fakeProfile)
	a.keys("alt+e")
	a.see("nothing to export")
}

// A replacing export that is cancelled leaves the old file as it was, not an empty one or none.
func TestCancelledOverwriteKeepsTheOldFile(t *testing.T) {
	db := newFakeDB(1)
	a := connected(t, db, fakeProfile)
	a.typeText("SELECT id, name FROM items")
	a.keys("f5")
	a.see("name1")
	a.p.Send(func(m *Model) tea.Cmd {
		m.activeTab().grid().script = "SELECT SLEEP(100)"
		return nil
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "out.csv")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	exportTo(a, path, 0)
	a.see("Overwrite")
	a.keys("y")
	a.see("Esc cancels")
	a.keys("esc")
	a.see("cancelled")
	a.gone("Esc cancels")
	if got := readFile(t, path); got != "old" {
		t.Fatalf("file changed to %q", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}
}
