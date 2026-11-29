package sqlgen

import (
	"encoding/base64"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

func TestHandle(t *testing.T) {
	d := Dialect{Quote: func(s string) string { return "[" + s + "]" }, Mark: func(int) string { return "?" }}
	ref := tile.ObjectRef{}.Child("schema", "s").Child("table", "t")
	l := tile.Layout{Fields: []tile.Field{{Name: "a"}, {Name: "big"}, {Name: "b"}}, Key: []string{"b", "a"}}
	row := []tile.Value{{Kind: tile.KindInt, Raw: []byte("9007199254740993")}, tile.Text("preview"), {Kind: tile.KindBytes, Raw: []byte{0, 0xff}}}

	h := d.Handle(ref, l, row, 1)
	req, err := d.Fetch(h)
	if err != nil || req.Text != "SELECT [big] FROM [s].[t] WHERE [b] = ? AND [a] = ?" {
		t.Fatalf("%v %q", err, req.Text)
	}
	if string(req.Args[0].Raw) != "\x00\xff" || req.Args[0].Kind != tile.KindBytes || string(req.Args[1].Raw) != "9007199254740993" {
		t.Fatalf("args = %+v", req.Args)
	}

	// No key, a NULL or shortened key, or a row that does not match the layout has no handle.
	noKey := l
	noKey.Key = nil
	cut := []tile.Value{{Kind: tile.KindText, Raw: []byte("a"), Truncated: true}, row[1], row[2]}
	for name, got := range map[string]string{
		"no key":     d.Handle(ref, noKey, row, 1),
		"null key":   d.Handle(ref, l, []tile.Value{{}, row[1], row[2]}, 1),
		"cut key":    d.Handle(ref, l, cut, 1),
		"short row":  d.Handle(ref, l, row[:2], 1),
		"bad field":  d.Handle(ref, l, row, 3),
		"bad field-": d.Handle(ref, l, row, -1),
	} {
		if got != "" {
			t.Errorf("%s: handle %q", name, got)
		}
	}

	// A handle comes back from the browser: names in it are quoted and it cannot drop the key.
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	req, err = d.Fetch(enc(`{"r":{"path":[{"kind":"table","name":"t; DROP"}]},"f":{"name":"x, y","kind":0},"k":[{"n":"a) OR (1","v":{"kind":5,"raw":"eA=="}}]}`))
	if err != nil || req.Text != "SELECT [x, y] FROM [t; DROP] WHERE [a) OR (1] = ?" {
		t.Fatalf("%v %q", err, req.Text)
	}
	for _, s := range []string{"", "%%%", enc("{}"), enc("[]"), enc(`{"r":{"path":[{"name":"t"}]},"f":{"name":"x"},"k":[]}`),
		enc(`{"r":{"path":[{"name":"t"}]},"f":{"name":"x"},"k":[{"n":"a","v":{"kind":0}}]}`), enc(`{"r":{"path":[]},"f":{"name":"x"},"k":[{"n":"a","v":{"kind":5}}]}`)} {
		if _, err := d.Fetch(s); err == nil {
			t.Errorf("Fetch(%q) built a request", s)
		}
	}
}
