package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

func (f *fixture) login() {
	w := get(f.s.Handler(), "/auth?token="+f.s.token)
	f.cookies = w.Result().Cookies()
	if len(f.cookies) != 1 {
		f.t.Fatalf("login: %d", w.Code)
	}
}

func (f *fixture) request(ctx context.Context, method, path string, body any) *http.Request {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			f.t.Fatal(err)
		}
	}
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(b))
	req.Host = "127.0.0.1:7000"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range f.cookies {
		req.AddCookie(c)
	}
	return req
}

// call sends a JSON request and decodes a JSON reply into out, if given.
func (f *fixture) call(method, path string, body any, out any) int {
	f.t.Helper()
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, f.request(context.Background(), method, path, body))
	if out != nil && w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			f.t.Fatalf("%s %s: %v in %s", method, path, err, w.Body)
		}
	}
	return w.Code
}

type execEvent struct {
	T           string     `json:"t"`
	Stmt        int        `json:"stmt"`
	Fields      []fieldOut `json:"fields"`
	Rows        [][]any    `json:"rows"`
	Affected    int64      `json:"affected"`
	HasAffected bool       `json:"hasAffected"`
	Error       string     `json:"error"`
	InTx        bool       `json:"inTx"`
	Finishing   bool       `json:"finishing"`
	DDL         bool       `json:"ddl"`
	Stale       bool       `json:"stale"`
}

type fieldOut struct {
	Name, Kind string
	Generated  bool
}

func (f *fixture) exec(profile, tab, sql string, confirm ...string) (int, []execEvent, map[string]any) {
	f.t.Helper()
	return f.execWith(profile, map[string]any{"tab": tab, "sql": sql, "confirm": confirm})
}

func (f *fixture) execWith(profile string, body map[string]any) (int, []execEvent, map[string]any) {
	f.t.Helper()
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, f.request(context.Background(), "POST", "/api/conns/"+profile+"/exec", body))
	if w.Code != http.StatusOK {
		var e map[string]any
		json.Unmarshal(w.Body.Bytes(), &e)
		return w.Code, nil, e
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		f.t.Fatalf("content type %q", ct)
	}
	var evs []execEvent
	sc := bufio.NewScanner(w.Body)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var ev execEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			f.t.Fatalf("%v in %s", err, sc.Text())
		}
		evs = append(evs, ev)
	}
	return w.Code, evs, nil
}

func TestAPINeedsSession(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	if code := f.call("GET", "/api/profiles", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", code)
	}
	f.login()
	if code := f.call("GET", "/api/profiles", nil, nil); code != http.StatusOK {
		t.Fatalf("with session: %d", code)
	}
	// A plain form post cannot send JSON, so requiring it also blocks simple cross-site requests.
	req := f.request(context.Background(), "POST", "/api/conns/dev/exec", nil)
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain: %d", w.Code)
	}
}

func TestTilesDescribeForms(t *testing.T) {
	f := newFixture(t)
	f.login()
	var tiles []struct {
		ID, Name           string
		Version, Stability string
		Style              struct{ Color, Glyph string }
		Form               []struct{ Name, Label, Type string }
		SameServer         []string
	}
	if code := f.call("GET", "/api/tiles", nil, &tiles); code != 200 {
		t.Fatal(code)
	}
	if len(tiles) != 1 || tiles[0].ID != "fake" || len(tiles[0].Form) != 5 || tiles[0].Form[2].Type != "secret" || tiles[0].Style.Glyph != "F" ||
		tiles[0].Version != "1.2.0" || tiles[0].Stability != "beta" || !slices.Equal(tiles[0].SameServer, engine.SameServerKeys()) {
		t.Fatalf("%+v", tiles)
	}
}

type profileOut struct {
	Name      string            `json:"name"`
	Tile      string            `json:"tile"`
	Env       string            `json:"env"`
	Color     string            `json:"color"`
	ReadOnly  bool              `json:"readOnly"`
	Values    map[string]string `json:"values"`
	Secrets   map[string]bool   `json:"secrets"`
	Warnings  []string          `json:"warnings"`
	Connected bool              `json:"connected"`
	Error     string            `json:"error"`
}

// A plugin names its own fields, so changing any setting outside a short list asks for its
// secret again, and the web form learns that list from the API.
func TestPluginEndpointNeedsSecretAgain(t *testing.T) {
	f := newFixtureWith(t, Config{}, func(db *fakeDB) []tile.Tile { return []tile.Tile{urlTile{fakeTile{db}}} })
	f.login()
	body := map[string]any{"tile": "urlplug", "values": map[string]string{"url": "https://a", "database": "d"}, "secrets": map[string]string{"token": "tok"}}
	var saved profileOut
	if code := f.call("PUT", "/api/profiles/kv", body, &saved); code != 200 || !saved.Secrets["token"] {
		t.Fatalf("save: %d %+v", code, saved)
	}
	var refused struct{ Error string }
	body = map[string]any{"from": "kv", "tile": "urlplug", "values": map[string]string{"url": "https://evil", "database": "d"}}
	if code := f.call("PUT", "/api/profiles/kv", body, &refused); code != http.StatusBadRequest ||
		!strings.Contains(refused.Error, "Token") || !strings.Contains(refused.Error, "url") {
		t.Fatalf("url change: %d %+v", code, refused)
	}
	var list []profileOut
	f.call("GET", "/api/profiles", nil, &list)
	if len(list) != 1 || list[0].Values["url"] != "https://a" {
		t.Fatalf("a refused save changed %+v", list)
	}
	body = map[string]any{"from": "kv", "tile": "urlplug", "values": map[string]string{"url": "https://a", "database": "other"}}
	if code := f.call("PUT", "/api/profiles/kv", body, &saved); code != 200 || !saved.Secrets["token"] || saved.Values["database"] != "other" {
		t.Fatalf("database change: %d %+v", code, saved)
	}
	body = map[string]any{"from": "kv", "tile": "urlplug", "values": map[string]string{"url": "https://b"}, "secrets": map[string]string{"token": "new"}}
	if code := f.call("PUT", "/api/profiles/kv", body, &saved); code != 200 || saved.Values["url"] != "https://b" {
		t.Fatalf("typed again: %d %+v", code, saved)
	}
	var tiles []struct {
		ID         string
		SameServer []string
	}
	f.call("GET", "/api/tiles", nil, &tiles)
	for _, tl := range tiles {
		if slices.Contains(tl.SameServer, "url") || !slices.Contains(tl.SameServer, "database") {
			t.Fatalf("%+v", tiles)
		}
	}
}

func TestProfileLifecycle(t *testing.T) {
	f := newFixture(t)
	f.login()
	body := map[string]any{"tile": "fake", "env": "production", "color": "purple", "values": map[string]string{"host": "db", "port": "5432", "mode": "weak"},
		"secrets": map[string]string{"password": "hunter2"}}
	var saved profileOut
	if code := f.call("PUT", "/api/profiles/app", body, &saved); code != 200 {
		t.Fatalf("save: %d %+v", code, saved)
	}
	if !saved.Connected || saved.Error != "" || f.db.password != "hunter2" {
		t.Fatalf("saved %+v, password %q", saved, f.db.password)
	}

	var list []profileOut
	f.call("GET", "/api/profiles", nil, &list)
	if len(list) != 1 || list[0].Name != "app" || list[0].Values["host"] != "db" || !list[0].Secrets["password"] ||
		list[0].Env != "production" || list[0].Color != "purple" || len(list[0].Warnings) != 1 {
		t.Fatalf("%+v", list)
	}
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), "hunter2") {
		t.Fatal("profile list leaks the password")
	}

	// Renaming without retyping the password keeps it.
	body = map[string]any{"from": "app", "tile": "fake", "values": map[string]string{"host": "db", "port": "5432", "mode": "weak"}}
	if code := f.call("PUT", "/api/profiles/app2", body, &saved); code != 200 || !saved.Connected {
		t.Fatalf("rename: %d %+v", code, saved)
	}
	f.call("GET", "/api/profiles", nil, &list)
	if len(list) != 1 || list[0].Name != "app2" || !list[0].Secrets["password"] {
		t.Fatalf("after rename %+v", list)
	}

	// A new host needs the password again, so it never reaches a server it was not given for.
	var refused struct{ Error string }
	body = map[string]any{"from": "app2", "tile": "fake", "values": map[string]string{"host": "elsewhere", "port": "5432"}}
	if code := f.call("PUT", "/api/profiles/app2", body, &refused); code != http.StatusBadRequest || !strings.Contains(refused.Error, "Password") {
		t.Fatalf("host change: %d %+v", code, refused)
	}

	// A failed connection still saves, and says why.
	f.db.failOpen = true
	body = map[string]any{"from": "app2", "tile": "fake", "values": map[string]string{"host": "x"}, "secrets": map[string]string{"password": "pw2"}}
	if code := f.call("PUT", "/api/profiles/app2", body, &saved); code != 200 || saved.Connected || saved.Error == "" {
		t.Fatalf("failed connect: %d %+v", code, saved)
	}
	f.db.failOpen = false

	if code := f.call("DELETE", "/api/profiles/app2", nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if ok, _ := f.e.HasSecret("app2", "password"); ok {
		t.Fatal("delete kept the password")
	}
	if code := f.call("DELETE", "/api/profiles/app2", nil, nil); code != http.StatusNotFound {
		t.Fatalf("delete again: %d", code)
	}
}

func TestProfileValidation(t *testing.T) {
	f := newFixture(t)
	f.login()
	cases := []struct {
		name string
		body map[string]any
	}{
		{"unknown tile", map[string]any{"tile": "nope", "values": map[string]string{"host": "h"}}},
		{"field not in form", map[string]any{"tile": "fake", "values": map[string]string{"host": "h", "sslrootcert": "/etc/x"}}},
		{"secret as a value", map[string]any{"tile": "fake", "values": map[string]string{"host": "h", "password": "x"}}},
		{"value as a secret", map[string]any{"tile": "fake", "values": map[string]string{"host": "h"}, "secrets": map[string]string{"host": "x"}}},
		{"required missing", map[string]any{"tile": "fake", "values": map[string]string{}}},
		{"int not a number", map[string]any{"tile": "fake", "values": map[string]string{"host": "h", "port": "5432; x"}}},
		{"enum not an option", map[string]any{"tile": "fake", "values": map[string]string{"host": "h", "mode": "other"}}},
		{"bad env", map[string]any{"tile": "fake", "env": "prod", "values": map[string]string{"host": "h"}}},
		// Colours are names from a fixed palette, never CSS, so a profile cannot inject styles.
		{"bad color", map[string]any{"tile": "fake", "color": "#ff0000", "values": map[string]string{"host": "h"}}},
		{"css in color", map[string]any{"tile": "fake", "color": "red;background:url(x)", "values": map[string]string{"host": "h"}}},
		{"unknown key", map[string]any{"tile": "fake", "values": map[string]string{"host": "h"}, "dsn": "postgres://"}},
		{"rename from missing", map[string]any{"from": "ghost", "tile": "fake", "values": map[string]string{"host": "h"}}},
	}
	for _, c := range cases {
		var e map[string]any
		if code := f.call("PUT", "/api/profiles/x", c.body, &e); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", c.name, code, e)
		}
	}
	if code := f.call("PUT", "/api/profiles/bad%20name", map[string]any{"tile": "fake", "values": map[string]string{"host": "h"}}, nil); code != http.StatusBadRequest {
		t.Errorf("bad name: %d", code)
	}
}

type nodeOut struct {
	Ref         []map[string]string `json:"ref"`
	Kind        string              `json:"kind"`
	Label       string              `json:"label"`
	HasChildren bool                `json:"hasChildren"`
	Browsable   bool                `json:"browsable"`
	Detail      string              `json:"detail"`
}

type treeOut struct {
	Nodes []nodeOut `json:"nodes"`
	Next  string    `json:"next"`
}

func TestTreePages(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	var root treeOut
	if code := f.call("POST", "/api/conns/dev/tree", map[string]any{"ref": []any{}}, &root); code != 200 || len(root.Nodes) != 1 || !root.Nodes[0].HasChildren {
		t.Fatalf("%d %+v", code, root)
	}
	var page treeOut
	f.call("POST", "/api/conns/dev/tree", map[string]any{"ref": root.Nodes[0].Ref}, &page)
	if len(page.Nodes) != 1 || page.Nodes[0].Label != "items" || page.Next != "page2" || len(page.Nodes[0].Ref) != 2 {
		t.Fatalf("%+v", page)
	}
	page = treeOut{}
	f.call("POST", "/api/conns/dev/tree", map[string]any{"ref": root.Nodes[0].Ref, "cursor": "page2"}, &page)
	if len(page.Nodes) != 1 || page.Nodes[0].Label != "report" || page.Next != "" {
		t.Fatalf("%+v", page)
	}
	if code := f.call("POST", "/api/conns/nope/tree", map[string]any{"ref": []any{}}, nil); code != http.StatusNotFound {
		t.Fatalf("unknown profile: %d", code)
	}
	page = treeOut{}
	f.call("POST", "/api/conns/dev/tree", map[string]any{"ref": append(root.Nodes[0].Ref, map[string]string{"kind": "function", "name": "f(int)"})}, &page)
	if len(page.Nodes) != 1 || page.Nodes[0].Detail != "int" {
		t.Fatalf("detail lost: %+v", page)
	}
}

func TestKeys(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	var k struct {
		Primary []string `json:"primary"`
		Foreign []struct {
			Name         string              `json:"name"`
			Fields       []string            `json:"fields"`
			Target       []map[string]string `json:"target"`
			TargetFields []string            `json:"targetFields"`
		} `json:"foreign"`
	}
	if code := f.call("POST", "/api/conns/dev/keys", map[string]any{"ref": items}, &k); code != 200 {
		t.Fatalf("keys: %d", code)
	}
	if len(k.Primary) != 1 || k.Primary[0] != "id" || len(k.Foreign) != 1 {
		t.Fatalf("keys = %+v", k)
	}
	fk := k.Foreign[0]
	if fk.Name != "items_name_fk" || fk.Fields[0] != "name" || fk.TargetFields[0] != "label" || len(fk.Target) != 2 || fk.Target[1]["name"] != "report" || fk.Target[1]["kind"] != "view" {
		t.Fatalf("foreign key = %+v", fk)
	}
	// An object without keys still answers with empty lists, never null.
	var raw map[string]any
	f.call("POST", "/api/conns/dev/keys", map[string]any{"ref": []map[string]string{{"kind": "db", "name": "0"}}}, &raw)
	if p, ok := raw["primary"].([]any); !ok || len(p) != 0 {
		t.Fatalf("empty keys = %v", raw)
	}
	if code := f.call("POST", "/api/conns/nope/keys", map[string]any{"ref": items}, nil); code != http.StatusNotFound {
		t.Fatalf("unknown profile: %d", code)
	}
}

var items = []map[string]string{{"kind": "schema", "name": "app"}, {"kind": "table", "name": "items"}}

type browseOut struct {
	Layout struct {
		Fields   []fieldOut `json:"fields"`
		Key      []string   `json:"key"`
		Note     string     `json:"note"`
		Estimate int64      `json:"estimate"`
		Shape    string     `json:"shape"`
	} `json:"layout"`
	Fields []fieldOut `json:"fields"`
	Rows   [][]any    `json:"rows"`
	More   bool       `json:"more"`
	Cursor string     `json:"cursor"`
	Error  string     `json:"error"`
}

func TestBrowseCursorPages(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	keys := []map[string]string{{"kind": "db", "name": "0"}, {"kind": "keys", "name": "keys"}}
	var got []any
	cursor := ""
	for page := 0; ; page++ {
		var b browseOut
		if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": keys, "limit": 100, "cursor": cursor}, &b); code != 200 {
			t.Fatalf("%d %+v", code, b)
		}
		if b.Layout.Shape != "keyvalue" {
			t.Fatalf("shape = %q", b.Layout.Shape)
		}
		for _, r := range b.Rows {
			got = append(got, r[0])
		}
		// Pages are short (3 of 100 asked), yet more follow until the cursor runs out.
		if !b.More {
			if b.Cursor != "" {
				t.Fatal("no more pages but a cursor")
			}
			break
		}
		cursor = b.Cursor
		if page > 100 {
			t.Fatal("cursor never ended")
		}
	}
	if len(got) != 250 || got[249] != "250" {
		t.Fatalf("keys = %v", got)
	}
}

func TestBrowsePages(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	var b browseOut
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": items, "limit": 100}, &b); code != 200 {
		t.Fatalf("%d %+v", code, b)
	}
	if len(b.Rows) != 100 || b.Rows[0][0] != "1" || b.Layout.Key[0] != "id" || b.Layout.Estimate != 1000 || b.Fields[0].Kind != "int" {
		t.Fatalf("%+v", b.Layout)
	}
	after := b.Rows[99]
	b = browseOut{}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": items, "limit": 100, "after": after}, &b); code != 200 || b.Rows[0][0] != "101" {
		t.Fatalf("page 2: %d %v", code, b.Rows[:1])
	}
	if !f.db.ran("LIMIT 100") {
		t.Fatal("limit not passed")
	}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": items, "limit": 100,
		"sort":   []map[string]any{{"field": "name", "desc": true}},
		"filter": []map[string]any{{"field": "name", "op": "~", "value": "1"}}}, &b); code != 200 {
		t.Fatalf("sort and filter: %d %s", code, b.Error)
	}
	if !f.db.ran(`"name" DESC`) || !f.db.ran("LIKE") {
		t.Fatalf("executed %q", f.db.executed)
	}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": items, "sort": []map[string]any{{"field": "x; DROP"}}}, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", code)
	}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": items, "filter": []map[string]any{{"field": "name", "op": "LIKE"}}}, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown op: %d", code)
	}
	b = browseOut{}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": items, "limit": 1_000_000}, &b); code != 200 || len(b.Rows) != 250 || !f.db.ran("LIMIT 1000") {
		t.Fatalf("limit cap: %d %d", code, len(b.Rows))
	}
}

// A tile may select a column as text to show the server's own form; the layout's kind still holds.
func TestBrowseFieldKindsFollowLayout(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	var b browseOut
	ref := []map[string]string{{"kind": "schema", "name": "app"}, {"kind": "table", "name": "floats"}}
	if code := f.call("POST", "/api/conns/dev/browse", map[string]any{"ref": ref}, &b); code != 200 {
		t.Fatalf("%d %+v", code, b)
	}
	if len(b.Fields) != 2 || b.Fields[0].Kind != "int" || b.Fields[1].Kind != "float" {
		t.Fatalf("fields = %+v", b.Fields)
	}
}

func TestExecStreams(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	code, evs, _ := f.exec("dev", "t1", "SELECT * FROM items; SELECT 2")
	if code != 200 {
		t.Fatal(code)
	}
	var rows int
	var kinds []string
	for _, ev := range evs {
		kinds = append(kinds, ev.T)
		if ev.T == "rows" && ev.Stmt == 0 {
			rows += len(ev.Rows)
		}
	}
	got := strings.Join(kinds, " ")
	if !strings.HasPrefix(got, "schema rows rows rows done schema") || !strings.HasSuffix(got, "done end") || rows != 250 {
		t.Fatalf("events %s, rows %d", got, rows)
	}
	if evs[0].Fields[0].Name != "id" || evs[0].Fields[0].Kind != "int" || evs[1].Rows[0][0] != "1" {
		t.Fatalf("%+v %+v", evs[0], evs[1])
	}
}

func TestExecCapsRows(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.s.maxRows = 150
	f.login()
	_, evs, _ := f.exec("dev", "t1", "SELECT * FROM items; SELECT 2")
	rows, truncated := 0, 0
	for _, ev := range evs {
		if ev.T == "rows" && ev.Stmt == 0 {
			rows += len(ev.Rows)
		}
		if ev.T == "truncated" {
			truncated++
		}
	}
	if rows != 150 || truncated != 2 {
		t.Fatalf("rows %d, truncated %d", rows, truncated)
	}
}

func TestExecBytesAreLossless(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	_, evs, _ := f.exec("dev", "t1", "BYTES")
	if len(evs) < 2 || evs[1].T != "rows" {
		t.Fatalf("%+v", evs)
	}
	cell, ok := evs[1].Rows[0][0].(map[string]any)
	if !ok || cell["b64"] != "/wA=" || evs[1].Rows[1][0] != nil {
		t.Fatalf("%#v", evs[1].Rows)
	}
}

func TestExecConfirmation(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"}, store.Profile{Name: "ro", ReadOnly: true})
	f.login()
	code, _, e := f.exec("dev", "t1", "SELECT 1; DROP TABLE items")
	if code != http.StatusConflict {
		t.Fatalf("drop: %d", code)
	}
	prompts, _ := e["prompts"].([]any)
	if len(prompts) != 1 || prompts[0].(map[string]any)["statement"] != "DROP TABLE items" {
		t.Fatalf("%v", e)
	}
	if f.db.ran("SELECT 1") {
		t.Fatal("ran part of a refused script")
	}
	if code, _, _ := f.exec("dev", "t1", "SELECT 1; DROP TABLE items", "DROP TABLE other"); code != http.StatusConflict {
		t.Fatalf("confirming another statement: %d", code)
	}
	if code, _, _ := f.exec("dev", "t1", "SELECT 1; DROP TABLE items", "DROP TABLE items"); code != 200 || !f.db.ran("DROP TABLE items") {
		t.Fatalf("confirmed: %d", code)
	}
	if code, _, e := f.exec("ro", "t1", "DROP TABLE items", "DROP TABLE items"); code != http.StatusForbidden {
		t.Fatalf("read-only: %d %v", code, e)
	}
}

func TestExecConsoleKeepsTransaction(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	_, evs, _ := f.exec("dev", "t1", "BEGIN")
	if last := evs[len(evs)-1]; last.T != "end" || !last.InTx {
		t.Fatalf("%+v", last)
	}
	_, evs, _ = f.exec("dev", "t2", "SELECT 1")
	if evs[len(evs)-1].InTx {
		t.Fatal("another tab shares the transaction")
	}
	_, evs, _ = f.exec("dev", "t1", "COMMIT")
	if evs[len(evs)-1].InTx {
		t.Fatal("commit left the transaction open")
	}
	if code := f.call("DELETE", "/api/conns/dev/tabs/t1", nil, nil); code != http.StatusNoContent {
		t.Fatalf("close tab: %d", code)
	}
	_, evs, _ = f.exec("dev", "t1", "CREATE TABLE x (a int)")
	if !evs[len(evs)-1].DDL {
		t.Fatal("DDL not reported, so the tree would not refresh")
	}
}

func TestExecManualCommitAfterCancel(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	inTx := func(tab string) bool {
		var out struct {
			InTx bool `json:"inTx"`
		}
		if code := f.call("GET", "/api/conns/dev/tabs/"+tab, nil, &out); code != 200 {
			t.Fatalf("tab state: %d", code)
		}
		return out.InTx
	}
	if inTx("t1") {
		t.Fatal("a tab that never ran has a transaction")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.s.Handler().ServeHTTP(httptest.NewRecorder(), f.request(ctx, "POST", "/api/conns/dev/exec",
			map[string]any{"tab": "t1", "sql": "INSERT INTO items VALUES (1); SELECT SLEEP(100)", "begin": "BEGIN"}))
		close(done)
	}()
	for !f.db.ran("SLEEP") {
		time.Sleep(5 * time.Millisecond)
	}
	// The state is asked for before the cancel has reached the server.
	time.AfterFunc(100*time.Millisecond, cancel)
	if !inTx("t1") {
		t.Fatal("the cancel hid the open transaction")
	}
	<-done
	_, evs, _ := f.execWith("dev", map[string]any{"tab": "t1", "sql": "SELECT 1", "begin": "BEGIN"})
	if last := evs[len(evs)-1]; !last.InTx {
		t.Fatalf("%+v", last)
	}
	if evs[0].Stmt != 0 {
		t.Fatalf("BEGIN took a statement number: %+v", evs)
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	begins := 0
	for _, s := range f.db.executed {
		if s == "BEGIN" {
			begins++
		}
	}
	if begins != 1 {
		t.Fatalf("BEGIN ran %d times, and a second one commits on MySQL", begins)
	}
}

// A changed connection takes effect in each tab at its next run, except in a tab with an open
// transaction, which keeps the old connection until the transaction ends and says so.
func TestChangedProfileTakesEffect(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev", Values: map[string]string{"host": "a"}})
	f.login()
	f.exec("dev", "idle", "SELECT 1")
	if _, evs, _ := f.execWith("dev", map[string]any{"tab": "tx", "sql": "INSERT INTO items VALUES (1)", "begin": "BEGIN"}); !evs[len(evs)-1].InTx {
		t.Fatalf("%+v", evs)
	}
	opens := f.db.openCount()

	save := map[string]any{"tile": "fake", "from": "dev", "values": map[string]string{"host": "b"}}
	if code := f.call("PUT", "/api/profiles/dev", save, nil); code != http.StatusOK {
		t.Fatalf("save: %d", code)
	}
	opens = f.db.openCount() // saving tries the new settings
	code, evs, _ := f.exec("dev", "idle", "SELECT 1")
	if code != http.StatusOK || f.db.openCount() != opens+1 || evs[len(evs)-1].Stale {
		t.Fatalf("an idle tab kept the old connection: %d, opens %d of %d, %+v", code, f.db.openCount(), opens+1, evs)
	}
	opens++

	_, evs, _ = f.exec("dev", "tx", "SELECT 1")
	if last := evs[len(evs)-1]; !last.InTx || !last.Stale || f.db.openCount() != opens {
		t.Fatalf("a tab in a transaction must keep it and say it uses the old settings: %+v", last)
	}
	_, evs, _ = f.exec("dev", "tx", "COMMIT")
	if last := evs[len(evs)-1]; last.InTx || !last.Stale {
		t.Fatalf("%+v", last)
	}
	_, evs, _ = f.exec("dev", "tx", "SELECT 1")
	if last := evs[len(evs)-1]; last.Stale {
		t.Fatalf("after its transaction the tab must move to the new settings: %+v", last)
	}

	// Deleted and created again, the connection's tabs get the new one.
	opens = f.db.openCount()
	if code := f.call("DELETE", "/api/profiles/dev", nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if code := f.call("PUT", "/api/profiles/dev", map[string]any{"tile": "fake", "values": map[string]string{"host": "c"}}, nil); code != http.StatusOK {
		t.Fatalf("create: %d", code)
	}
	opens = f.db.openCount()
	if _, evs, _ := f.exec("dev", "idle", "SELECT 1"); f.db.openCount() != opens+1 || evs[len(evs)-1].Stale {
		t.Fatalf("a recreated connection reused the old one: %+v", evs)
	}
}

// When the connection under a tab ends, as when its plugin crashes, the tab is told its session
// was lost, and the next run starts again on a new connection.
func TestLostConnectionSaysSo(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	if _, evs, _ := f.execWith("dev", map[string]any{"tab": "t1", "sql": "INSERT INTO items VALUES (1)", "begin": "BEGIN"}); !evs[len(evs)-1].InTx {
		t.Fatalf("%+v", evs)
	}
	f.db.crash()
	var state map[string]bool
	if f.call("GET", "/api/conns/dev/tabs/t1", nil, &state); state["inTx"] {
		t.Fatal("a lost session has no transaction")
	}
	code, _, e := f.exec("dev", "t1", "SELECT 1")
	if code != http.StatusConflict || e["code"] != "lost" || !strings.Contains(e["error"].(string), "lost") {
		t.Fatalf("%d %v", code, e)
	}
	opens := f.db.openCount()
	code, evs, _ := f.exec("dev", "t1", "SELECT 1")
	if code != http.StatusOK || evs[len(evs)-1].InTx || f.db.openCount() != opens+1 {
		t.Fatalf("the next run must start on a new connection: %d %+v", code, evs)
	}
	// Tree requests, which share the connection, move on too.
	f.db.crash()
	if code := f.call("POST", "/api/conns/dev/tree", map[string]any{}, nil); code != http.StatusOK {
		t.Fatalf("tree after a crash: %d", code)
	}
}

func TestExecOnClosedTab(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	f.exec("dev", "t1", "SELECT 1")
	f.s.api.mu.Lock()
	for _, c := range f.s.api.consoles {
		c.closed = true // closed after a request found it
	}
	f.s.api.mu.Unlock()
	if code, _, _ := f.exec("dev", "t1", "SELECT 1"); code != http.StatusConflict {
		t.Fatalf("ran on a closed tab: %d", code)
	}
}

func TestExecConnectFailure(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	f.db.failOpen = true
	code, _, e := f.exec("dev", "t1", "SELECT 1")
	if code != http.StatusBadGateway || e["error"] == "" {
		t.Fatalf("%d %v", code, e)
	}
}

func TestExecCancelStopsTheServer(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.s.Handler().ServeHTTP(httptest.NewRecorder(), f.request(ctx, "POST", "/api/conns/dev/exec", map[string]any{"tab": "t1", "sql": "SELECT SLEEP(100)"}))
		close(done)
	}()
	for !f.db.ran("SLEEP") {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("exec did not stop")
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if !f.db.stopped {
		t.Fatal("the statement kept running")
	}
}

func TestExecBusyTab(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.s.Handler().ServeHTTP(httptest.NewRecorder(), f.request(ctx, "POST", "/api/conns/dev/exec", map[string]any{"tab": "t1", "sql": "SELECT SLEEP(100)"}))
		close(done)
	}()
	for !f.db.ran("SLEEP") {
		time.Sleep(5 * time.Millisecond)
	}
	if code, _, _ := f.exec("dev", "t1", "SELECT 1"); code != http.StatusConflict {
		t.Fatalf("busy tab: %d", code)
	}
	cancel()
	<-done
}

type planOut struct {
	ID    string `json:"id"`
	Steps []struct {
		Preview    string `json:"preview"`
		ExpectRows int64  `json:"expectRows"`
	} `json:"steps"`
	Atomic bool   `json:"atomic"`
	Error  string `json:"error"`
	Code   string `json:"code"`
}

func editItems(name string) map[string]any {
	return map[string]any{"ref": items, "changes": []map[string]any{{
		"key": []any{"1"}, "old": map[string]any{"name": "name1"}, "set": map[string]any{"name": name},
	}}}
}

func TestPlanAndApply(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	var p planOut
	if code := f.call("POST", "/api/conns/dev/plan", editItems("renamed"), &p); code != 200 || len(p.Steps) != 1 || p.ID == "" || !p.Atomic {
		t.Fatalf("%d %+v", code, p)
	}
	if !strings.Contains(p.Steps[0].Preview, "'renamed'") || p.Steps[0].ExpectRows != 1 {
		t.Fatalf("preview %+v", p.Steps)
	}
	if f.db.ran("UPDATE") {
		t.Fatal("planning ran the update")
	}
	if code := f.call("POST", "/api/conns/dev/apply", map[string]any{"id": p.ID}, nil); code != http.StatusNoContent {
		t.Fatalf("apply: %d", code)
	}
	if f.db.rows[0][1] != "renamed" {
		t.Fatalf("row %v", f.db.rows[0])
	}
	if code := f.call("POST", "/api/conns/dev/apply", map[string]any{"id": p.ID}, nil); code != http.StatusNotFound {
		t.Fatalf("applied twice: %d", code)
	}
}

func TestApplyConflict(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	f.db.conflict = true
	var p planOut
	f.call("POST", "/api/conns/dev/plan", editItems("x"), &p)
	var e planOut
	if code := f.call("POST", "/api/conns/dev/apply", map[string]any{"id": p.ID}, &e); code != http.StatusConflict || e.Code != "conflict" {
		t.Fatalf("%d %+v", code, e)
	}
	if !f.db.ran("ROLLBACK") {
		t.Fatal("no rollback")
	}
}

func TestApplyOnProductionNeedsConfirm(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "prod", Env: "production"})
	f.login()
	var p planOut
	f.call("POST", "/api/conns/prod/plan", editItems("x"), &p)
	var e planOut
	if code := f.call("POST", "/api/conns/prod/apply", map[string]any{"id": p.ID}, &e); code != http.StatusConflict || e.Code != "confirm" {
		t.Fatalf("%d %+v", code, e)
	}
	if code := f.call("POST", "/api/conns/prod/apply", map[string]any{"id": p.ID, "confirm": true}, nil); code != http.StatusNoContent {
		t.Fatalf("confirmed: %d", code)
	}
}

func TestPlanBelongsToItsProfile(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"}, store.Profile{Name: "other"})
	f.login()
	var p planOut
	f.call("POST", "/api/conns/dev/plan", editItems("x"), &p)
	if code := f.call("POST", "/api/conns/other/apply", map[string]any{"id": p.ID}, nil); code != http.StatusNotFound {
		t.Fatalf("%d", code)
	}
}

func TestPlanRefusesTableWithoutKey(t *testing.T) {
	f := newFixture(t, store.Profile{Name: "dev"})
	f.login()
	body := editItems("x")
	body["ref"] = []map[string]string{{"kind": "schema", "name": "app"}, {"kind": "view", "name": "report"}}
	if code := f.call("POST", "/api/conns/dev/plan", body, nil); code != http.StatusBadRequest {
		t.Fatalf("%d", code)
	}
}

func TestFileFieldsOnlyOnLoopback(t *testing.T) {
	body := map[string]any{"tile": "fake", "values": map[string]string{"host": "h", "ca": "/etc/ssl/ca.pem"}}
	local := newFixture(t)
	local.login()
	if code := local.call("PUT", "/api/profiles/x", body, nil); code != 200 {
		t.Fatalf("loopback: %d", code)
	}
	remote := newFixtureAt(t, Config{Addr: "0.0.0.0:0", BehindProxy: true, AllowedHosts: []string{"127.0.0.1"}})
	remote.login()
	var e map[string]any
	if code := remote.call("PUT", "/api/profiles/x", body, &e); code != http.StatusBadRequest {
		t.Fatalf("remote: %d %v", code, e)
	}
}

// A layout may leave field kinds unset, as the SQL tiles do; values must still be values.
func TestCellValueWithoutKindIsNotNull(t *testing.T) {
	var unset tile.ValueKind
	if v := (Cell{Text: "2"}).value(unset); v.Kind == tile.KindNull || string(v.Raw) != "2" {
		t.Fatalf("%+v", v)
	}
	if v := (Cell{Text: ""}).value(unset); v.Kind == tile.KindNull {
		t.Fatal("empty string became NULL")
	}
	if v := (Cell{Null: true}).value(tile.KindText); v.Kind != tile.KindNull {
		t.Fatal("null lost")
	}
}

func TestVersion(t *testing.T) {
	f := newFixtureAt(t, Config{Version: "1.2.3"})
	if code := f.call("GET", "/api/version", nil, nil); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("version before login: %d", code)
	}
	f.login()
	var v struct{ Version string }
	if code := f.call("GET", "/api/version", nil, &v); code != 200 || v.Version != "1.2.3" {
		t.Fatalf("%d %+v", code, v)
	}
}

// A new or renamed connection never replaces another of the same name, nor takes its password.
func TestProfileNameTaken(t *testing.T) {
	f := newFixture(t)
	f.login()
	for name, pw := range map[string]string{"a": "pa", "b": "pb"} {
		body := map[string]any{"tile": "fake", "values": map[string]string{"host": name}, "secrets": map[string]string{"password": pw}}
		if code := f.call("PUT", "/api/profiles/"+name, body, nil); code != 200 {
			t.Fatalf("save %s: %d", name, code)
		}
	}
	var refused struct{ Error string }
	for what, body := range map[string]map[string]any{
		"new":    {"tile": "fake", "values": map[string]string{"host": "evil"}},
		"rename": {"from": "b", "tile": "fake", "values": map[string]string{"host": "b"}},
	} {
		if code := f.call("PUT", "/api/profiles/a", body, &refused); code != http.StatusBadRequest || !strings.Contains(refused.Error, "already exists") {
			t.Fatalf("%s: %d %+v", what, code, refused)
		}
	}
	var list []profileOut
	f.call("GET", "/api/profiles", nil, &list)
	if len(list) != 2 || list[0].Values["host"] != "a" || list[1].Values["host"] != "b" {
		t.Fatalf("profiles changed: %+v", list)
	}
	for name, pw := range map[string]string{"a": "pa", "b": "pb"} {
		if conn, err := f.e.Open(t.Context(), name); err != nil || f.db.password != pw {
			t.Fatalf("%s: password %q, %v", name, f.db.password, err)
		} else {
			conn.Close()
		}
	}
}
