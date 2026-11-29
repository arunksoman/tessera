package ioformat

import (
	"io"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

func BenchmarkWrite(b *testing.B) {
	fields := []tile.Field{{Name: "id", Kind: tile.KindInt}, {Name: "name", Kind: tile.KindText}, {Name: "doc", Kind: tile.KindJSON}, {Name: "none"}}
	row := []tile.Value{{Kind: tile.KindInt, Raw: []byte("123456")}, tile.Text("=a, \"quoted\" name"), {Kind: tile.KindJSON, Raw: []byte(`{"a":[1,2]}`)}, {}}
	for name, open := range map[string]func() Writer{
		"CSV":  func() Writer { return NewCSV(io.Discard, true) },
		"JSON": func() Writer { return NewJSON(io.Discard) },
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				w := open()
				if err := w.Begin(fields); err != nil {
					b.Fatal(err)
				}
				for range 10_000 {
					if err := w.Row(row); err != nil {
						b.Fatal(err)
					}
				}
				if err := w.End(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
