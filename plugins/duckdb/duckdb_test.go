package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/lang/sqlish"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
	"github.com/arunksoman/tessera/tile/tiletest"
)

// DuckDB needs no server, so the conformance suite runs with the unit tests.

func TestMain(m *testing.M) {
	tiletest.ServeIfChild(Tile{})
	os.Exit(m.Run())
}

func TestConformance(t *testing.T) { tiletest.Run(t, harness(t, Tile{})) }

// TestConformanceOutOfProcess runs the same suite with the tile behind the plugin protocol, as
// tess runs it.
func TestConformanceOutOfProcess(t *testing.T) { tiletest.Run(t, harness(t, tiletest.OutOfProcess(t))) }

func harness(t *testing.T, tl tile.Tile) tiletest.Harness {
	path := fixtureDB(t, "../../test/fixtures/duckdb.sql")
	return tiletest.Harness{
		BytesType:     "blob",
		NoCaseType:    func(*testing.T, tile.Session) string { return "VARCHAR COLLATE NOCASE" },
		Open:          func(t *testing.T) tile.Conn { return openPath(t, tl, path) },
		Schema:        tile.ObjectRef{}.Child("schema", "main"),
		GeneratedType: "INTEGER GENERATED ALWAYS AS (a * 2) VIRTUAL",
		ManyRowsSQL: func(n int) string {
			return `SELECT range, md5(range::VARCHAR) FROM range(` + strconv.Itoa(n) + `)`
		},
		// Runs until interrupted.
		SleepSQL: `SELECT count(*) FROM range(1000000000000)`,
		ArgMark:  "$1",
		Begin:    []string{"BEGIN", "BEGIN TRANSACTION READ ONLY"},
		LoseTx: func(t *testing.T, c tile.Conn, s tile.Session) {
			other, err := c.Session(context.Background(), tile.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			exec(t, s, `CREATE TABLE tt_tx (n int PRIMARY KEY)`)
			t.Cleanup(func() { exec(t, s, `DROP TABLE tt_tx`) })
			exec(t, s, "BEGIN")
			exec(t, s, `INSERT INTO tt_tx VALUES (1)`)
			exec(t, other, `INSERT INTO tt_tx VALUES (1)`)
			if _, err := run(s, "COMMIT"); err == nil {
				t.Fatal("the commit did not fail")
			}
		},
		State: []tiletest.StateCheck{
			{Name: "setting", Set: `SET search_path = 'pg_catalog'`, Probe: `SELECT current_setting('search_path')`},
			{Name: "variable", Set: `SET VARIABLE tt_state = 7`, Probe: `SELECT getvariable('tt_state')`},
			{Name: "temporary table", Set: `CREATE TEMP TABLE tt_state AS SELECT 1 AS n`, Probe: `SELECT n FROM tt_state`},
		},
		HostileTable: func(t *testing.T, s tile.Session) string {
			name := "we\"ird`; DROP TABLE orders;--'x]"
			quoted := `"we""ird` + "`" + `; DROP TABLE orders;--'x]"`
			exec(t, s, `CREATE TABLE `+quoted+` (id int)`)
			t.Cleanup(func() { exec(t, s, `DROP TABLE IF EXISTS `+quoted) })
			return name
		},
	}
}

// fixtureDB creates a database in a temporary directory from the scripts given.
func fixtureDB(t *testing.T, scripts ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.duckdb")
	c, err := Tile{}.Open(context.Background(), tile.ConnConfig{Values: map[string]string{"path": path, "create": "true"}}, tile.Env{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s, err := c.Session(context.Background(), tile.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, script := range scripts {
		b, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		for _, sp := range sqlish.DuckDB.Split(text) {
			exec(t, s, text[sp.Start:sp.End])
		}
	}
	return path
}

func open(t *testing.T, tl tile.Tile, values map[string]string) (tile.Conn, error) {
	t.Helper()
	c, err := tl.Open(context.Background(), tile.ConnConfig{Values: values}, tile.Env{})
	if err == nil {
		t.Cleanup(func() { c.Close() })
	}
	return c, err
}

func openPath(t *testing.T, tl tile.Tile, path string) tile.Conn {
	t.Helper()
	c, err := open(t, tl, map[string]string{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newSession(t *testing.T, c tile.Conn) tile.Session {
	t.Helper()
	s, err := c.Session(context.Background(), tile.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

type result struct {
	fields []tile.Field
	rows   [][]tile.Value
	done   *tile.ResultSummary
}

func run(s tile.Session, text string, args ...tile.Value) (result, error) {
	var out result
	st, err := s.Execute(context.Background(), tile.Request{Text: text, Args: args})
	if err != nil {
		return out, err
	}
	defer st.Close()
	for {
		f, err := st.Next(context.Background())
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		switch {
		case f.Schema != nil:
			out.fields = f.Schema.Fields
		case f.Batch != nil:
			w := len(out.fields)
			for r := range f.Batch.Rows {
				row := make([]tile.Value, w)
				for c := range w {
					v := f.Batch.Cells[r*w+c]
					row[c] = tile.Value{Kind: v.Kind, Raw: append([]byte(nil), v.Raw...)}
				}
				out.rows = append(out.rows, row)
			}
		case f.Done != nil:
			out.done = f.Done
		}
	}
}

func exec(t *testing.T, s tile.Session, text string, args ...tile.Value) result {
	t.Helper()
	r, err := run(s, text, args...)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return r
}

func texts(row []tile.Value) []string {
	out := make([]string, len(row))
	for i, v := range row {
		out[i] = string(v.Raw)
	}
	return out
}

func TestOpenNeedsAnExistingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.duckdb")
	if _, err := open(t, Tile{}, map[string]string{"path": missing}); err == nil {
		t.Fatal("opened a missing file")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("a failed open created the file: %v", err)
	}
}

// No path, or :memory:, opens an in-memory database. Its sessions share it, so a table made in
// one is there in the next, but two connections never share one, and it keeps the lockdown.
func TestInMemory(t *testing.T) {
	for _, path := range []string{"", "  ", ":memory:"} {
		c, err := open(t, Tile{}, map[string]string{"path": path})
		if err != nil {
			t.Fatalf("path %q: %v", path, err)
		}
		s := newSession(t, c)
		exec(t, s, `CREATE TABLE kept (a INT)`)
		exec(t, s, `INSERT INTO kept VALUES (1)`)
		s.Close()
		if r := exec(t, newSession(t, c), `SELECT a FROM kept`); len(r.rows) != 1 {
			t.Fatalf("path %q: the table did not outlive its session", path)
		}
		other, err := open(t, Tile{}, map[string]string{"path": path})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run(newSession(t, other), `SELECT a FROM kept`); err == nil {
			t.Fatalf("path %q: two connections share one in-memory database", path)
		}
		if _, err := run(newSession(t, c), `COPY (SELECT 1) TO '`+filepath.ToSlash(filepath.Join(t.TempDir(), "out.csv"))+`'`); err == nil {
			t.Fatalf("path %q: wrote a file without external access", path)
		}
	}
}

// A path is a file name, never one with settings of its own.
func TestPathCannotAddSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.duckdb?enable_external_access=true")
	if _, err := open(t, Tile{}, map[string]string{"path": path, "create": "true"}); err == nil {
		t.Fatal("opened a path holding settings")
	}
}

// SQL reaches no other file unless the profile allows it, and extensions never load on their
// own, so a view in an untrusted file cannot read local files or send data out.
func TestExternalAccess(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.csv")
	if err := os.WriteFile(other, []byte("a\n1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	db := fixtureDB(t)
	read := `SELECT * FROM read_csv('` + filepath.ToSlash(other) + `')`

	// DuckDB opens a file once per process, with one set of settings, so this closes before the
	// file is opened again with external access.
	locked := openPath(t, Tile{}, db)
	s := newSession(t, locked)
	for _, stmt := range []string{read, `COPY (SELECT 1) TO '` + filepath.ToSlash(filepath.Join(dir, "out.csv")) + `'`,
		`ATTACH '` + filepath.ToSlash(filepath.Join(dir, "x.duckdb")) + `' AS x`, `SET enable_external_access = true`} {
		if _, err := run(s, stmt); err == nil {
			t.Errorf("ran without external access: %s", stmt)
		}
	}
	for _, setting := range []string{"autoinstall_known_extensions", "autoload_known_extensions", "allow_community_extensions"} {
		if got := texts(exec(t, s, `SELECT current_setting('`+setting+`')`).rows[0])[0]; got != "false" {
			t.Errorf("%s = %s", setting, got)
		}
	}
	s.Close()
	locked.Close()

	c, err := open(t, Tile{}, map[string]string{"path": db, "external": "true"})
	if err != nil {
		t.Fatal(err)
	}
	if r := exec(t, newSession(t, c), read); len(r.rows) != 1 {
		t.Fatalf("external read returned %d rows", len(r.rows))
	}
}

func TestValues(t *testing.T) {
	s := newSession(t, openPath(t, Tile{}, fixtureDB(t)))
	r := exec(t, s, `SELECT 170141183460469231731687303715884105727::HUGEINT, 18446744073709551615::UBIGINT, -7::TINYINT,
		1.50::DECIMAL(10,2), -0.05::DECIMAL(10,3), 0.1::DOUBLE, true, '\x00\xff'::BLOB, 'x',
		DATE '2020-01-02', TIME '01:02:03.5', TIMESTAMP '2020-01-02 03:04:05.123456',
		INTERVAL '14 months 3 days 4 hours', '9b4a6f1e-3c2d-4e5f-8a7b-1c2d3e4f5a6b'::UUID,
		[1, 2], {'a': 1.25::DECIMAL(5,2), 'b': [true]}, MAP {'k': 1}, NULL`)
	want := []string{"170141183460469231731687303715884105727", "18446744073709551615", "-7",
		"1.50", "-0.050", "0.1", "true", "\x00\xff", "x",
		"2020-01-02", "01:02:03.5", "2020-01-02 03:04:05.123456",
		"1 year 2 months 3 days 04:00:00", "9b4a6f1e-3c2d-4e5f-8a7b-1c2d3e4f5a6b",
		"[1,2]", `{"a":1.25,"b":[true]}`, `{"k":1}`, ""}
	if got := texts(r.rows[0]); !slices.Equal(got, want) {
		t.Fatalf("values =\n%q\nwant\n%q", got, want)
	}
	kinds := []tile.ValueKind{tile.KindInt, tile.KindInt, tile.KindInt, tile.KindDecimal, tile.KindDecimal, tile.KindFloat,
		tile.KindBool, tile.KindBytes, tile.KindText, tile.KindTime, tile.KindTime, tile.KindTime, tile.KindOther, tile.KindOther,
		tile.KindJSON, tile.KindJSON, tile.KindJSON, tile.KindNull}
	for i, v := range r.rows[0] {
		if v.Kind != kinds[i] {
			t.Errorf("column %d (%s): kind %d, want %d", i, r.fields[i].NativeType, v.Kind, kinds[i])
		}
	}
}

// Every statement that is not a query ends without a result, and writes report their count.
func TestCommands(t *testing.T) {
	s := newSession(t, openPath(t, Tile{}, fixtureDB(t)))
	for _, c := range []struct {
		stmt     string
		affected int64
		has      bool
	}{
		{`CREATE TABLE c (id INT, "Count" BIGINT)`, 0, false},
		{`INSERT INTO c VALUES (1, 5), (2, 6)`, 2, true},
		{`BEGIN`, 0, false},
		{`UPDATE c SET id = id WHERE id = 99`, 0, true},
		{`DELETE FROM c WHERE id = 2`, 1, true},
		{`COMMIT`, 0, false},
		{`CREATE TABLE c2 AS SELECT * FROM c`, 1, true},
		{`SET threads = 2`, 0, false},
	} {
		r := exec(t, s, c.stmt)
		if r.fields != nil || r.done == nil || r.done.HasAffected != c.has || r.done.RowsAffected != c.affected {
			t.Errorf("%s: fields %v, done %+v", c.stmt, r.fields, r.done)
		}
	}
	// A query whose only column is named Count still returns its rows.
	if r := exec(t, s, `SELECT "Count" FROM c`); len(r.rows) != 1 || texts(r.rows[0])[0] != "5" {
		t.Fatalf("rows = %v", r.rows)
	}
	if r := exec(t, s, `UPDATE c SET id = 3 RETURNING id`); len(r.rows) != 1 || texts(r.rows[0])[0] != "3" {
		t.Fatalf("RETURNING rows = %v", r.rows)
	}
}

// Browsing reads every type whose text the tile does not render exactly as DuckDB's text, so an
// edit's guard on it matches what was shown.
func TestBrowseGuardsMatchInexactTypes(t *testing.T) {
	c := openPath(t, Tile{}, fixtureDB(t))
	s := newSession(t, c)
	exec(t, s, `CREATE TABLE g (id INT PRIMARY KEY, ts TIMESTAMPTZ, f DOUBLE, iv INTERVAL, j JSON, l INT[], label VARCHAR)`)
	exec(t, s, `INSERT INTO g VALUES (1, '2020-01-02 03:04:05.5+05:30', 1e300, INTERVAL 90 MINUTE, '{"n": 12345678901234567890}', [1, 2], 'x')`)
	ref := tile.ObjectRef{}.Child("schema", "main").Child("table", "g")
	b := c.(tile.Browser)
	l, err := b.Layout(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	req, err := b.BrowseRequest(ref, l, tile.BrowseQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	row := exec(t, s, req.Text, req.Args...).rows[0]
	if got := string(row[4].Raw); got != `{"n": 12345678901234567890}` {
		t.Fatalf("browsed JSON = %s", got)
	}
	old := map[string]tile.Value{}
	set := map[string]tile.Value{}
	for i, f := range l.Fields[1:6] {
		old[f.Name] = row[i+1]
		set[f.Name] = row[i+1]
	}
	old["label"], set["label"] = tile.Text("x"), tile.Text("y")
	p, err := c.(tile.Editor).Plan(ref, l, tile.ChangeSet{Changes: []tile.Change{{Key: []tile.Value{row[0]}, Old: old, Set: set}}})
	if err != nil {
		t.Fatal(err)
	}
	st := p.Steps[0]
	if r := exec(t, s, st.Request.Text, st.Request.Args...); r.done == nil || r.done.RowsAffected != 1 {
		t.Fatalf("guard matched %+v\n%s", r.done, st.Preview)
	}
}

func TestLoader(t *testing.T) {
	c := openPath(t, Tile{}, fixtureDB(t))
	s := newSession(t, c)
	exec(t, s, `CREATE TABLE ld (id INT PRIMARY KEY, name VARCHAR, data BLOB)`)
	ref := tile.ObjectRef{}.Child("schema", "main").Child("table", "ld")
	fields := []string{"id", "name", "data"}
	l := c.(tile.Loader)
	p, err := l.InsertPlan(ref, fields, [][]tile.Value{{tile.Text("1"), tile.Text("a"), {Kind: tile.KindBytes, Raw: []byte{0, 0xff}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range p.Steps {
		exec(t, s, st.Request.Text, st.Request.Args...)
	}
	script, err := l.InsertScript(ref, fields, [][]tile.Value{{{Kind: tile.KindInt, Raw: []byte("2")}, tile.Text(`it's a\b`), {Kind: tile.KindBytes, Raw: []byte{1}}}})
	if err != nil {
		t.Fatal(err)
	}
	exec(t, s, strings.TrimRight(script, ";\n"))
	r := exec(t, s, `SELECT name, data FROM ld ORDER BY id`)
	if got := [][]string{texts(r.rows[0]), texts(r.rows[1])}; !slices.Equal(got[0], []string{"a", "\x00\xff"}) || !slices.Equal(got[1], []string{`it's a\b`, "\x01"}) {
		t.Fatalf("loaded %q", got)
	}
}

func TestSessionStateDoesNotLeak(t *testing.T) {
	c := openPath(t, Tile{}, fixtureDB(t))
	s, err := c.Session(context.Background(), tile.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	exec(t, s, `CREATE TEMP TABLE leak (a INT)`)
	exec(t, s, `SET threads = 1`)
	s.Close()
	for range 3 {
		s := newSession(t, c)
		if _, err := run(s, `SELECT * FROM leak`); err == nil {
			t.Fatal("a temporary table outlived its session")
		}
	}
}

// JSON leaves as the stored text: integers past 2^53, key order, duplicate keys, and number
// spelling would all be lost by decoding it.
func TestJSONIsExact(t *testing.T) {
	s := newSession(t, openPath(t, Tile{}, fixtureDB(t)))
	const doc = `{"z": 12345678901234567890, "a": 1.10, "a": 9007199254740993, "h": "x"}`
	const compact = `{"z":12345678901234567890,"a":1.10,"a":9007199254740993,"h":"x"}`
	exec(t, s, `CREATE TABLE j (doc JSON, l JSON[], st STRUCT(d JSON), m MAP(VARCHAR, JSON))`)
	exec(t, s, `INSERT INTO j VALUES ('`+doc+`', ['`+doc+`'::JSON, 'null'::JSON, NULL], {'d': '`+doc+`'::JSON}, MAP {'k': '`+doc+`'::JSON})`)
	r := exec(t, s, `SELECT doc, '9007199254740993'::JSON, '"text"'::JSON, 'null'::JSON, NULL::JSON, l, st, m FROM j`)
	want := []string{doc, "9007199254740993", `"text"`, "null", "", "[" + compact + ",null,null]", `{"d":` + compact + `}`, `{"k":` + compact + `}`}
	if got := texts(r.rows[0]); !slices.Equal(got, want) {
		t.Fatalf("json =\n%q\nwant\n%q", got, want)
	}
	for i, v := range r.rows[0] {
		if want := tile.KindJSON; i != 4 && v.Kind != want {
			t.Errorf("column %d: kind %d", i, v.Kind)
		}
	}
	if r.fields[0].NativeType != "JSON" || r.fields[0].Name != "doc" {
		t.Errorf("field = %+v", r.fields[0])
	}
	// However the statement is written, including one that writes, and runs once.
	for _, c := range []struct {
		stmt string
		args []tile.Value
		want string
	}{
		{stmt: `SELECT doc FROM j -- comment`, want: doc},
		{stmt: `SELECT doc FROM j;`, want: doc},
		{stmt: `FROM j SELECT doc`, want: doc},
		{stmt: `WITH x AS (SELECT doc AS d FROM j) SELECT d AS "a""b" FROM x`, want: doc},
		{stmt: `SELECT doc, doc FROM j`, want: doc},
		{stmt: `SELECT doc FROM j WHERE $1 = 'x'`, args: []tile.Value{tile.Text("x")}, want: doc},
		{stmt: `VALUES ('9007199254740993'::JSON)`, want: "9007199254740993"},
		{stmt: `INSERT INTO j (doc) VALUES ('9007199254740993') RETURNING doc`, want: "9007199254740993"},
		{stmt: `UPDATE j SET doc = '9007199254740995' WHERE doc = '9007199254740993' RETURNING doc`, want: "9007199254740995"},
		{stmt: `DELETE FROM j WHERE doc = '9007199254740995' RETURNING doc`, want: "9007199254740995"},
	} {
		if r, err := run(s, c.stmt, c.args...); err != nil || len(r.rows) != 1 || texts(r.rows[0])[0] != c.want {
			t.Errorf("%s: %v %v", c.stmt, err, r.rows)
		}
	}
	exec(t, s, `CREATE SEQUENCE once`)
	exec(t, s, `SELECT nextval('once'), doc FROM j`)
	if got := texts(exec(t, s, `SELECT nextval('once')`).rows[0])[0]; got != "2" {
		t.Errorf("a wrapped statement ran more than once: %s", got)
	}
	r = exec(t, s, `SELECT i, to_json(i) FROM range(300000) t(i) ORDER BY hash(i), i`)
	plain := exec(t, s, `SELECT i FROM range(300000) t(i) ORDER BY hash(i), i`)
	for i := range plain.rows {
		if string(r.rows[i][0].Raw) != string(plain.rows[i][0].Raw) {
			t.Fatalf("wrapping lost the order at row %d", i)
		}
	}
	// The same text inside a VARCHAR stays a string.
	if got := texts(exec(t, s, `SELECT ['1'], {'d': '{}'}`).rows[0]); !slices.Equal(got, []string{`["1"]`, `{"d":"{}"}`}) {
		t.Fatalf("strings = %q", got)
	}
}

// A host's file limit also covers DuckDB, whose profile could otherwise open SQL to every file.
func TestFileLimit(t *testing.T) {
	for _, tl := range []tile.Tile{Tile{}, tiletest.OutOfProcess(t)} {
		path := fixtureDB(t)
		for _, c := range []struct {
			values map[string]string
			dir    string
			ok     bool
		}{
			{map[string]string{"path": path}, "", true},
			{map[string]string{"path": path, "external": "true"}, "", false},
			{map[string]string{"external": "true"}, "", false},
			{map[string]string{}, "", true},
			{map[string]string{"path": ":memory:"}, t.TempDir(), true},
			{map[string]string{"path": path}, filepath.Dir(path), true},
			{map[string]string{"path": path}, t.TempDir(), false},
		} {
			c2, err := tl.Open(context.Background(), tile.ConnConfig{Values: c.values}, tile.Env{Files: &tile.FileLimit{Dir: c.dir}})
			if err == nil {
				c2.Close()
			}
			if (err == nil) != c.ok {
				t.Errorf("%v in %q: %v, want allowed %v", c.values, c.dir, err, c.ok)
			}
		}
	}
}

// DuckDB itself refuses writes in a read-only session, whatever the statements are.
func TestReadOnly(t *testing.T) {
	c, err := open(t, Tile{}, map[string]string{"path": fixtureDB(t), "external": "true"})
	if err != nil {
		t.Fatal(err)
	}
	w := newSession(t, c)
	exec(t, w, `CREATE TABLE ro (a INT)`)
	exec(t, w, `INSERT INTO ro VALUES (1)`)
	s, err := c.Session(context.Background(), tile.SessionOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other := filepath.ToSlash(filepath.Join(t.TempDir(), "other.duckdb"))
	writes := []string{`INSERT INTO ro VALUES (2)`, `UPDATE ro SET a = 3`, `DELETE FROM ro`, `DROP TABLE ro`, `CREATE TABLE ro2 (a INT)`,
		`EXPLAIN ANALYZE INSERT INTO ro VALUES (2)`, `WITH x AS (INSERT INTO ro VALUES (2) RETURNING a) SELECT a FROM x`,
		`COMMIT; INSERT INTO ro VALUES (2)`, `ROLLBACK; INSERT INTO ro VALUES (2)`, `SET access_mode = 'read_write'`}
	refuse := func(when string) {
		t.Helper()
		for _, stmt := range writes {
			if _, err := run(s, stmt); err == nil {
				t.Errorf("%s: ran %s", when, stmt)
			}
		}
		if got := texts(exec(t, w, `SELECT count(*), sum(a) FROM ro`).rows[0]); !slices.Equal(got, []string{"1", "1"}) {
			t.Fatalf("%s: table now holds %v", when, got)
		}
	}
	refuse("autocommit")
	for _, begin := range []string{`BEGIN`, `START TRANSACTION`} {
		for _, end := range []string{`COMMIT`, `ROLLBACK`, `END`, `ABORT`} {
			exec(t, s, begin)
			if _, err := run(s, `INSERT INTO ro VALUES (2)`); err == nil {
				t.Fatalf("%s: wrote", begin)
			}
			run(s, end)
			run(s, `ROLLBACK`)
			refuse("after " + begin + " " + end)
		}
	}
	run(s, `BEGIN TRANSACTION READ WRITE`)
	refuse("after asking for a writing transaction")
	run(s, `ROLLBACK`)
	// Reads still work, alone and in a transaction, and so do values.
	exec(t, s, `BEGIN`)
	if got := texts(exec(t, s, `SELECT a FROM ro`).rows[0])[0]; got != "1" {
		t.Fatalf("read %s", got)
	}
	exec(t, s, `COMMIT`)
	if got := texts(exec(t, s, `SELECT '9007199254740993'::JSON`).rows[0])[0]; got != "9007199254740993" {
		t.Fatalf("read %s", got)
	}
	// A transaction ended by a statement the language does not know ends is still noticed.
	for _, stmt := range []string{`PREPARE c AS COMMIT`, `EXECUTE c`, `CALL c()`} {
		exec(t, s, `BEGIN`)
		run(s, `PREPARE c AS COMMIT`)
		run(s, stmt)
		refuse("in a transaction after " + stmt)
		run(s, `ROLLBACK`)
	}
	// A prepared write and a write to an attached database are refused too.
	run(s, `PREPARE p AS INSERT INTO ro VALUES (2)`)
	if _, err := run(s, `EXECUTE p`); err == nil {
		t.Error("a prepared write ran")
	}
	run(s, `ATTACH '`+other+`' AS o`)
	if _, err := run(s, `CREATE TABLE o.t (a INT)`); err == nil {
		t.Error("wrote to an attached database")
	}
	// Closing a half-read result leaves the session usable.
	st, err := s.Execute(context.Background(), tile.Request{Text: `SELECT * FROM range(1000000)`})
	if err != nil {
		t.Fatal(err)
	}
	st.Next(context.Background())
	st.Close()
	refuse("after an early close")
	// Other sessions still write.
	exec(t, w, `INSERT INTO ro VALUES (2)`)
}

// History and audit come from the engine, which redacts with this plugin's language, so a
// password in an ATTACH connection string or a CREATE SECRET is never stored, nor is an error
// that quotes it.
func TestPasswordsStayOutOfHistory(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	vault, err := secrets.OpenVault(dir, make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveProfile(store.Profile{Name: "duck", Tile: Tile{}.Manifest().ID, Values: map[string]string{"path": ":memory:"}}, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	e := engine.New(st, vault, "tester", Tile{})
	c, err := e.Open(context.Background(), "duck")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, stmt := range []string{
		`ATTACH 'host=127.0.0.1 port=1 password=hunter2' AS pg (TYPE postgres)`,
		`ATTACH 'mysql:host=127.0.0.1 port=1 password=hunter2' AS m`,
		`CREATE SECRET s (TYPE s3, KEY_ID 'k', SECRET 'hunter2')`,
	} {
		c.Run(context.Background(), stmt, engine.RunOptions{Confirm: func(engine.Prompt) bool { return true }},
			func(int, tile.Frame) error { return nil })
	}
	h, err := st.History("duck", 10)
	if err != nil || len(h) != 3 {
		t.Fatalf("history = %+v, %v", h, err)
	}
	for _, entry := range h {
		if strings.Contains(entry.Statement, "hunter2") || strings.Contains(entry.Error, "hunter2") {
			t.Errorf("password stored: %+v", entry)
		}
	}
	if n, err := st.VerifyAudit(); err != nil || n != 3 {
		t.Fatalf("audit = %d, %v", n, err)
	}
}

// The store refuses field names that look like secrets, so a plain field named like one would
// make every DuckDB profile unsavable.
func TestFieldsAreNotRefusedAsSecrets(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := Tile{}.Manifest()
	for _, f := range m.ConnForm.Fields {
		if f.Type == "secret" {
			continue
		}
		p := store.Profile{Name: "x", Tile: m.ID, Values: map[string]string{f.Name: "v"}}
		if err := s.SaveProfile(p, store.SaveOptions{Replace: true}); err != nil {
			t.Errorf("field %q: %v", f.Name, err)
		}
	}
}
