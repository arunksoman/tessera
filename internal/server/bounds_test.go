package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/store"
)

func truncatedEvents(evs []execEvent) (out []execEvent) {
	for _, ev := range evs {
		if ev.T == "truncated" {
			out = append(out, ev)
		}
	}
	return out
}

func TestExecFinishesWritesAndTransactionsPastTheCap(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.s.maxRows = 150
	f.login()
	_, evs, _ := f.exec("dev", "t1", "WITH x AS (INSERT INTO items VALUES (1) RETURNING id) SELECT * FROM x; BEGIN; SELECT 1; ROLLBACK; SELECT 2")
	cut := truncatedEvents(evs)
	if len(cut) != 3 || !cut[0].Finishing || !cut[1].Finishing || cut[2].Finishing || cut[0].Affected != 150 {
		t.Fatalf("%+v", cut)
	}
	done := map[int]bool{}
	for _, ev := range evs {
		if ev.T == "done" {
			done[ev.Stmt] = true
		}
	}
	if !done[0] || !done[2] || done[4] {
		t.Fatalf("done %v", done)
	}
}

func TestExecHonoursTheBrowsersBudget(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	run := func(budget int) (rows int, cut []execEvent) {
		_, evs, _ := f.execWith("dev", map[string]any{"tab": "t1", "sql": "SELECT 1", "budget": budget})
		for _, ev := range evs {
			rows += len(ev.Rows)
		}
		return rows, truncatedEvents(evs)
	}
	if rows, cut := run(1); rows != 100 || len(cut) != 1 {
		t.Fatalf("%d %v", rows, cut)
	}
	if rows, cut := run(0); rows != 250 || len(cut) != 0 {
		t.Fatalf("%d %v", rows, cut)
	}
}

func TestBrowseEndsAPageOfLargeRecordsEarly(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	big := strings.Repeat("x", 1<<20)
	for _, r := range f.db.rows {
		r[1] = big
	}
	f.login()
	var out struct {
		Rows [][]any
		More bool
	}
	ref := []map[string]string{{"kind": "schema", "name": "app"}, {"kind": "table", "name": "items"}}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref, "limit": 200}, &out); code != 200 {
		t.Fatal(code)
	}
	// Previews of 64 KiB each, so the 8 MiB page holds 127 records rather than 8.
	if len(out.Rows) != 127 || !out.More {
		t.Fatalf("%d rows, more %v", len(out.Rows), out.More)
	}
	after := out.Rows[126]
	out.Rows = nil
	f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref, "limit": 200, "after": after}, &out)
	if len(out.Rows) == 0 || out.Rows[0][0] != "128" {
		t.Fatalf("the next page does not follow: %d", len(out.Rows))
	}
}

func TestExportStatement(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"}, store.Profile{Name: "other"})
	f.s.maxRows = 10
	f.login()
	prepare := func(sql string, stmt int, format string) (int, string) {
		var out struct{ ID string }
		code := f.call("POST", "/api/conns/dev/export", map[string]any{"sql": sql, "stmt": stmt, "format": format, "name": "Query 1"}, &out)
		return code, out.ID
	}
	code, id := prepare("SELECT 1; SELECT 2", 1, "csv")
	if code != 200 || id == "" {
		t.Fatal(code)
	}
	if w := f.raw("GET", "/api/conns/other/export/"+id, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("another connection: %d", w.Code)
	}
	if w := f.raw("GET", "/api/conns/dev/export/"+id, "", "", "Sec-Fetch-Site", "cross-site"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d", w.Code)
	}
	cookies := f.cookies
	f.cookies = nil
	if w := f.raw("GET", "/api/conns/dev/export/"+id, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", w.Code)
	}
	f.cookies = cookies
	w := f.raw("GET", "/api/conns/dev/export/"+id, "", "")
	if w.Code != 200 || strings.Count(w.Body.String(), "\n") != 251 || !strings.Contains(w.Header().Get("Content-Disposition"), "Query 1.csv") {
		t.Fatalf("%d %v %d lines", w.Code, w.Header(), strings.Count(w.Body.String(), "\n"))
	}
	if w := f.raw("GET", "/api/conns/dev/export/"+id, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("a download runs once: %d", w.Code)
	}
	for _, bad := range []struct {
		sql    string
		stmt   int
		format string
	}{{"DELETE FROM items", 0, "csv"}, {"SELECT 1", 1, "csv"}, {"SELECT 1", -1, "csv"}, {"SELECT 1", 0, "sql"}, {"SELECT 1", 0, "x"}} {
		if code, _ := prepare(bad.sql, bad.stmt, bad.format); code != http.StatusBadRequest {
			t.Fatalf("%+v: %d", bad, code)
		}
	}
	if f.db.ran("DELETE") {
		t.Fatal("an export wrote")
	}
}
