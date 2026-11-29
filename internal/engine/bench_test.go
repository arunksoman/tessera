package engine

import (
	"testing"

	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

// BenchmarkRun is the engine's own cost for a large result, from a fake tile to a null sink.
func BenchmarkRun(b *testing.B) {
	x := setup(b, store.Profile{Name: "dev", Tile: "fake", NoHistory: true})
	x.f.batches = 10_000
	b.ReportAllocs()
	for b.Loop() {
		x.f.executed = x.f.executed[:0]
		if err := x.conn.Run(b.Context(), "SELECT 1", RunOptions{}, func(int, tile.Frame) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
}
