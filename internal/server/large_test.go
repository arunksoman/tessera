package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tiles/sqlite"
	"github.com/arunksoman/tessera/tile"
)

// sqliteFixture is a server on a real tile, so large values go all the way.
func sqliteFixture(t *testing.T, script string) *fixture {
	t.Helper()
	p := store.Profile{Name: "dev", Tile: "sqlite", Values: map[string]string{"path": filepath.Join(t.TempDir(), "x.db"), "create": "true"}}
	return tileFixture(t, sqlite.Tile{}, p, "", script)
}

// tileFixture is a server on tl with one profile, set up by running script in it if given.
func tileFixture(t *testing.T, tl tile.Tile, p store.Profile, password, script string) *fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	vault, err := secrets.OpenVault(dir, make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	if password != "" {
		if err := vault.Set(engine.SecretName(p.Name, "password"), []byte(password)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveProfile(p, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	e := engine.New(st, vault, "tester", tl)
	s := newServer(t, Config{Engine: e})
	t.Cleanup(s.Close)
	f := &fixture{t: t, e: e, st: st, s: s}
	f.login()
	if script == "" {
		return f
	}
	if code, evs, body := f.exec(p.Name, "setup", script); code != 200 || evs[len(evs)-1].T != "end" {
		t.Fatalf("setup: %d %v", code, body)
	}
	return f
}

type cutCell struct {
	Text   *string `json:"text"`
	B64    *string `json:"b64"`
	Size   int64   `json:"size"`
	Handle string  `json:"handle"`
}

func decodeCut(t *testing.T, raw json.RawMessage) cutCell {
	t.Helper()
	var c cutCell
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("not a preview: %.80s", raw)
	}
	return c
}

func TestLargeValues(t *testing.T) {
	f := sqliteFixture(t, `CREATE TABLE docs (id INTEGER PRIMARY KEY, body TEXT, blob BLOB);
		INSERT INTO docs VALUES (1, replace(hex(zeroblob(100000)), '00', 'é"'), randomblob(100000)), (2, 'small', NULL);
		INSERT INTO docs VALUES (3, hex(zeroblob(3000000)), NULL);`)
	whole := strings.Repeat(`é"`, 100_000)
	ref := []map[string]string{{"kind": "schema", "name": "main"}, {"kind": "table", "name": "docs"}}
	type page struct {
		Rows [][]json.RawMessage `json:"rows"`
	}
	var got page
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref}, &got); code != 200 || len(got.Rows) != 3 {
		t.Fatalf("browse: %d, %d rows", code, len(got.Rows))
	}
	text, blob := decodeCut(t, got.Rows[0][1]), decodeCut(t, got.Rows[0][2])
	if text.Text == nil || len(*text.Text) > engine.PreviewBytes || len(*text.Text) < engine.PreviewBytes-4 || !strings.HasPrefix(whole, *text.Text) ||
		text.Size != int64(len(whole)) || text.Handle == "" {
		t.Fatalf("text preview: size %d, handle %q", text.Size, text.Handle)
	}
	if blob.B64 == nil || blob.Size != 100_000 || blob.Handle == "" {
		t.Fatalf("blob preview: %+v", blob.Size)
	}
	if string(got.Rows[1][1]) != `"small"` || string(got.Rows[1][2]) != "null" {
		t.Fatalf("small row: %s", got.Rows[1])
	}

	// Fetched by its handle, the value is whole; past the limit it is a longer preview.
	fetch := func(handle string) (int, json.RawMessage) {
		var out struct {
			Value json.RawMessage `json:"value"`
		}
		code := f.call("POST", "/api/conns/dev/value", map[string]any{"handle": handle}, &out)
		return code, out.Value
	}
	code, raw := fetch(text.Handle)
	var back string
	if json.Unmarshal(raw, &back); code != 200 || back != whole {
		t.Fatalf("value: %d, %d bytes", code, len(back))
	}
	_, raw = fetch(decodeCut(t, got.Rows[2][1]).Handle)
	if long := decodeCut(t, raw); long.Size != 6_000_000 || len(*long.Text) != engine.ValueBytes || long.Handle == "" {
		t.Fatalf("long value: %d of %d", len(*long.Text), long.Size)
	}
	for handle, want := range map[string]int{"": http.StatusNotImplemented, "nonsense": http.StatusBadRequest} {
		if code, _ := fetch(handle); code != want {
			t.Errorf("handle %q: %d, want %d", handle, code, want)
		}
	}

	// A download streams all of it, as a file.
	download := func(handle string) (int, http.Header, string) {
		w := get(f.s.Handler(), "/api/conns/dev/value?name=body&handle="+url.QueryEscape(handle), func(r *http.Request) {
			for _, c := range f.cookies {
				r.AddCookie(c)
			}
		})
		return w.Code, w.Header(), w.Body.String()
	}
	code, h, body := download(decodeCut(t, got.Rows[2][1]).Handle)
	if code != 200 || len(body) != 6_000_000 || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("download: %d, %d bytes, %v", code, len(body), h)
	}
	if code, h, body := download(blob.Handle); code != 200 || len(body) != 100_000 || h.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("blob download: %d, %d bytes, %v", code, len(body), h)
	}
	if w := get(f.s.Handler(), "/api/conns/dev/value?handle="+url.QueryEscape(blob.Handle)); w.Code != http.StatusUnauthorized {
		t.Fatalf("download without a session: %d", w.Code)
	}

	// Previews cannot filter, or stand in for a value in an edit. The whole value edits.
	cut := json.RawMessage(got.Rows[0][1])
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref, "filter": []any{map[string]any{"field": "body", "op": "=", "value": cut}}}, nil); code != 400 {
		t.Errorf("filter on a preview: %d", code)
	}
	plan := func(key, old, set any) (int, string) {
		var out struct {
			ID string `json:"id"`
		}
		code := f.call("POST", "/api/conns/dev/plan", map[string]any{"ref": ref, "changes": []any{
			map[string]any{"key": []any{key}, "old": map[string]any{"body": old}, "set": map[string]any{"body": set}}}}, &out)
		return code, out.ID
	}
	for name, c := range map[string][3]any{"old": {"1", cut, "x"}, "set": {"1", whole, cut}, "key": {cut, whole, "x"}} {
		if code, _ := plan(c[0], c[1], c[2]); code != 400 {
			t.Errorf("a preview as %s: %d", name, code)
		}
	}
	code, id := plan("1", whole, whole+"!")
	if code != 200 {
		t.Fatalf("plan: %d", code)
	}
	if code := f.call("POST", "/api/conns/dev/apply", map[string]any{"id": id, "confirm": true}, nil); code != http.StatusNoContent {
		t.Fatalf("apply: %d", code)
	}
	_, raw = fetch(text.Handle)
	if json.Unmarshal(raw, &back); back != whole+"!" {
		t.Fatalf("after the edit: %d bytes", len(back))
	}

	// The next page starts from a row whose cells are previews.
	got = page{}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref, "limit": 1}, &got); code != 200 {
		t.Fatal(code)
	}
	after := got.Rows[0]
	got = page{}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref, "limit": 1, "after": after}, &got); code != 200 || string(got.Rows[0][0]) != `"2"` {
		t.Fatalf("second page: %d %s", code, got.Rows)
	}
	// A sorted field stays whole, since the next page starts from it.
	got = page{}
	f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref, "limit": 1, "sort": []any{map[string]any{"field": "body", "desc": true}}}, &got)
	if json.Unmarshal(got.Rows[0][1], &back); back != whole+"!" {
		t.Fatalf("sorted field: %.60s", got.Rows[0][1])
	}

	// A console result has previews without handles, and a table export has whole values.
	_, evs, _ := f.exec("dev", "t", "SELECT body FROM docs WHERE id = 1")
	b, _ := json.Marshal(evs[1].Rows[0][0])
	if c := decodeCut(t, b); c.Size != int64(len(whole)+1) || c.Handle != "" {
		t.Fatalf("console: %d %q", c.Size, c.Handle)
	}
	refJSON, _ := json.Marshal(ref)
	w := get(f.s.Handler(), "/api/conns/dev/export?format=csv&ref="+url.QueryEscape(string(refJSON)), func(r *http.Request) {
		for _, c := range f.cookies {
			r.AddCookie(c)
		}
	})
	if w.Code != 200 || w.Body.Len() < 6_000_000+len(whole) {
		t.Fatalf("export: %d, %d bytes", w.Code, w.Body.Len())
	}

	// A record deleted since answers as gone.
	f.exec("dev", "t", "DELETE FROM docs WHERE id = 1", "DELETE FROM docs WHERE id = 1")
	if code, _ := fetch(text.Handle); code != http.StatusNotFound {
		t.Errorf("deleted record: %d", code)
	}
}
