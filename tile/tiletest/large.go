package tiletest

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// testLargeValue checks that a value shortened to a preview can be fetched whole by its handle,
// and that the fetched value is exact enough to guard an edit.
func testLargeValue(t *testing.T, h Harness) {
	ctx := context.Background()
	c := h.Open(t)
	b, browses := c.(tile.Browser)
	f, fetches := c.(tile.Fetcher)
	if !browses || !fetches {
		t.Skip("cannot fetch values")
	}
	s := session(t, c, tile.SessionOptions{})
	large := h.LargeType
	if large == "" {
		large = "text"
	}
	drop := func() { mustCollect(t, s, `DROP TABLE IF EXISTS tt_large`) }
	drop()
	t.Cleanup(drop)
	mustCollect(t, s, `CREATE TABLE tt_large (id int PRIMARY KEY, body `+large+`, other int)`)
	// Not plain ASCII, so a cut inside a character would show.
	whole := strings.Repeat("ab'\"\\é\n", 30_000)
	mark := func(i string) string {
		if h.ArgMark == "?" {
			return "?"
		}
		return strings.Replace(h.ArgMark, "1", i, 1)
	}
	insert := `INSERT INTO tt_large (id, body, other) VALUES (1, ` + mark("1") + `, 7)`
	if _, err := collect(ctx, s, tile.Request{Text: insert, Args: []tile.Value{tile.Text(whole)}}); err != nil {
		t.Fatal(err)
	}
	mustCollect(t, s, `INSERT INTO tt_large (id, body, other) VALUES (2, 'small', 8)`)

	ref := h.Schema.Child("table", "tt_large")
	l, err := b.Layout(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	req, err := b.BrowseRequest(ref, l, tile.BrowseQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := collect(ctx, s, req); err != nil || string(got.rows[0][1].Raw) != whole || got.rows[0][1].Truncated {
		t.Fatalf("without a preview a value must come whole: %v", err)
	}
	const limit = 1000
	req.Preview = &tile.Preview{Bytes: limit}
	st, err := s.Execute(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]tile.Value
	for {
		fr, err := st.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if fr.Done != nil {
			break
		}
		if fr.Batch == nil {
			continue
		}
		cut := req.Preview.Cut(*fr.Batch) // as a host does, whether or not the tile did
		for r := range cut.Rows {
			row := make([]tile.Value, len(l.Fields))
			for i := range row {
				row[i] = cut.Cells[r*len(row)+i]
				row[i].Raw = bytes.Clone(row[i].Raw)
			}
			rows = append(rows, row)
		}
	}
	st.Close()
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	v := rows[0][1]
	if !v.Truncated || len(v.Raw) > limit || len(v.Raw) < limit-3 || !strings.HasPrefix(whole, string(v.Raw)) || v.FullSize != int64(len(whole)) {
		t.Fatalf("preview: %d bytes, truncated %v, full size %d of %d", len(v.Raw), v.Truncated, v.FullSize, len(whole))
	}
	if rows[0][0].Truncated || rows[1][1].Truncated || string(rows[1][1].Raw) != "small" {
		t.Fatalf("small values changed: %+v", rows[1])
	}

	handle := f.Handle(ref, l, rows[0], 1)
	if handle == "" {
		t.Fatal("no handle for a record with a key")
	}
	fetch, err := f.FetchRequest(handle)
	if err != nil {
		t.Fatal(err)
	}
	ro := session(t, c, tile.SessionOptions{ReadOnly: true})
	got, err := collect(ctx, ro, fetch)
	if err != nil || len(got.rows) != 1 || len(got.rows[0]) != 1 || string(got.rows[0][0].Raw) != whole {
		t.Fatalf("fetched %d rows, %v", len(got.rows), err)
	}
	// The same handle reads only that record.
	mustCollect(t, s, `UPDATE tt_large SET body = 'changed' WHERE id = 2`)
	if got := f.Handle(ref, l, rows[1], 1); got == handle || got == "" {
		t.Fatal("two records share a handle")
	}
	for _, bad := range []string{"", "nonsense", handle + "x!"} {
		if _, err := f.FetchRequest(bad); err == nil {
			t.Errorf("handle %q was accepted", bad)
		}
	}

	// The fetched value guards an edit, and the preview would not.
	ed, ok := c.(tile.Editor)
	if !ok {
		return
	}
	plan, err := ed.Plan(ref, l, tile.ChangeSet{Changes: []tile.Change{{Key: []tile.Value{rows[0][0]},
		Old: map[string]tile.Value{"body": got.rows[0][0]}, Set: map[string]tile.Value{"body": tile.Text(whole + "!")}}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := collect(ctx, s, plan.Steps[0].Request)
	if err != nil || out.done.RowsAffected != 1 {
		t.Fatalf("edit of a large value matched %+v, %v", out.done, err)
	}
	if got, err := collect(ctx, s, fetch); err != nil || string(got.rows[0][0].Raw) != whole+"!" {
		t.Fatalf("after the edit: %v", err)
	}
}
