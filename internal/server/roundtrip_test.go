package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// roundTripBlob is 00 ff 61 80: a NUL, invalid UTF-8, and a letter.
const roundTripBlob = "AP9hgA=="

// checkRoundTrip exports table rt in each format, empties it, loads the file back, and expects
// the same export again, so binary values come back as their bytes and not their base64.
// The setup statements create rt (id, b binary, t text, g generated) holding (1, 00ff6180, 'x')
// and (2, NULL, NULL). A file holds g, so an import skips it, and an SQL export leaves it out.
func checkRoundTrip(t *testing.T, f *fixture, schema string, setup ...string) {
	t.Helper()
	run := func(stmt string) {
		t.Helper()
		if code, evs, body := f.exec("dev", "rt", stmt, stmt); code != 200 || evs[len(evs)-1].T != "end" {
			t.Fatalf("%s: %d %v %v", stmt, code, evs, body)
		}
	}
	run("DROP TABLE IF EXISTS rt")
	t.Cleanup(func() { run("DROP TABLE IF EXISTS rt") })
	for _, s := range setup {
		run(s)
	}
	ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": schema}, {"kind": "table", "name": "rt"}})
	q := "?ref=" + url.QueryEscape(string(ref))
	for _, c := range []struct{ format, ctype string }{{"csv", "text/csv"}, {"json", "application/json"}, {"jsonl", "application/x-ndjson"}, {"sql", ""}} {
		t.Run(c.format, func(t *testing.T) {
			export := func() string {
				t.Helper()
				w := f.raw("GET", "/api/conns/dev/export"+q+"&format="+c.format, "", "")
				if w.Code != 200 {
					t.Fatalf("export: %d %s", w.Code, w.Body)
				}
				return w.Body.String()
			}
			before := export()
			if c.format != "sql" && !strings.Contains(before, roundTripBlob) {
				t.Fatalf("export lacks the base64 of the value: %s", before)
			}
			run("DELETE FROM rt")
			if c.format == "sql" {
				run(before)
			} else if w := f.raw("POST", "/api/conns/dev/import"+q, c.ctype, before); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"rows":2,"skipped":["g"]}` {
				t.Fatalf("import: %d %s", w.Code, w.Body)
			}
			if after := export(); after != before {
				t.Fatalf("round trip changed the table:\n%s\nbecame\n%s", before, after)
			}
		})
	}
}

func TestRoundTripSQLite(t *testing.T) {
	f := sqliteFixture(t, "")
	checkRoundTrip(t, f, "main", "CREATE TABLE rt (id INTEGER PRIMARY KEY, b BLOB, t TEXT, g INT GENERATED ALWAYS AS (id * 2) STORED)",
		"INSERT INTO rt VALUES (1, X'00FF6180', 'x'), (2, NULL, NULL)")
}

func TestImportRefusesBadBinaryAndText(t *testing.T) {
	f := sqliteFixture(t, "CREATE TABLE rt (id INTEGER PRIMARY KEY, b BLOB, t TEXT)")
	ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": "main"}, {"kind": "table", "name": "rt"}})
	path := "/api/conns/dev/import?ref=" + url.QueryEscape(string(ref))
	cases := []struct{ name, ctype, body, want string }{
		{"CSV not base64", "text/csv", "id,b\n1,not base64!\n", `field \"b\" is not base64`},
		{"JSON not base64", "application/json", `[{"id": 1, "b": "@@"}]`, `field \"b\" is not base64`},
		{"JSON number for binary", "application/json", `[{"id": 1, "b": 5}]`, `field \"b\" is not base64`},
		{"JSON invalid UTF-8", "application/json", "[{\"id\": 1, \"t\": \"a\xffb\"}]", `field \"t\" is not UTF-8`},
		{"JSON Lines invalid UTF-8", "application/x-ndjson", "{\"id\": 1, \"t\": \"ok\"}\n{\"id\": 2, \"t\": \"a\xffb\"}\n", `field \"t\" is not UTF-8`},
	}
	for _, c := range cases {
		w := f.raw("POST", path, c.ctype, c.body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	if _, evs, _ := f.exec("dev", "t", "SELECT count(*) FROM rt"); fmt.Sprint(evs[1].Rows[0][0]) != "0" {
		t.Fatalf("a refused import added rows: %v", evs[1].Rows)
	}
}

func TestImportEmptyBinary(t *testing.T) {
	f := sqliteFixture(t, "CREATE TABLE rt (id INTEGER PRIMARY KEY, b BLOB, t TEXT)")
	ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": "main"}, {"kind": "table", "name": "rt"}})
	path := "/api/conns/dev/import?ref=" + url.QueryEscape(string(ref))
	if w := f.raw("POST", path+"&emptyNull=0", "text/csv", "id,b,t\n1,,\n"); w.Code != 200 {
		t.Fatalf("import: %d %s", w.Code, w.Body)
	}
	if _, evs, _ := f.exec("dev", "t", "SELECT length(b), length(t) FROM rt WHERE b IS NOT NULL AND t IS NOT NULL"); len(evs[1].Rows) != 1 {
		t.Fatalf("empty fields did not load as empty values: %v", evs)
	}
}

// Spreadsheets save CSV with a byte order mark, and quote the header; JSON may have one too.
func TestImportByteOrderMark(t *testing.T) {
	f := sqliteFixture(t, "CREATE TABLE rt (id INTEGER PRIMARY KEY, t TEXT)")
	ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": "main"}, {"kind": "table", "name": "rt"}})
	path := "/api/conns/dev/import?ref=" + url.QueryEscape(string(ref))
	for _, c := range []struct{ ctype, body string }{
		{"text/csv", "\ufeff\"id\",\"t\"\n1,x\n"},
		{"application/json", "\ufeff[{\"id\": 2, \"t\": \"y\"}]"},
		{"application/x-ndjson", "\ufeff{\"id\": 3, \"t\": \"z\"}\n"},
	} {
		if w := f.raw("POST", path, c.ctype, c.body); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"rows":1}` {
			t.Errorf("%s: %d %s", c.ctype, w.Code, w.Body)
		}
	}
}

// An import names the generated fields it skipped; a file of only those has nothing to load.
func TestImportSkipsGeneratedFields(t *testing.T) {
	f := sqliteFixture(t, "CREATE TABLE rt (id INTEGER PRIMARY KEY, g INT GENERATED ALWAYS AS (id * 2) VIRTUAL)")
	ref, _ := json.Marshal([]map[string]string{{"kind": "schema", "name": "main"}, {"kind": "table", "name": "rt"}})
	path := "/api/conns/dev/import?ref=" + url.QueryEscape(string(ref))
	if w := f.raw("POST", path, "text/csv", "g,id\n99,1\n"); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"rows":1,"skipped":["g"]}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, evs, _ := f.exec("dev", "t", "SELECT g FROM rt WHERE id = 1"); fmt.Sprint(evs[1].Rows[0][0]) != "2" {
		t.Fatalf("g = %v", evs[1].Rows)
	}
	if w := f.raw("POST", path, "text/csv", "g\n99\n"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "generated") {
		t.Fatalf("only generated: %d %s", w.Code, w.Body)
	}
	// The grid reads the mark from the browse layout to refuse editing the field.
	var b browseOut
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": json.RawMessage(ref), "limit": 10}, &b); code != 200 {
		t.Fatalf("browse: %d", code)
	}
	if fs := b.Layout.Fields; len(fs) != 2 || fs[0].Generated || !fs[1].Generated {
		t.Fatalf("layout fields = %+v", fs)
	}
}

// Every CSV export can keep formulas as written, so the file loads back unchanged.
func TestExportStatementNeutralizeChoice(t *testing.T) {
	f := sqliteFixture(t, "")
	for _, c := range []struct {
		neutralize any
		want       string
	}{{nil, "'=1+1"}, {true, "'=1+1"}, {false, "\n=1+1"}} {
		body := map[string]any{"sql": "SELECT '=1+1' AS v", "stmt": 0, "format": "csv"}
		if c.neutralize != nil {
			body["neutralize"] = c.neutralize
		}
		var out struct{ ID string }
		if code := f.call("POST", "/api/conns/dev/export", body, &out); code != 200 {
			t.Fatal(code)
		}
		if w := f.raw("GET", "/api/conns/dev/export/"+out.ID, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("neutralize %v: %d %q", c.neutralize, w.Code, w.Body)
		}
	}
}
