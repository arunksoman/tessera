package plugin

import (
	"encoding/json"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// TestWireNames pins the JSON names plugins see. A failure here means a protocol change:
// bump tile.APIVersion or the protocol revision rather than updating the golden text.
func TestWireNames(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{tile.Frame{Schema: &tile.ResultSchema{Shape: tile.ShapeKeyValue, Fields: []tile.Field{{Name: "k", NativeType: "string", Kind: tile.KindText}}}},
			`{"schema":{"shape":3,"fields":[{"name":"k","native_type":"string","kind":5}]}}`},
		{tile.Frame{Batch: &tile.Batch{Rows: 1, Cells: []tile.Value{{Kind: tile.KindBytes, Raw: []byte{0xff}}}}},
			`{"batch":{"rows":1,"cells":[{"kind":6,"raw":"/w=="}]}}`},
		{tile.Frame{Done: &tile.ResultSummary{RowsAffected: 2, HasAffected: true, Tag: "OK", Cursor: "17"}},
			`{"done":{"rows_affected":2,"has_affected":true,"tag":"OK","cursor":"17"}}`},
		{tile.Classification{Verb: "MULTI", ReadOnly: true, Tx: tile.TxBegin},
			`{"verb":"MULTI","risk":0,"read_only":true,"tx":1}`},
		{tile.BrowseQuery{Cursor: "c", Limit: 10, Filter: []tile.Condition{{Field: "a", Op: tile.OpEq, Value: tile.Text("x")}}},
			`{"filter":[{"field":"a","op":"=","value":{"kind":5,"raw":"eA=="}}],"cursor":"c","limit":10}`},
		{tile.Layout{Fields: []tile.Field{}, Key: []string{"k"}, Estimate: -1, Paging: tile.PagingCursor, Shape: tile.ShapeKeyValue},
			`{"fields":[],"key":["k"],"estimate":-1,"paging":1,"shape":3}`},
		{tile.Layout{Fields: []tile.Field{{Name: "g", Kind: tile.KindInt, Generated: true}}, Key: []string{"k"}},
			`{"fields":[{"name":"g","kind":2,"generated":true}],"key":["k"],"estimate":0}`},
		{tile.Manifest{ID: "redis", Name: "Redis", Version: "0.1.0", MinTess: "0.4.0", Stability: "beta"},
			`{"id":"redis","name":"Redis","api_version":0,"style":{},"conn_form":{"fields":null},"version":"0.1.0","min_tess":"0.4.0","stability":"beta"}`},
		{tile.ObjectRef{}.Child("db", "0"), `{"path":[{"kind":"db","name":"0"}]}`},
		{tile.Node{Ref: tile.ObjectRef{}.Child("parameter", "p"), Kind: "parameter", Label: "p", Detail: "integer"},
			`{"ref":{"path":[{"kind":"parameter","name":"p"}]},"kind":"parameter","label":"p","detail":"integer"}`},
		{tile.Keys{Primary: []string{"id"}, Foreign: []tile.ForeignKey{{Name: "fk", Fields: []string{"a"},
			Target: tile.ObjectRef{}.Child("table", "t"), TargetFields: []string{"id"}}}},
			`{"primary":["id"],"foreign":[{"name":"fk","fields":["a"],"target":{"path":[{"kind":"table","name":"t"}]},"target_fields":["id"]}]}`},
		{tile.Structure{
			Fields:    []tile.FieldDef{{Name: "id", Type: "int", Nullable: true, Default: "0", Comment: "c", Primary: true, Collation: "C", Extra: "x"}},
			Indexes:   []tile.IndexDef{{Name: "i", Fields: []string{"id"}, Unique: true, Primary: true, Constraint: true, Method: "btree", Definition: "d"}},
			Relations: []tile.Relation{{ForeignKey: tile.ForeignKey{Name: "fk"}, OnUpdate: "CASCADE", OnDelete: "SET NULL"}},
			Triggers:  []tile.TriggerDef{{Name: "t", Timing: "BEFORE", Events: []string{"INSERT"}, ForEach: "ROW", Condition: "c", Action: "a", Definition: "d"}},
		}, `{"fields":[{"name":"id","type":"int","nullable":true,"default":"0","comment":"c","primary":true,"collation":"C","extra":"x"}],` +
			`"indexes":[{"name":"i","fields":["id"],"unique":true,"primary":true,"constraint":true,"method":"btree","definition":"d"}],` +
			`"relations":[{"name":"fk","fields":null,"target":{"path":null},"target_fields":null,"on_update":"CASCADE","on_delete":"SET NULL"}],` +
			`"triggers":[{"name":"t","timing":"BEFORE","events":["INSERT"],"for_each":"ROW","condition":"c","action":"a","definition":"d"}]}`},
		{tile.StructureChange{Op: tile.OpFieldAlter, Name: "n", Field: &tile.FieldDef{Name: "b"}, From: &tile.FieldDef{Name: "a"}},
			`{"op":"field.alter","name":"n","field":{"name":"b","type":""},"from":{"name":"a","type":""}}`},
		{OpenRequest{Env: 1, Files: &tile.FileLimit{Dir: "/d"}}, `{"config":{"values":null},"env":1,"files":{"dir":"/d"}}`},
		{tile.Value{Kind: tile.KindText, Raw: []byte("x"), Truncated: true, FullSize: 9}, `{"kind":5,"truncated":true,"full_size":9,"raw":"eA=="}`},
		{tile.Request{Text: "x", Preview: &tile.Preview{Bytes: 4, Whole: []int{0}}}, `{"text":"x","preview":{"bytes":4,"whole":[0]}}`},
		{SessionReply{Session: 1, Facets: Facets{Pinger: true, TxReporter: true}}, `{"session":1,"facets":{"pinger":true,"tx_reporter":true}}`},
		{InTxReply{InTx: true}, `{"in_tx":true}`},
		{tile.PlanStep{Request: tile.Request{Text: "x"}, ExpectRows: -1}, `{"request":{"text":"x"},"preview":"","expect_rows":-1}`},
	}
	for _, c := range cases {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Errorf("%T:\n got %s\nwant %s", c.v, b, c.want)
		}
	}
}
