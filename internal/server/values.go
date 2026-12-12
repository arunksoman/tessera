package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/arunksoman/tessera/tile"
)

// Cell is one value on the wire: null, a string, or {"b64": ...} for bytes that are not
// UTF-8. A preview is {"text" or "b64": ..., "size": ..., "handle": ...}. Values stay text, so integers and decimals never pass through a JavaScript number.
type Cell struct {
	Null  bool
	Text  string
	Bytes []byte // set when the value is not valid UTF-8
	// Cut marks a preview of a value of Size bytes, which Handle fetches if it is not empty.
	Cut    bool
	Size   int64
	Handle string
}

func encodeCell(v tile.Value) Cell {
	switch {
	case v.Kind == tile.KindNull:
		return Cell{Null: true}
	}
	c := Cell{Cut: v.Truncated, Size: int64(v.FullSize)}
	if utf8.Valid(v.Raw) {
		c.Text = string(v.Raw)
	} else {
		c.Bytes = append([]byte(nil), v.Raw...)
	}
	return c
}

func (c Cell) MarshalJSON() ([]byte, error) {
	switch {
	case c.Null:
		return []byte("null"), nil
	case c.Cut:
		out := map[string]any{"size": c.Size}
		if c.Bytes != nil {
			out["b64"] = base64.StdEncoding.EncodeToString(c.Bytes)
		} else {
			out["text"] = c.Text
		}
		if c.Handle != "" {
			out["handle"] = c.Handle
		}
		return json.Marshal(out)
	case c.Bytes != nil:
		return json.Marshal(map[string]string{"b64": base64.StdEncoding.EncodeToString(c.Bytes)})
	}
	return json.Marshal(c.Text)
}

func (c *Cell) UnmarshalJSON(b []byte) error {
	*c = Cell{}
	if string(b) == "null" {
		c.Null = true
		return nil
	}
	if len(b) > 0 && b[0] == '{' {
		var o struct {
			B64    *string `json:"b64"`
			Text   *string `json:"text"`
			Size   *int64  `json:"size"`
			Handle string  `json:"handle"`
		}
		err := json.Unmarshal(b, &o)
		if err == nil && o.Size != nil {
			c.Cut, c.Size, c.Handle = true, *o.Size, o.Handle
		}
		if err == nil && c.Cut && o.Text != nil {
			c.Text = *o.Text
			return nil
		}
		if err != nil || o.B64 == nil {
			return fmt.Errorf("a value is a string, null, or {\"b64\": ...}")
		}
		raw, err := base64.StdEncoding.DecodeString(*o.B64)
		if err != nil {
			return fmt.Errorf("bad base64 value: %w", err)
		}
		c.Bytes = raw
		if c.Bytes == nil {
			c.Bytes = []byte{}
		}
		return nil
	}
	return json.Unmarshal(b, &c.Text)
}

// value turns a cell back into a tile value of the field's kind. A layout may leave kinds
// unset, and the zero kind means NULL, so a value of unknown kind is sent as text.
func (c Cell) value(kind tile.ValueKind) tile.Value {
	if kind == tile.KindNull {
		kind = tile.KindText
	}
	switch {
	case c.Null:
		return tile.Value{Kind: tile.KindNull}
	}
	v := tile.Value{Kind: kind, Raw: []byte(c.Text), Truncated: c.Cut, FullSize: uint32(max(0, min(c.Size, math.MaxUint32)))}
	if c.Bytes != nil {
		v.Raw = c.Bytes
	}
	return v
}

var kindNames = map[tile.ValueKind]string{
	tile.KindNull: "null", tile.KindBool: "bool", tile.KindInt: "int", tile.KindDecimal: "decimal",
	tile.KindFloat: "float", tile.KindText: "text", tile.KindBytes: "bytes", tile.KindTime: "time",
	tile.KindJSON: "json", tile.KindOther: "other",
}

type fieldJSON struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	Kind string `json:"kind"`
	// Generated marks a field the store computes, which the grid does not let you edit.
	Generated bool `json:"generated,omitempty"`
}

func encodeFields(fs []tile.Field) []fieldJSON {
	out := make([]fieldJSON, len(fs))
	for i, f := range fs {
		out[i] = fieldJSON{Name: f.Name, Type: f.NativeType, Kind: kindNames[f.Kind], Generated: f.Generated}
	}
	return out
}

// encodeRows copies a batch, since its bytes are valid only until the next frame.
func encodeRows(b *tile.Batch) [][]Cell {
	if b.Rows == 0 {
		return [][]Cell{}
	}
	width := len(b.Cells) / b.Rows
	rows := make([][]Cell, b.Rows)
	for r := range rows {
		row := make([]Cell, width)
		for c := range row {
			row[c] = encodeCell(b.Cells[r*width+c])
		}
		rows[r] = row
	}
	return rows
}

type segmentJSON struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type refJSON []segmentJSON

func (r refJSON) ref() tile.ObjectRef {
	out := tile.ObjectRef{Path: make([]tile.Segment, len(r))}
	for i, s := range r {
		out.Path[i] = tile.Segment{Kind: s.Kind, Name: s.Name}
	}
	return out
}

func encodeRef(r tile.ObjectRef) refJSON {
	out := make(refJSON, len(r.Path))
	for i, s := range r.Path {
		out[i] = segmentJSON{s.Kind, s.Name}
	}
	return out
}
