package sqlgen

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/arunksoman/tessera/tile"
)

// handle names one field of one record. Front-ends send it back, so nothing in it is trusted:
// names are quoted and values bound, and it can only ever select.
type handle struct {
	Ref   tile.ObjectRef `json:"r"`
	Field tile.Field     `json:"f"`
	Key   []keyPart      `json:"k"`
}

type keyPart struct {
	Name  string     `json:"n"`
	Value tile.Value `json:"v"`
}

// Handle names a value for Fetch, or returns "" for a record with no usable key.
func (d Dialect) Handle(ref tile.ObjectRef, l tile.Layout, record []tile.Value, field int) string {
	if len(l.Key) == 0 || len(record) != len(l.Fields) || field < 0 || field >= len(record) {
		return ""
	}
	h := handle{Ref: ref, Field: l.Fields[field]}
	for _, name := range l.Key {
		i := fieldIndex(l, name)
		if i < 0 || record[i].Kind == tile.KindNull || record[i].Truncated {
			return ""
		}
		h.Key = append(h.Key, keyPart{name, record[i]})
	}
	b, err := json.Marshal(h)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Fetch builds the request for the value a handle names.
func (d Dialect) Fetch(text string) (tile.Request, error) {
	bad := errors.New("bad value handle")
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return tile.Request{}, bad
	}
	var h handle
	if err := json.Unmarshal(raw, &h); err != nil || len(h.Key) == 0 || len(h.Ref.Path) == 0 || h.Field.Name == "" {
		return tile.Request{}, bad
	}
	column := d.Quote(h.Field.Name)
	if d.Column != nil {
		column = d.Column(h.Field)
	}
	b := &builder{d: d}
	where := make([]string, len(h.Key))
	for i, k := range h.Key {
		if k.Name == "" || k.Value.Kind == tile.KindNull {
			return tile.Request{}, bad
		}
		where[i] = d.Quote(k.Name) + " = " + b.bind(k.Value)
	}
	return tile.Request{Text: "SELECT " + column + " FROM " + d.object(h.Ref) + " WHERE " + strings.Join(where, " AND "), Args: b.args}, nil
}
