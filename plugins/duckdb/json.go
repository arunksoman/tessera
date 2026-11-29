package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/duckdb/duckdb-go/v2"

	"github.com/arunksoman/tessera/internal/lang/sqlish"
	"github.com/arunksoman/tessera/tile"
)

// The driver decodes JSON into float64 and Go maps, which loses digits, key order, and
// duplicate keys. So a statement that returns JSON is wrapped in one that casts its JSON to
// text, and the text is passed on as it is.

// exactJSON returns the statement to run in place of text, and the types of the original
// columns. It returns text and nil if nothing needs wrapping.
func (s *session) exactJSON(ctx context.Context, text string, class tile.Classification) (string, []duckdb.TypeInfo) {
	// Preparing several statements runs all but the last.
	if spans := sqlish.DuckDB.Split(text); len(spans) == 1 {
		text = text[spans[0].Start:spans[0].End]
	} else {
		return text, nil
	}
	if class.Tx != tile.TxNone || class.Schema {
		return text, nil
	}
	wrapped, types := text, []duckdb.TypeInfo(nil)
	s.sc.Raw(func(dc any) error {
		conn, ok := dc.(*duckdb.Conn)
		if !ok {
			return nil
		}
		names, infos := columns(ctx, conn, text)
		var alias, out []string
		found := false
		for i, info := range infos {
			c := fmt.Sprintf("c%d", i)
			alias = append(alias, c)
			out = append(out, castJSON(c, info, 0)+" AS "+quote(names[i]))
			found = found || hasJSON(info)
		}
		if !found {
			return nil
		}
		list, sel := strings.Join(alias, ", "), "SELECT "+strings.Join(out, ", ")
		// A subquery streams; only a CTE may hold a write with RETURNING. The line break ends a
		// trailing comment.
		for _, q := range []string{
			sel + " FROM (" + text + "\n) AS tess_json(" + list + ")",
			"WITH tess_json(" + list + ") AS (" + text + "\n) " + sel + " FROM tess_json",
		} {
			if _, got := columns(ctx, conn, q); len(got) == len(infos) {
				wrapped, types = q, infos
				return nil
			}
		}
		return nil // runs as written, with the driver's JSON
	})
	return wrapped, types
}

// columns prepares a statement, without running it, for its column names and types.
func columns(ctx context.Context, conn *duckdb.Conn, text string) ([]string, []duckdb.TypeInfo) {
	ds, err := conn.PrepareContext(ctx, text)
	if err != nil {
		return nil, nil
	}
	defer ds.Close()
	st, ok := ds.(*duckdb.Stmt)
	if !ok {
		return nil, nil
	}
	n, err := st.ColumnCount()
	if err != nil {
		return nil, nil
	}
	names, infos := make([]string, n), make([]duckdb.TypeInfo, n)
	for i := range n {
		if names[i], err = st.ColumnName(i); err != nil {
			return nil, nil
		}
		infos[i], _ = st.ColumnTypeInfo(i) // a type the driver cannot describe holds no JSON
	}
	return names, infos
}

// hasJSON reports whether a type holds JSON that castJSON can reach.
// shortcut: JSON inside a UNION is left to the driver, upgrade if anyone stores it there.
func hasJSON(t duckdb.TypeInfo) bool {
	if t == nil {
		return false
	}
	if t.Alias() == "JSON" {
		return true
	}
	switch d := t.Details().(type) {
	case *duckdb.ListDetails:
		return hasJSON(d.Child)
	case *duckdb.ArrayDetails:
		return hasJSON(d.Child)
	case *duckdb.MapDetails:
		return hasJSON(d.Key) || hasJSON(d.Value)
	case *duckdb.StructDetails:
		for _, e := range d.Entries {
			if hasJSON(e.Info()) {
				return true
			}
		}
	}
	return false
}

// castJSON is an expression for x with every JSON value in it as text.
func castJSON(x string, t duckdb.TypeInfo, depth int) string {
	if !hasJSON(t) {
		return x
	}
	if t.Alias() == "JSON" {
		return "CAST(" + x + " AS VARCHAR)"
	}
	list := func(x string, child duckdb.TypeInfo) string {
		if !hasJSON(child) {
			return x
		}
		v := fmt.Sprintf("v%d", depth)
		return "list_transform(" + x + ", lambda " + v + ": " + castJSON(v, child, depth+1) + ")"
	}
	switch d := t.Details().(type) {
	case *duckdb.ListDetails:
		return list(x, d.Child)
	case *duckdb.ArrayDetails:
		return list(x, d.Child)
	case *duckdb.MapDetails:
		return "map(" + list("map_keys("+x+")", d.Key) + ", " + list("map_values("+x+")", d.Value) + ")"
	case *duckdb.StructDetails:
		fields := make([]string, len(d.Entries))
		for i, e := range d.Entries {
			fields[i] = quote(e.Name()) + " := " + castJSON(x+"."+quote(e.Name()), e.Info(), depth)
		}
		return "CASE WHEN " + x + " IS NOT NULL THEN struct_pack(" + strings.Join(fields, ", ") + ") END"
	}
	return x
}

// rawJSON marks the text that castJSON produced, so it is not quoted again.
func rawJSON(v any, t duckdb.TypeInfo) any {
	if v == nil || !hasJSON(t) {
		return v
	}
	if s, ok := v.(string); ok && t.Alias() == "JSON" {
		if !json.Valid([]byte(s)) {
			return s // DuckDB also takes NaN and Infinity
		}
		return json.RawMessage(s)
	}
	var child duckdb.TypeInfo
	switch d := t.Details().(type) {
	case *duckdb.ListDetails:
		child = d.Child
	case *duckdb.ArrayDetails:
		child = d.Child
	case *duckdb.MapDetails:
		if m, ok := v.(duckdb.OrderedMap); ok {
			keys, values := m.Keys(), m.Values()
			var out duckdb.OrderedMap
			for i, k := range keys {
				out.Set(k, rawJSON(values[i], d.Value))
			}
			return out
		}
	case *duckdb.StructDetails:
		if m, ok := v.(map[string]any); ok {
			for _, e := range d.Entries {
				m[e.Name()] = rawJSON(m[e.Name()], e.Info())
			}
		}
	}
	if l, ok := v.([]any); ok {
		for i := range l {
			l[i] = rawJSON(l[i], child)
		}
	}
	return v
}
