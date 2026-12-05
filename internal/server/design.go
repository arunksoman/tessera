package server

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/ioformat"
	"github.com/arunksoman/tessera/tile"
)

const (
	// maxImport bounds an upload. Imports stream, so this guards the database, not memory.
	maxImport = 4 << 30
	// sqlExportRows is how many records each INSERT statement of an SQL export holds.
	sqlExportRows = 100
)

// --- JSON shapes for structure, in the API's camelCase ---

type fieldDefJSON struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Nullable  bool   `json:"nullable"`
	Default   string `json:"default"`
	Comment   string `json:"comment"`
	Primary   bool   `json:"primary"`
	Collation string `json:"collation"`
	Extra     string `json:"extra"`
}

type indexDefJSON struct {
	Name       string   `json:"name"`
	Fields     []string `json:"fields"`
	Unique     bool     `json:"unique"`
	Primary    bool     `json:"primary"`
	Constraint bool     `json:"constraint"`
	Method     string   `json:"method"`
	Definition string   `json:"definition"`
}

type relationJSON struct {
	Name         string   `json:"name"`
	Fields       []string `json:"fields"`
	Target       refJSON  `json:"target"`
	TargetFields []string `json:"targetFields"`
	OnUpdate     string   `json:"onUpdate"`
	OnDelete     string   `json:"onDelete"`
}

type triggerDefJSON struct {
	Name       string   `json:"name"`
	Timing     string   `json:"timing"`
	Events     []string `json:"events"`
	ForEach    string   `json:"forEach"`
	Condition  string   `json:"condition"`
	Action     string   `json:"action"`
	Definition string   `json:"definition"`
}

type structureJSON struct {
	Fields    []fieldDefJSON   `json:"fields"`
	Indexes   []indexDefJSON   `json:"indexes"`
	Relations []relationJSON   `json:"relations"`
	Triggers  []triggerDefJSON `json:"triggers"`
	// Actions are the relation actions the API accepts.
	Actions []string `json:"actions"`
}

type changeDefJSON struct {
	Op       string          `json:"op"`
	Name     string          `json:"name"`
	Field    *fieldDefJSON   `json:"field"`
	From     *fieldDefJSON   `json:"from"`
	Index    *indexDefJSON   `json:"index"`
	Relation *relationJSON   `json:"relation"`
	Trigger  *triggerDefJSON `json:"trigger"`
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func encodeStructure(s tile.Structure) structureJSON {
	out := structureJSON{Fields: []fieldDefJSON{}, Indexes: []indexDefJSON{}, Relations: []relationJSON{}, Triggers: []triggerDefJSON{},
		Actions: tile.RelationActions}
	for _, f := range s.Fields {
		out.Fields = append(out.Fields, fieldDefJSON(f))
	}
	for _, i := range s.Indexes {
		out.Indexes = append(out.Indexes, indexDefJSON{i.Name, orEmpty(i.Fields), i.Unique, i.Primary, i.Constraint, i.Method, i.Definition})
	}
	for _, r := range s.Relations {
		out.Relations = append(out.Relations, relationJSON{r.Name, orEmpty(r.Fields), encodeRef(r.Target), orEmpty(r.TargetFields), r.OnUpdate, r.OnDelete})
	}
	for _, t := range s.Triggers {
		out.Triggers = append(out.Triggers, triggerDefJSON{t.Name, t.Timing, orEmpty(t.Events), t.ForEach, t.Condition, t.Action, t.Definition})
	}
	return out
}

func (c changeDefJSON) change() tile.StructureChange {
	out := tile.StructureChange{Op: tile.StructureOp(c.Op), Name: c.Name}
	if c.Field != nil {
		f := tile.FieldDef(*c.Field)
		out.Field = &f
	}
	if c.From != nil {
		f := tile.FieldDef(*c.From)
		out.From = &f
	}
	if i := c.Index; i != nil {
		out.Index = &tile.IndexDef{Name: i.Name, Fields: i.Fields, Unique: i.Unique, Primary: i.Primary, Constraint: i.Constraint, Method: i.Method}
	}
	if r := c.Relation; r != nil {
		out.Relation = &tile.Relation{ForeignKey: tile.ForeignKey{Name: r.Name, Fields: r.Fields, Target: r.Target.ref(), TargetFields: r.TargetFields},
			OnUpdate: r.OnUpdate, OnDelete: r.OnDelete}
	}
	if t := c.Trigger; t != nil {
		out.Trigger = &tile.TriggerDef{Name: t.Name, Timing: t.Timing, Events: t.Events, ForEach: t.ForEach, Condition: t.Condition, Action: t.Action}
	}
	return out
}

// --- structure ---

func (s *Server) structure(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref refJSON `json:"ref"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	conn, release, err := s.api.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	st, err := conn.Structure(r.Context(), in.Ref.ref())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, encodeStructure(st))
}

func (s *Server) createScript(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref refJSON `json:"ref"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	conn, release, err := s.api.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	script, err := conn.CreateScript(r.Context(), in.Ref.ref())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"script": script})
}

type planStepJSON struct {
	Preview    string `json:"preview"`
	ExpectRows int64  `json:"expectRows"`
	// Risk and Reason are the safety gate's view of the step, so the preview can warn.
	Risk   string `json:"risk"`
	Reason string `json:"reason,omitempty"`
}

type planJSON struct {
	ID     string         `json:"id"`
	Steps  []planStepJSON `json:"steps"`
	Atomic bool           `json:"atomic"`
}

// keepPlan stores a plan for apply and describes it.
func (a *api) keepPlan(r *http.Request, conn *engine.Conn, p *engine.Pending) planJSON {
	id := randomString()
	a.mu.Lock()
	a.plans[id] = &pendingPlan{session: sessionOf(r), profile: r.PathValue("name"), p: p, created: time.Now()}
	a.mu.Unlock()
	out := planJSON{ID: id, Steps: []planStepJSON{}, Atomic: p.Plan.Atomicity == tile.AtomicAll}
	for _, st := range p.Plan.Steps {
		c := conn.Classify(st.Request.Text)
		out.Steps = append(out.Steps, planStepJSON{st.Preview, st.ExpectRows, riskNames[c.Risk], c.Reason})
	}
	return out
}

// planStructure previews structure changes. The browser applies the plan with /apply, like
// edits, so the text previewed is the text run.
func (s *Server) planStructure(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref     refJSON         `json:"ref"`
		Changes []changeDefJSON `json:"changes"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Changes) == 0 {
		fail(w, badf("no changes"))
		return
	}
	conn, release, err := s.api.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	changes := make([]tile.StructureChange, len(in.Changes))
	for i, c := range in.Changes {
		changes[i] = c.change()
	}
	p, err := conn.PlanStructure(in.Ref.ref(), changes)
	if err != nil {
		if !errors.Is(err, engine.ErrUnsupported) {
			err = badRequest{err}
		}
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.api.keepPlan(r, conn, p))
}

// --- export ---

var exportTypes = map[string]struct{ ext, mime string }{
	"csv":   {"csv", "text/csv; charset=utf-8"},
	"json":  {"json", "application/json"},
	"jsonl": {"jsonl", "application/x-ndjson"},
	"sql":   {"sql", "application/sql; charset=utf-8"},
}

// attachment names a download, with an ASCII fallback for old clients.
func attachment(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == '/' {
			return '_'
		}
		return r
	}, name)
	return mime.FormatMediaType("attachment", map[string]string{"filename": ascii}) + "; filename*=UTF-8''" + url.PathEscape(name)
}

// export streams every record of an object as a download. It is a GET so the browser saves
// it in the background with its own progress, and reads only, on a read-only session. A
// cross-site request never carries the SameSite=Strict cookie; Sec-Fetch-Site is checked too.
func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	if crossSite(w, r) {
		return
	}
	q := r.URL.Query()
	var ref refJSON
	if err := json.Unmarshal([]byte(q.Get("ref")), &ref); err != nil || len(ref) == 0 {
		fail(w, badf("ref must be a JSON object path"))
		return
	}
	format := q.Get("format")
	if _, ok := exportTypes[format]; !ok {
		fail(w, badf("format must be csv, json, jsonl, or sql"))
		return
	}
	conn, release, err := s.api.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	if format == "sql" && !conn.CanInsertScript() {
		fail(w, engine.ErrUnsupported)
		return
	}
	target := ref.ref()
	// The store computes generated fields and refuses values for them, so an SQL export,
	// which is for loading back, leaves them out.
	var generated []string
	if format == "sql" {
		l, err := conn.Layout(r.Context(), target)
		if err != nil {
			fail(w, err)
			return
		}
		generated = generatedFields(l)
	}
	download(w, format, ref[len(ref)-1].Name, q.Get("neutralize") != "0",
		func(fields []string, rows [][]tile.Value) (string, error) {
			kept, idx, skipped := project(fields, generated)
			if len(kept) == 0 {
				return "", errors.New("every field is generated, so an SQL export has nothing to insert")
			}
			if len(skipped) > 0 {
				out := make([][]tile.Value, len(rows))
				for r, row := range rows {
					out[r] = pick(row, idx)
				}
				fields, rows = kept, out
			}
			return conn.InsertScript(target, fields, rows)
		},
		func(sink func(tile.Frame) error) error { return conn.Export(r.Context(), target, sink) })
}

// generatedFields names the fields the store computes.
func generatedFields(l tile.Layout) []string {
	var out []string
	for _, f := range l.Fields {
		if f.Generated {
			out = append(out, f.Name)
		}
	}
	return out
}

// project leaves out the fields named in skip, returning the rest with their indexes in
// fields, and the ones left out. Export and import both use it, so they skip the same fields.
func project(fields, skip []string) (kept []string, idx []int, skipped []string) {
	for i, f := range fields {
		if slices.Contains(skip, f) {
			skipped = append(skipped, f)
		} else {
			kept, idx = append(kept, f), append(idx, i)
		}
	}
	return kept, idx, skipped
}

// pick copies the values at idx out of row.
func pick(row []tile.Value, idx []int) []tile.Value {
	out := make([]tile.Value, len(idx))
	for j, i := range idx {
		out[j] = row[i]
	}
	return out
}

// crossSite refuses a download started by another site.
func crossSite(w http.ResponseWriter, r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		writeError(w, http.StatusForbidden, "forbidden", "cross-site export refused")
		return true
	}
	return false
}

// pendingExport is a statement to run again as a download. Its text waits here rather than
// in the download's URL, which is logged and has a length limit.
type pendingExport struct {
	session, profile   string
	stmt, format, name string
	neutralize         bool
	created            time.Time
}

// prepareExport checks that a statement only reads, and returns the id of a one-time download.
func (s *Server) prepareExport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SQL    string `json:"sql"`
		Stmt   int    `json:"stmt"`
		Format string `json:"format"`
		Name   string `json:"name"`
		// Neutralize defaults to true; false keeps CSV text as written, to load back.
		Neutralize *bool `json:"neutralize"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if _, ok := exportTypes[in.Format]; !ok || in.Format == "sql" {
		fail(w, badf("format must be csv, json, or jsonl"))
		return
	}
	conn, release, err := s.api.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	stmt, err := conn.ReadStatement(in.SQL, in.Stmt)
	if errors.Is(err, engine.ErrNotRead) {
		fail(w, err)
		return
	}
	if err != nil {
		fail(w, badRequest{err})
		return
	}
	id := randomString()
	s.api.mu.Lock()
	s.api.exports[id] = &pendingExport{sessionOf(r), r.PathValue("name"), stmt, in.Format, cmp.Or(in.Name, "result"), in.Neutralize == nil || *in.Neutralize, time.Now()}
	s.api.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

func (s *Server) exportStatement(w http.ResponseWriter, r *http.Request) {
	if crossSite(w, r) {
		return
	}
	a, id := s.api, r.PathValue("id")
	a.mu.Lock()
	p, ok := a.exports[id]
	if ok = ok && p.session == sessionOf(r) && p.profile == r.PathValue("name"); ok {
		delete(a.exports, id)
	}
	a.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "this export is gone; start it again")
		return
	}
	conn, release, err := a.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	download(w, p.format, p.name, p.neutralize, nil,
		func(sink func(tile.Frame) error) error { return conn.ExportStatement(r.Context(), p.stmt, sink) })
}

// download streams what run yields as a file in a format from exportTypes.
func download(w http.ResponseWriter, format, name string, neutralize bool, script ioformat.Script, run func(func(tile.Frame) error) error) {
	typ := exportTypes[format]
	lw := &lazyWriter{w: w, start: func() {
		h := w.Header()
		h.Set("Content-Type", typ.mime)
		h.Set("Content-Disposition", attachment(name+"."+typ.ext))
		h.Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
	}}
	bw := bufio.NewWriterSize(lw, 64<<10)
	var out ioformat.Writer
	switch format {
	case "csv":
		out = ioformat.NewCSV(bw, neutralize)
	case "json":
		out = ioformat.NewJSON(bw)
	case "jsonl":
		out = ioformat.NewJSONL(bw)
	case "sql":
		out = ioformat.NewSQL(bw, script, sqlExportRows)
	}
	width := 0
	err := run(func(f tile.Frame) error {
		switch {
		case f.Schema != nil:
			width = len(f.Schema.Fields)
			return out.Begin(f.Schema.Fields)
		case f.Batch != nil && width > 0:
			for i := range f.Batch.Rows {
				if err := out.Row(f.Batch.Cells[i*width : (i+1)*width]); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil && width == 0 {
		err = out.Begin(nil) // an object with no fields still makes a valid empty file
	}
	if err == nil {
		err = out.End()
	}
	if err == nil {
		err = bw.Flush()
	}
	if err == nil {
		lw.ensure()
		return
	}
	if !lw.started {
		fail(w, err)
		return
	}
	// The status is sent, so abort the response: a cut-off download must not look complete.
	panic(http.ErrAbortHandler)
}

// lazyWriter sends headers on the first write, so an error before any data still gets a
// proper status.
type lazyWriter struct {
	w       io.Writer
	start   func()
	started bool
}

func (l *lazyWriter) ensure() {
	if !l.started {
		l.started = true
		l.start()
	}
}

func (l *lazyWriter) Write(p []byte) (int, error) {
	l.ensure()
	return l.w.Write(p)
}

// --- import ---

var importTypes = map[string]string{"text/csv": "csv", "application/json": "json", "application/x-ndjson": "jsonl"}

// importRecords adds records from the request body, which is the file itself: CSV with a
// header row, a JSON array of objects, or JSON Lines. Every field must exist in the object.
// The browser confirms first, so the gate's confirmation comes from the confirm parameter.
func (s *Server) importRecords(w http.ResponseWriter, r *http.Request) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	format, ok := importTypes[mt]
	if !ok {
		writeError(w, http.StatusUnsupportedMediaType, "bad_request", "send text/csv, application/json, or application/x-ndjson")
		return
	}
	q := r.URL.Query()
	var ref refJSON
	if err := json.Unmarshal([]byte(q.Get("ref")), &ref); err != nil || len(ref) == 0 {
		fail(w, badf("ref must be a JSON object path"))
		return
	}
	conn, release, err := s.api.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	target := ref.ref()
	l, err := conn.Layout(r.Context(), target)
	if err != nil {
		fail(w, err)
		return
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxImport))
	// Spreadsheets start a file with a byte order mark, which the readers would take as data.
	if b, _ := body.Peek(3); string(b) == "\ufeff" {
		body.Discard(3)
	}
	var rd recordReader
	if format == "csv" {
		rd, err = newCSVReader(body, l, q.Get("emptyNull") != "0")
	} else {
		rd, err = newJSONReader(body, l, format == "jsonl")
	}
	if err != nil {
		fail(w, err)
		return
	}
	sk, err := skipGenerated(rd, l)
	if err != nil {
		fail(w, err)
		return
	}
	confirmed := q.Get("confirm") == "1"
	n, err := conn.Load(r.Context(), target, sk.fields(), sk.next, engine.RunOptions{Confirm: func(engine.Prompt) bool { return confirmed }})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Rows    int64    `json:"rows"`
		Skipped []string `json:"skipped,omitempty"`
	}{n, sk.skipped})
}

// skipping leaves out the fields the store computes, which an export of the same object holds
// but an insert must not name.
type skipping struct {
	recordReader
	keep    []int
	names   []string
	skipped []string
}

func skipGenerated(rd recordReader, l tile.Layout) (*skipping, error) {
	s := &skipping{recordReader: rd}
	s.names, s.keep, s.skipped = project(rd.fields(), generatedFields(l))
	if len(s.keep) == 0 {
		return nil, badf("the file holds only generated fields (%s), which the database computes", strings.Join(s.skipped, ", "))
	}
	return s, nil
}

func (s *skipping) fields() []string { return s.names }

func (s *skipping) next() ([]tile.Value, error) {
	row, err := s.recordReader.next()
	if err != nil || len(s.skipped) == 0 {
		return row, err
	}
	return pick(row, s.keep), nil
}

type recordReader interface {
	fields() []string
	next() ([]tile.Value, error)
}

// checkFields resolves names against the layout, refusing unknown and repeated ones.
func checkFields(l tile.Layout, names []string) ([]tile.ValueKind, error) {
	if len(names) == 0 {
		return nil, badf("the file names no fields")
	}
	kinds := make([]tile.ValueKind, len(names))
	for i, n := range names {
		kind, ok := kindOf(l, n)
		if !ok {
			return nil, badf("%q is not a field of this object", n)
		}
		if slices.Contains(names[:i], n) {
			return nil, badf("field %q appears twice", n)
		}
		if kind == tile.KindNull {
			kind = tile.KindText
		}
		kinds[i] = kind
	}
	return kinds, nil
}

type csvReader struct {
	r         *csv.Reader
	names     []string
	kinds     []tile.ValueKind
	emptyNull bool
	line      int
}

func newCSVReader(body io.Reader, l tile.Layout, emptyNull bool) (*csvReader, error) {
	r := csv.NewReader(body)
	header, err := r.Read()
	if errors.Is(err, io.EOF) {
		return nil, badf("the file is empty")
	}
	if err != nil {
		return nil, badf("reading the header: %v", err)
	}
	kinds, err := checkFields(l, header)
	if err != nil {
		return nil, err
	}
	return &csvReader{r: r, names: header, kinds: kinds, emptyNull: emptyNull, line: 1}, nil
}

func (c *csvReader) fields() []string { return c.names }

func (c *csvReader) next() ([]tile.Value, error) {
	rec, err := c.r.Read()
	if errors.Is(err, io.EOF) {
		return nil, io.EOF
	}
	c.line++
	if err != nil {
		return nil, badf("CSV: %v", err)
	}
	out := make([]tile.Value, len(rec))
	for i, v := range rec {
		switch {
		case v == "" && (c.emptyNull || !takesEmpty(c.kinds[i])):
			out[i] = tile.Value{Kind: tile.KindNull}
		case !utf8.ValidString(v):
			return nil, badf("CSV record %d: field %q is not UTF-8", c.line, c.names[i])
		default:
			raw, err := fieldBytes(c.kinds[i], v)
			if err != nil {
				return nil, badf("CSV record %d: field %q %v", c.line, c.names[i], err)
			}
			out[i] = tile.Value{Kind: c.kinds[i], Raw: raw}
		}
	}
	return out, nil
}

// jsonReader reads objects from a JSON array, or one after another for JSON Lines. Fields
// are the keys of the first object, in order; a later object may leave keys out, which then
// load as NULL.
type jsonReader struct {
	dec    *json.Decoder
	l      tile.Layout
	names  []string
	kinds  []tile.ValueKind
	array  bool
	first  []tile.Value
	record int
}

func newJSONReader(body io.Reader, l tile.Layout, lines bool) (*jsonReader, error) {
	dec := json.NewDecoder(body)
	dec.UseNumber()
	j := &jsonReader{dec: dec, l: l, array: !lines}
	if j.array {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil, badf("the file is empty")
		}
		if d, ok := tok.(json.Delim); err != nil || !ok || d != '[' {
			return nil, badf("a JSON import is an array of objects")
		}
	}
	keys, vals, err := j.object()
	if errors.Is(err, io.EOF) {
		return nil, badf("the file holds no records")
	}
	if err != nil {
		return nil, err
	}
	if j.kinds, err = checkFields(l, keys); err != nil {
		return nil, err
	}
	j.names = keys
	j.first = make([]tile.Value, len(keys))
	for i := range keys {
		if j.first[i], err = j.value(i, vals[i]); err != nil {
			return nil, err
		}
	}
	return j, nil
}

func (j *jsonReader) fields() []string { return j.names }

// object reads the next object's keys and raw values in order.
func (j *jsonReader) object() ([]string, []json.RawMessage, error) {
	if j.array && !j.dec.More() {
		if _, err := j.dec.Token(); err != nil { // the closing bracket
			return nil, nil, badf("JSON: %v", err)
		}
		return nil, nil, io.EOF
	}
	tok, err := j.dec.Token()
	if errors.Is(err, io.EOF) {
		if j.array {
			return nil, nil, badf("JSON: the array is not closed")
		}
		return nil, nil, io.EOF
	}
	j.record++
	if d, ok := tok.(json.Delim); err != nil || !ok || d != '{' {
		return nil, nil, badf("JSON record %d is not an object", j.record)
	}
	var keys []string
	var vals []json.RawMessage
	for j.dec.More() {
		tok, err := j.dec.Token()
		if err != nil {
			return nil, nil, badf("JSON record %d: %v", j.record, err)
		}
		var raw json.RawMessage
		if err := j.dec.Decode(&raw); err != nil {
			return nil, nil, badf("JSON record %d: %v", j.record, err)
		}
		keys = append(keys, tok.(string))
		vals = append(vals, raw)
	}
	if _, err := j.dec.Token(); err != nil {
		return nil, nil, badf("JSON record %d: %v", j.record, err)
	}
	return keys, vals, nil
}

// value turns a JSON value into a field value: strings as their text, binary as its base64,
// numbers exactly as written, and objects, arrays, and anything for a JSON field as JSON text.
func (j *jsonReader) value(i int, raw json.RawMessage) (tile.Value, error) {
	raw = bytes.TrimSpace(raw)
	// The decoder would replace invalid UTF-8, which changes the value.
	if !utf8.Valid(raw) {
		return tile.Value{}, badf("JSON record %d: field %q is not UTF-8", j.record, j.names[i])
	}
	var s string
	switch {
	case string(raw) == "null":
		return tile.Value{Kind: tile.KindNull}, nil
	case len(raw) > 0 && raw[0] == '"' && j.kinds[i] != tile.KindJSON: // a JSON string stays JSON
		json.Unmarshal(raw, &s)
	case j.kinds[i] == tile.KindBytes:
		return tile.Value{}, badf("JSON record %d: field %q is not base64", j.record, j.names[i])
	default:
		return tile.Value{Kind: j.kinds[i], Raw: append([]byte(nil), raw...)}, nil
	}
	b, err := fieldBytes(j.kinds[i], s)
	if err != nil {
		return tile.Value{}, badf("JSON record %d: field %q %v", j.record, j.names[i], err)
	}
	return tile.Value{Kind: j.kinds[i], Raw: b}, nil
}

// takesEmpty says whether an empty CSV field can be a value of this kind, rather than NULL.
func takesEmpty(kind tile.ValueKind) bool {
	return kind == tile.KindText || kind == tile.KindBytes || kind == tile.KindOther
}

// fieldBytes is a field's value from its text in a file: binary is base64, as exports write it.
func fieldBytes(kind tile.ValueKind, s string) ([]byte, error) {
	if kind != tile.KindBytes {
		return []byte(s), nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, errors.New("is not base64")
	}
	return b, nil
}

func (j *jsonReader) next() ([]tile.Value, error) {
	if j.first != nil {
		out := j.first
		j.first = nil
		return out, nil
	}
	keys, vals, err := j.object()
	if err != nil {
		return nil, err
	}
	out := make([]tile.Value, len(j.names))
	for i := range out {
		out[i] = tile.Value{Kind: tile.KindNull}
	}
	for k, key := range keys {
		i := slices.Index(j.names, key)
		if i < 0 {
			if _, known := kindOf(j.l, key); known {
				return nil, badf("JSON record %d has field %q, which the first record lacks", j.record, key)
			}
			return nil, badf("JSON record %d: %q is not a field of this object", j.record, key)
		}
		if out[i], err = j.value(i, vals[k]); err != nil {
			return nil, err
		}
	}
	return out, nil
}
