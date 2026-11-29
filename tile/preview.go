package tile

import (
	"math"
	"slices"
	"unicode/utf8"
)

// Preview asks for large values to be shortened. Without it, every value comes whole.
type Preview struct {
	// Bytes is the most of a value to send.
	Bytes int `json:"bytes"`
	// Whole lists fields, by position, that are never shortened, such as a key.
	Whole []int `json:"whole,omitempty"`
}

// Cut shortens the large values of a batch, and marks them. It copies the cells it changes, so
// the batch it is given stays as it was. A nil Preview changes nothing.
func (p *Preview) Cut(b Batch) Batch {
	if p == nil || b.Rows == 0 {
		return b
	}
	width := len(b.Cells) / b.Rows
	copied := false
	for i, v := range b.Cells {
		if len(v.Raw) <= p.Bytes || slices.Contains(p.Whole, i%width) {
			continue
		}
		if !copied {
			b.Cells, copied = slices.Clone(b.Cells), true
		}
		if !v.Truncated {
			v.Truncated, v.FullSize = true, uint32(min(uint64(len(v.Raw)), math.MaxUint32))
		}
		n := p.Bytes
		if v.Kind != KindBytes {
			// Never ends inside a character, so a preview of text is still text.
			for back := 0; back < utf8.UTFMax-1 && n > 0 && !utf8.RuneStart(v.Raw[n]); back++ {
				n--
			}
		}
		v.Raw = v.Raw[:n:n]
		b.Cells[i] = v
	}
	return b
}
