package sqlite

import (
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// BenchmarkStream is a real tile end to end, with no server to add noise.
func BenchmarkStream(b *testing.B) {
	c, err := Tile{}.Open(b.Context(), tile.ConnConfig{Values: map[string]string{"path": filepath.Join(b.TempDir(), "b.db"), "create": "true"}}, tile.Env{})
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	s, err := c.Session(b.Context(), tile.SessionOptions{})
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	b.ReportAllocs()
	for b.Loop() {
		st, err := s.Execute(b.Context(), tile.Request{Text: `WITH RECURSIVE g(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM g LIMIT 20000) SELECT n, 'name' || n, n * 0.5 FROM g`})
		if err != nil {
			b.Fatal(err)
		}
		for {
			if _, err := st.Next(b.Context()); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				b.Fatal(err)
			}
		}
		st.Close()
	}
}
