package tiletest

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// bytesKey is the i-th key of tt_bytes. Keys sort in i order, and hold bytes that a text
// encoding would mangle: a NUL, a backslash before x, a quote, and invalid UTF-8.
func bytesKey(i int) tile.Value {
	return tile.Value{Kind: tile.KindBytes, Raw: []byte{byte(i), 0, '\\', 'x', '\'', 0xff}}
}

// testBytes checks that binary values arrive, bind, page, filter, edit, and export as their bytes.
func testBytes(t *testing.T, h Harness) {
	if h.BytesType == "" {
		t.Skip("no binary type")
	}
	c := h.Open(t)
	s := session(t, c, tile.SessionOptions{})
	exec := func(text string, args ...tile.Value) collected { return mustCollect(t, s, text, args...) }
	exec(`DROP TABLE IF EXISTS tt_bytes`)
	exec(`CREATE TABLE tt_bytes (k ` + h.BytesType + ` PRIMARY KEY, v ` + h.BytesType + `)`)
	t.Cleanup(func() { exec(`DROP TABLE IF EXISTS tt_bytes`) })
	const n = 10
	for i := range n {
		exec(`INSERT INTO tt_bytes (k, v) VALUES (`+h.ArgMark+`, `+strings.Replace(h.ArgMark, "1", "2", 1)+`)`, bytesKey(i), bytesKey(i))
	}
	value := func(k tile.Value) tile.Value {
		t.Helper()
		rows := exec(`SELECT v FROM tt_bytes WHERE k = `+h.ArgMark, k).rows
		if len(rows) != 1 {
			t.Fatalf("%d rows for key %x", len(rows), k.Raw)
		}
		return rows[0][0]
	}
	if v := value(bytesKey(3)); v.Kind != tile.KindBytes || !bytes.Equal(v.Raw, bytesKey(3).Raw) {
		t.Fatalf("read %v %x, want bytes %x", v.Kind, v.Raw, bytesKey(3).Raw)
	}

	ref := h.Schema.Child("table", "tt_bytes")
	l := layoutOf(t, c, ref)
	for _, f := range l.Fields {
		if f.Kind != tile.KindBytes {
			t.Fatalf("layout field %s is kind %d, want bytes, so imports can decode it", f.Name, f.Kind)
		}
	}
	rows := browseAll(t, c, s, ref, l, tile.BrowseQuery{})
	if len(rows) != n {
		t.Fatalf("paged %d rows, want %d", len(rows), n)
	}
	for i, r := range rows {
		if !bytes.Equal(r[0].Raw, bytesKey(i).Raw) {
			t.Fatalf("row %d key %x, want %x", i, r[0].Raw, bytesKey(i).Raw)
		}
	}
	if got := browseAll(t, c, s, ref, l, tile.BrowseQuery{Filter: []tile.Condition{{Field: "k", Op: tile.OpEq, Value: bytesKey(4)}}}); len(got) != 1 {
		t.Fatalf("filter on a binary key found %d rows", len(got))
	}

	set := tile.Value{Kind: tile.KindBytes, Raw: []byte{0xfe, '\\', 0}}
	edit := func(old tile.Value) int64 {
		t.Helper()
		st := planFor(t, c, ref, l, tile.Change{
			Key: []tile.Value{bytesKey(5)},
			Old: map[string]tile.Value{"v": old},
			Set: map[string]tile.Value{"v": set},
		}).Steps[0]
		return exec(st.Request.Text, st.Request.Args...).done.RowsAffected
	}
	if got := edit(bytesKey(5)); got != 1 {
		t.Fatalf("binary guard matched %d rows", got)
	}
	if v := value(bytesKey(5)); !bytes.Equal(v.Raw, set.Raw) {
		t.Fatalf("edited to %x, want %x", v.Raw, set.Raw)
	}
	if got := edit(bytesKey(5)); got != 0 {
		t.Fatalf("a stale binary guard matched %d rows", got)
	}

	// An SQL export loads back the same bytes.
	loader, ok := c.(tile.Loader)
	if !ok {
		t.Fatal("tile has no Loader facet")
	}
	script, err := loader.InsertScript(ref, []string{"k", "v"}, [][]tile.Value{{bytesKey(n), bytesKey(n)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collect(context.Background(), s, tile.Request{Text: strings.TrimRight(script, ";\n")}); err != nil {
		t.Fatalf("%v\n%s", err, script)
	}
	if v := value(bytesKey(n)); !bytes.Equal(v.Raw, bytesKey(n).Raw) {
		t.Fatalf("script loaded %x, want %x\n%s", v.Raw, bytesKey(n).Raw, script)
	}
}
