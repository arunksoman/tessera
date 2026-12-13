//go:build integration

package postgres

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arunksoman/tessera/tile"
	"github.com/arunksoman/tessera/tile/tiletest"
)

// COPY through the client needs the copy sub-protocol, which a request cannot carry: FROM STDIN
// used to wait until cancelled, and TO STDOUT dropped its rows and reported success. Both are
// refused, and the session goes on working.
func TestClientCopyRefused(t *testing.T) {
	servers := map[string]string{"pg18": "55418"}
	if os.Getenv("TESSERA_TEST_MATRIX") != "" {
		servers["pg14"] = "55414"
	}
	tiles := map[string]tile.Tile{"in process": Tile{}, "out of process": tiletest.OutOfProcess(t)}
	for name, port := range servers {
		for where, tl := range tiles {
			t.Run(name+"/"+where, func(t *testing.T) {
				s, err := harnessFor(tl, port).Open(t).Session(context.Background(), tile.SessionOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				exec(t, s, `CREATE TEMP TABLE tt_copy (n int)`)
				exec(t, s, `INSERT INTO tt_copy VALUES (1), (2)`)
				for _, c := range []struct{ text, want string }{
					{"COPY tt_copy FROM STDIN", "Import"},
					{"/* x */ copy tt_copy (n) from stdin with (format csv)", "Import"},
					{"COPY tt_copy TO STDOUT", "export"},
					{"COPY (SELECT n FROM tt_copy) TO stdout WITH CSV", "export"},
				} {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					err := execCtx(ctx, s, c.text)
					cancel()
					if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), `\copy`) {
						t.Errorf("%s: %v", c.text, err)
					}
					if got := scalar(t, s, `SELECT count(*) FROM tt_copy`); got != "2" {
						t.Fatalf("after %s: count = %s", c.text, got)
					}
				}
			})
		}
	}
}

func execCtx(ctx context.Context, s tile.Session, text string) error {
	st, err := s.Execute(ctx, tile.Request{Text: text})
	if err != nil {
		return err
	}
	defer st.Close()
	for {
		f, err := st.Next(ctx)
		if err != nil || f.Done != nil {
			return err
		}
	}
}

func scalar(t *testing.T, s tile.Session, text string) string {
	t.Helper()
	ctx := context.Background()
	st, err := s.Execute(ctx, tile.Request{Text: text})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var got string
	for {
		f, err := st.Next(ctx)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if f.Batch != nil && f.Batch.Rows > 0 {
			got = string(f.Batch.Cells[0].Raw)
		}
		if f.Done != nil {
			return got
		}
	}
}
