package tile

import (
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"
)

func TestPreviewCut(t *testing.T) {
	long := strings.Repeat("x", 100)
	cells := []Value{Text(long), Text("short"), Text(long), Text(strings.Repeat("é", 50)), {Kind: KindBytes, Raw: []byte(strings.Repeat("\xc3\xa9", 50))}, {}}
	b := Batch{Rows: 1, Cells: cells}
	got := (&Preview{Bytes: 11, Whole: []int{2}}).Cut(b)

	for i, want := range []struct {
		n   int
		cut bool
	}{{11, true}, {5, false}, {100, false}, {10, true}, {11, true}, {0, false}} {
		v := got.Cells[i]
		if len(v.Raw) != want.n || v.Truncated != want.cut {
			t.Errorf("cell %d: %d bytes, truncated %v, want %+v", i, len(v.Raw), v.Truncated, want)
		}
		if v.Truncated && v.FullSize != 100 {
			t.Errorf("cell %d: full size %d", i, v.FullSize)
		}
	}
	if !utf8.Valid(got.Cells[3].Raw) {
		t.Error("a text preview ends inside a character")
	}
	if len(cells[0].Raw) != 100 || cells[0].Truncated {
		t.Error("Cut changed the batch it was given")
	}

	// Cutting twice, as a plugin and then its host do, keeps the first size.
	again := (&Preview{Bytes: 4}).Cut(got)
	if v := again.Cells[0]; len(v.Raw) != 4 || v.FullSize != 100 {
		t.Errorf("second cut: %d bytes of %d", len(v.Raw), v.FullSize)
	}
	// A field counts by its position in the row.
	two := (&Preview{Bytes: 1, Whole: []int{1}}).Cut(Batch{Rows: 2, Cells: []Value{Text("aa"), Text("bb"), Text("cc"), Text("dd")}})
	if len(two.Cells[0].Raw) != 1 || len(two.Cells[1].Raw) != 2 || len(two.Cells[2].Raw) != 1 || len(two.Cells[3].Raw) != 2 {
		t.Errorf("cells = %+v", two.Cells)
	}
	// Invalid UTF-8 in a text value must not loop or panic.
	(&Preview{Bytes: 2}).Cut(Batch{Rows: 1, Cells: []Value{Text("\x80\x80\x80\x80")}})
	var none *Preview
	if out := none.Cut(b); len(out.Cells[0].Raw) != 100 {
		t.Error("a nil preview cut a value")
	}
	(&Preview{Bytes: 1}).Cut(Batch{})
}

// A wider Value slows every stream, as the benchmarks in CI showed.
func TestValueSize(t *testing.T) {
	if n := unsafe.Sizeof(Value{}); unsafe.Sizeof(uintptr(0)) == 8 && n != 32 {
		t.Fatalf("a Value takes %d bytes", n)
	}
}
