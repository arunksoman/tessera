package plugin

import (
	"context"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// The plugin side shortens values, so a large one never crosses the pipe, and a tile without the
// Fetcher facet gives no handles.
func TestPreviewsAcrossProcessBoundary(t *testing.T) {
	ctx := context.Background()
	conn := open(t, func() *Client { c, _ := pair(t, &fakeTile{batch: 10}); return c }())
	s, err := conn.Session(ctx, tile.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, preview := range []*tile.Preview{nil, {Bytes: 1}, {Bytes: 1, Whole: []int{0}}} {
		st, err := s.Execute(ctx, tile.Request{Text: "rows 200", Preview: preview})
		if err != nil {
			t.Fatal(err)
		}
		cut, rows := 0, 0
		for {
			f, err := st.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if f.Done != nil {
				break
			}
			if f.Batch == nil {
				continue
			}
			for _, v := range f.Batch.Cells {
				rows++
				if v.Truncated {
					cut++
					if len(v.Raw) != 1 || v.FullSize < 2 {
						t.Fatalf("preview %+v", v)
					}
				}
			}
		}
		st.Close()
		want := 0
		if preview != nil && preview.Whole == nil {
			want = 191 // all but the one-digit numbers
		}
		if rows != 200 || cut != want {
			t.Errorf("%+v: %d of %d cut, want %d", preview, cut, rows, want)
		}
	}
	f := conn.(tile.Fetcher)
	if h := f.Handle(tile.ObjectRef{}, tile.Layout{}, nil, 0); h != "" {
		t.Errorf("handle %q from a tile that cannot fetch", h)
	}
	if _, err := f.FetchRequest("x"); err == nil {
		t.Error("fetched from a tile that cannot")
	}
}
