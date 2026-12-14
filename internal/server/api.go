package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

const (
	browseLimit    = 200
	browseMax      = 1000
	treePage       = 500
	connectTimeout = 15 * time.Second
	consoleIdle    = 30 * time.Minute
	planTTL        = 30 * time.Minute
	maxBody        = 4 << 20
	// maxPlan holds the old and new text of an edited value at its largest, escaped as JSON.
	maxPlan = 16 << 20
)

// api holds the state behind /api: shared connections, one console per editor tab, and
// plans awaiting apply.
type api struct {
	e *engine.Engine
	// allowFiles permits form fields that name files on this machine. Only a loopback
	// server allows them, since there the browser user owns the machine.
	allowFiles bool
	// files, if set, bounds the files a profile may name. With a folder, a server that is not
	// on loopback takes file fields inside it.
	files    *tile.FileLimit
	mgr      *engine.Manager
	mu       sync.Mutex
	consoles map[string]*console
	plans    map[string]*pendingPlan
	exports  map[string]*pendingExport
}

type console struct {
	mu      sync.Mutex // held while a script runs
	profile string
	k       *engine.Console
	conn    *engine.Conn
	release func()
	last    time.Time
	closed  bool // a request that found it before it was closed must not use it
}

type pendingPlan struct {
	session, profile string
	p                *engine.Pending
	created          time.Time
}

func newAPI(e *engine.Engine) *api {
	return &api{e: e, mgr: engine.NewManager(e, 16, 10*time.Minute), consoles: map[string]*console{}, plans: map[string]*pendingPlan{}, exports: map[string]*pendingExport{}}
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/version", s.version)
	mux.HandleFunc("GET /api/tiles", s.tiles)
	mux.HandleFunc("GET /api/profiles", s.profiles)
	mux.HandleFunc("GET /api/files", s.files)
	mux.HandleFunc("PUT /api/profiles/{name}", s.saveProfile)
	mux.HandleFunc("DELETE /api/profiles/{name}", s.deleteProfile)
	mux.HandleFunc("POST /api/conns/{name}/tree", s.tree)
	mux.HandleFunc("POST /api/conns/{name}/keys", s.keys)
	mux.HandleFunc("POST /api/conns/{name}/browse", s.browse)
	mux.HandleFunc("POST /api/conns/{name}/value", s.value)
	mux.HandleFunc("GET /api/conns/{name}/value", s.valueDownload)
	mux.HandleFunc("POST /api/conns/{name}/exec", s.exec)
	mux.HandleFunc("GET /api/conns/{name}/tabs/{tab}", s.tabState)
	mux.HandleFunc("DELETE /api/conns/{name}/tabs/{tab}", s.closeTab)
	mux.HandleFunc("POST /api/conns/{name}/plan", s.plan)
	mux.HandleFunc("POST /api/conns/{name}/apply", s.apply)
	mux.HandleFunc("POST /api/conns/{name}/structure", s.structure)
	mux.HandleFunc("POST /api/conns/{name}/structure/plan", s.planStructure)
	mux.HandleFunc("POST /api/conns/{name}/script", s.createScript)
	mux.HandleFunc("GET /api/conns/{name}/export", s.export)
	mux.HandleFunc("POST /api/conns/{name}/export", s.prepareExport)
	mux.HandleFunc("GET /api/conns/{name}/export/{id}", s.exportStatement)
	mux.HandleFunc("POST /api/conns/{name}/import", s.importRecords)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "", "no such API")
	})
}

// Close ends every console and connection.
func (s *Server) Close() {
	if s.api == nil {
		return
	}
	a := s.api
	a.mu.Lock()
	for key, c := range a.consoles {
		c.close()
		delete(a.consoles, key)
	}
	a.mu.Unlock()
	a.mgr.Close()
}

// sweep closes consoles and plans left idle, and idle connections.
func (a *api) sweep(now time.Time) {
	a.mu.Lock()
	for key, c := range a.consoles {
		if now.Sub(c.last) > consoleIdle && c.mu.TryLock() {
			c.close()
			c.mu.Unlock()
			delete(a.consoles, key)
		}
	}
	for id, p := range a.plans {
		if now.Sub(p.created) > planTTL {
			delete(a.plans, id)
		}
	}
	for id, p := range a.exports {
		if now.Sub(p.created) > planTTL {
			delete(a.exports, id)
		}
	}
	a.mu.Unlock()
	a.mgr.CloseIdle()
}

func (c *console) close() {
	c.closed = true
	c.k.Close()
	c.release()
}

// --- errors and JSON ---

type errorJSON struct {
	Error   string       `json:"error"`
	Code    string       `json:"code,omitempty"`
	Prompts []promptJSON `json:"prompts,omitempty"`
}

type promptJSON struct {
	Statement string `json:"statement"`
	Verb      string `json:"verb"`
	Reason    string `json:"reason"`
	Risk      string `json:"risk"`
	Env       string `json:"env,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorJSON{Error: msg, Code: code})
}

// badRequest marks an error as the caller's fault.
type badRequest struct{ error }

func badf(format string, args ...any) error { return badRequest{fmt.Errorf(format, args...)} }

// fail maps an error to a status. Database errors pass through as messages, since the
// database's own wording is what the user needs.
func fail(w http.ResponseWriter, err error) {
	var bad badRequest
	switch {
	case errors.As(err, &bad), errors.Is(err, engine.ErrNotRead), errors.Is(err, engine.ErrBadHandle):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, errNoProfile), errors.Is(err, engine.ErrGone):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, engine.ErrReadOnly):
		writeError(w, http.StatusForbidden, "read_only", err.Error())
	case errors.Is(err, engine.ErrNeedsConfirm), errors.Is(err, engine.ErrDeclined):
		writeError(w, http.StatusConflict, "confirm", err.Error())
	case errors.Is(err, engine.ErrConflict), errors.Is(err, engine.ErrPlanChanged):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, engine.ErrUnsupported):
		writeError(w, http.StatusNotImplemented, "unsupported", err.Error())
	case errors.Is(err, engine.ErrTooManyConns):
		writeError(w, http.StatusServiceUnavailable, "busy", err.Error())
	case errors.Is(err, context.Canceled):
		// The browser went away; nobody reads this.
	default:
		writeError(w, http.StatusBadGateway, "database", err.Error())
	}
}

var errNoProfile = errors.New("no such connection")

// readJSON decodes a JSON body strictly. Requiring the JSON type also keeps out plain
// cross-site form posts, on top of CrossOriginProtection.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return readJSONMax(w, r, v, maxBody)
}

func readJSONMax(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "bad_request", "send application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "bad JSON: "+err.Error())
		return false
	}
	return true
}

func sessionOf(r *http.Request) string {
	s, _ := r.Context().Value(sessionKey{}).(string)
	return s
}

// version answers only signed-in browsers, like the rest of /api, so the exact build is not
// shown to anyone who can merely reach the port.
func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"version": s.cfg.Version})
}

// --- tiles and profiles ---

type tileJSON struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Style tile.Style      `json:"style"`
	Form  []formFieldJSON `json:"form"`
	// Version and Stability are a plugin's; built-in tiles have neither.
	Version   string `json:"version,omitempty"`
	Stability string `json:"stability,omitempty"`
	// SameServer names the settings that can change while a saved secret is kept, so the
	// form can say when one must be typed again. Changing any other asks for it.
	SameServer []string `json:"sameServer"`
}

type formFieldJSON struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Required bool     `json:"required,omitempty"`
	Options  []string `json:"options,omitempty"`
	Default  string   `json:"default,omitempty"`
}

func (s *Server) tiles(w http.ResponseWriter, r *http.Request) {
	out := []tileJSON{}
	for _, t := range s.api.e.Tiles() {
		m := t.Manifest()
		tj := tileJSON{ID: m.ID, Name: m.Name, Style: m.Style, Form: []formFieldJSON{}, Version: m.Version, Stability: m.Stability,
			SameServer: engine.SameServerKeys()}
		for _, f := range m.ConnForm.Fields {
			tj.Form = append(tj.Form, formFieldJSON{f.Name, f.Label, f.Type, f.Required, f.Options, f.Default})
		}
		out = append(out, tj)
	}
	writeJSON(w, http.StatusOK, out)
}

type profileJSON struct {
	Name      string            `json:"name"`
	Tile      string            `json:"tile"`
	Env       string            `json:"env,omitempty"`
	Color     string            `json:"color,omitempty"`
	ReadOnly  bool              `json:"readOnly"`
	NoHistory bool              `json:"noHistory"`
	Values    map[string]string `json:"values"`
	// Secrets says which secrets are set. Their values never leave the server.
	Secrets  map[string]bool `json:"secrets"`
	Warnings []string        `json:"warnings,omitempty"`
}

func (s *Server) describeProfile(p store.Profile) profileJSON {
	out := profileJSON{Name: p.Name, Tile: p.Tile, Env: p.Env, Color: p.Color, ReadOnly: p.ReadOnly, NoHistory: p.NoHistory,
		Values: p.Values, Secrets: map[string]bool{}, Warnings: s.api.e.Warnings(p)}
	if out.Values == nil {
		out.Values = map[string]string{}
	}
	if t, ok := s.api.e.Tile(p.Tile); ok {
		for _, f := range t.Manifest().ConnForm.Fields {
			if f.Type == "secret" {
				has, _ := s.api.e.HasSecret(p.Name, f.Name)
				out.Secrets[f.Name] = has
			}
		}
	}
	return out
}

func (s *Server) profiles(w http.ResponseWriter, r *http.Request) {
	ps, err := s.api.e.Store().Profiles()
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]profileJSON, 0, len(ps))
	for _, p := range ps {
		out = append(out, s.describeProfile(p))
	}
	writeJSON(w, http.StatusOK, out)
}

type saveProfileJSON struct {
	From      string            `json:"from"`
	Tile      string            `json:"tile"`
	Env       string            `json:"env"`
	Color     string            `json:"color"`
	ReadOnly  bool              `json:"readOnly"`
	NoHistory bool              `json:"noHistory"`
	Values    map[string]string `json:"values"`
	Secrets   map[string]string `json:"secrets"`
}

var envs = []string{"", "development", "staging", engine.EnvProduction}

// colors is the web app's palette. Profiles store a name from it, never a CSS value, so a
// profile cannot carry styles into the page. web/src/lib/connections.ts has the same list.
var colors = []string{"", "red", "orange", "yellow", "green", "cyan", "blue", "purple", "pink"}

// checkProfile builds settings field by field from the tile's form. Nothing outside the form
// is accepted, so no raw connection string or file-reading option can arrive this way.
func (a *api) checkProfile(name string, in saveProfileJSON) (store.Profile, error) {
	t, ok := a.e.Tile(in.Tile)
	if !ok {
		return store.Profile{}, badf("unknown database type %q", in.Tile)
	}
	if !slices.Contains(envs, in.Env) {
		return store.Profile{}, badf("environment must be one of development, staging, production, or empty")
	}
	if !slices.Contains(colors, in.Color) {
		return store.Profile{}, badf("color must be one of %s, or empty", strings.Join(colors[1:], ", "))
	}
	p := store.Profile{Name: name, Tile: in.Tile, Env: in.Env, Color: in.Color, ReadOnly: in.ReadOnly, NoHistory: in.NoHistory, Values: map[string]string{}}
	fields := map[string]tile.FormField{}
	for _, f := range t.Manifest().ConnForm.Fields {
		fields[f.Name] = f
	}
	for k, v := range in.Values {
		f, ok := fields[k]
		switch {
		case !ok:
			return p, badf("%q is not a setting of %s", k, in.Tile)
		case f.Type == "secret":
			return p, badf("%s is a secret; send it in secrets", f.Label)
		case f.Type == "file" && !a.allowFiles && (a.files == nil || a.files.Dir == "") && strings.TrimSpace(v) != "":
			return p, badf("%s names a file on the server, which only a local tess serve or one with --file-dir allows", f.Label)
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		switch f.Type {
		case "file":
			if err := a.files.Check(v); err != nil {
				return p, badf("%s: %v", f.Label, err)
			}
		case "int":
			if strings.Trim(v, "0123456789") != "" {
				return p, badf("%s must be a number", f.Label)
			}
		case "enum":
			if !slices.Contains(f.Options, v) {
				return p, badf("%s must be one of %s", f.Label, strings.Join(f.Options, ", "))
			}
		case "bool":
			if v != "true" && v != "false" {
				return p, badf("%s must be true or false", f.Label)
			}
		}
		p.Values[k] = v
	}
	for k := range in.Secrets {
		if f, ok := fields[k]; !ok || f.Type != "secret" {
			return p, badf("%q is not a secret of %s", k, in.Tile)
		}
	}
	for _, f := range fields {
		if f.Required && f.Type != "secret" && p.Values[f.Name] == "" {
			return p, badf("%s is required", f.Label)
		}
	}
	return p, nil
}

type savedJSON struct {
	profileJSON
	Connected bool   `json:"connected"`
	Error     string `json:"error,omitempty"`
}

func (s *Server) saveProfile(w http.ResponseWriter, r *http.Request) {
	a := s.api
	var in saveProfileJSON
	if !readJSON(w, r, &in) {
		return
	}
	name := r.PathValue("name")
	p, err := a.checkProfile(name, in)
	if err != nil {
		fail(w, err)
		return
	}
	if in.From != "" && in.From != name {
		if _, err := a.e.Store().Profile(in.From); err != nil {
			fail(w, badf("cannot rename: %v", err))
			return
		}
	}
	secrets := map[string][]byte{}
	for k, v := range in.Secrets {
		if v != "" { // empty keeps the saved secret, where the engine allows it
			secrets[k] = []byte(v)
		}
	}
	// A new or renamed profile never takes another's name: the engine refuses it.
	if err := a.e.SaveProfile(p, store.SaveOptions{From: in.From}, secrets); err != nil {
		fail(w, badRequest{err})
		return
	}
	if in.From != "" && in.From != name {
		a.forget(in.From)
	}
	a.forget(name)

	// Connecting now means a mistake shows while the form is still open.
	out := savedJSON{profileJSON: s.describeProfile(p)}
	ctx, cancel := context.WithTimeout(r.Context(), connectTimeout)
	defer cancel()
	if conn, err := a.e.Open(ctx, name); err != nil {
		out.Error = err.Error()
	} else {
		err = conn.Ping(ctx)
		conn.Close()
		out.Connected = err == nil
		if err != nil {
			out.Error = err.Error()
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// forget closes a profile's idle consoles and its connection, so changed settings take
// effect. A console that is running or holds a transaction moves to the new connection after
// its transaction, at its next run; until then its runs say they used the old settings.
func (a *api) forget(profile string) {
	a.mu.Lock()
	for key, c := range a.consoles {
		if c.profile == profile && c.mu.TryLock() {
			if !c.k.InTx() {
				c.close()
				delete(a.consoles, key)
			}
			c.mu.Unlock()
		}
	}
	a.mu.Unlock()
	a.mgr.Forget(profile)
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	a := s.api
	name := r.PathValue("name")
	if _, err := a.e.Store().Profile(name); err != nil {
		fail(w, fmt.Errorf("%w: %q", errNoProfile, name))
		return
	}
	a.forget(name)
	if err := a.e.DeleteProfile(name); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- connections ---

// acquire opens the profile's shared connection.
func (a *api) acquire(r *http.Request) (*engine.Conn, func(), error) {
	name := r.PathValue("name")
	if _, err := a.e.Store().Profile(name); err != nil {
		return nil, nil, fmt.Errorf("%w: %q", errNoProfile, name)
	}
	ctx, cancel := context.WithTimeout(r.Context(), connectTimeout)
	defer cancel()
	return a.mgr.Acquire(ctx, name)
}

type nodeJSON struct {
	Ref         refJSON `json:"ref"`
	Kind        string  `json:"kind"`
	Label       string  `json:"label"`
	HasChildren bool    `json:"hasChildren"`
	Browsable   bool    `json:"browsable"`
	Detail      string  `json:"detail,omitempty"`
}

func (s *Server) tree(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref    refJSON `json:"ref"`
		Cursor string  `json:"cursor"`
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
	tree := conn.Tree()
	if tree == nil {
		fail(w, engine.ErrUnsupported)
		return
	}
	nodes, next, err := tree.Children(r.Context(), in.Ref.ref(), tile.Page{Cursor: in.Cursor, Limit: treePage})
	if err != nil {
		fail(w, err)
		return
	}
	out := struct {
		Nodes []nodeJSON `json:"nodes"`
		Next  string     `json:"next"`
	}{Nodes: make([]nodeJSON, len(nodes)), Next: next}
	for i, n := range nodes {
		out.Nodes[i] = nodeJSON{encodeRef(n.Ref), n.Kind, n.Label, n.HasChildren, n.Browsable, n.Detail}
	}
	writeJSON(w, http.StatusOK, out)
}

type foreignKeyJSON struct {
	Name         string   `json:"name"`
	Fields       []string `json:"fields"`
	Target       refJSON  `json:"target"`
	TargetFields []string `json:"targetFields"`
}

// keys answers with empty lists when the connection cannot describe keys, since then none
// are known.
func (s *Server) keys(w http.ResponseWriter, r *http.Request) {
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
	k, err := conn.Keys(r.Context(), in.Ref.ref())
	if err != nil && !errors.Is(err, engine.ErrUnsupported) {
		fail(w, err)
		return
	}
	out := struct {
		Primary []string         `json:"primary"`
		Foreign []foreignKeyJSON `json:"foreign"`
	}{Primary: k.Primary, Foreign: make([]foreignKeyJSON, len(k.Foreign))}
	if out.Primary == nil {
		out.Primary = []string{}
	}
	for i, fk := range k.Foreign {
		out.Foreign[i] = foreignKeyJSON{fk.Name, fk.Fields, encodeRef(fk.Target), fk.TargetFields}
	}
	writeJSON(w, http.StatusOK, out)
}

type layoutJSON struct {
	Fields   []fieldJSON `json:"fields"`
	Key      []string    `json:"key"`
	Note     string      `json:"note,omitempty"`
	Estimate int64       `json:"estimate"`
	Shape    string      `json:"shape"`
}

var shapeNames = map[tile.Shape]string{
	tile.ShapeTabular: "table", tile.ShapeDocument: "document", tile.ShapeTree: "tree",
	tile.ShapeKeyValue: "keyvalue", tile.ShapeScalar: "scalar",
}

var filterOps = []tile.FilterOp{tile.OpEq, tile.OpNe, tile.OpLt, tile.OpLe, tile.OpGt, tile.OpGe, tile.OpContains, tile.OpNull, tile.OpNotNull}

func kindOf(l tile.Layout, field string) (tile.ValueKind, bool) {
	for _, f := range l.Fields {
		if f.Name == field {
			return f.Kind, true
		}
	}
	return 0, false
}

func (s *Server) browse(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref  refJSON `json:"ref"`
		Sort []struct {
			Field string `json:"field"`
			Desc  bool   `json:"desc"`
		} `json:"sort"`
		Filter []struct {
			Field string `json:"field"`
			Op    string `json:"op"`
			Value Cell   `json:"value"`
		} `json:"filter"`
		After  []Cell `json:"after"`
		Offset int64  `json:"offset"`
		Cursor string `json:"cursor"`
		Limit  int    `json:"limit"`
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
	ref := in.Ref.ref()
	l, err := conn.Layout(r.Context(), ref)
	if err != nil {
		fail(w, err)
		return
	}
	q := tile.BrowseQuery{Offset: max(0, in.Offset), Limit: in.Limit, Cursor: in.Cursor}
	if q.Limit <= 0 {
		q.Limit = browseLimit
	}
	q.Limit = min(q.Limit, browseMax)
	for _, k := range in.Sort {
		if _, ok := kindOf(l, k.Field); !ok {
			fail(w, badf("unknown field %q", k.Field))
			return
		}
		q.Sort = append(q.Sort, tile.SortKey{Field: k.Field, Desc: k.Desc})
	}
	for _, c := range in.Filter {
		kind, ok := kindOf(l, c.Field)
		if !ok {
			fail(w, badf("unknown field %q", c.Field))
			return
		}
		op := tile.FilterOp(c.Op)
		if !slices.Contains(filterOps, op) {
			fail(w, badf("unknown filter %q", c.Op))
			return
		}
		if c.Value.Cut {
			fail(w, badf("a filter needs the whole value, not a preview"))
			return
		}
		q.Filter = append(q.Filter, tile.Condition{Field: c.Field, Op: op, Value: c.Value.value(kind)})
	}
	if in.After != nil {
		if len(in.After) != len(l.Fields) {
			fail(w, badf("after has %d values, the object has %d fields", len(in.After), len(l.Fields)))
			return
		}
		for i, c := range in.After {
			q.After = append(q.After, c.value(l.Fields[i].Kind))
		}
	}
	out := struct {
		Layout layoutJSON  `json:"layout"`
		Fields []fieldJSON `json:"fields"`
		Rows   [][]Cell    `json:"rows"`
		// More says whether to ask for another page. Cursor, when set, goes back with it.
		More   bool   `json:"more"`
		Cursor string `json:"cursor,omitempty"`
	}{Layout: layoutJSON{encodeFields(l.Fields), l.Key, l.Note, l.Estimate, shapeNames[l.Shape]}, Rows: [][]Cell{}}
	if out.Layout.Key == nil {
		out.Layout.Key = []string{}
	}
	// shortcut: a cursor-paged store's page cannot end early, because the cursor for the rest
	// comes only with Done; when such a tile exists, ask it for fewer records instead.
	budget, cut := engine.NewBudget(q.Limit, engine.BrowseBytes), false
	add := func(b *tile.Batch) {
		rows := encodeRows(b)
		for r, row := range rows {
			for i := range row {
				if row[i].Cut {
					row[i].Handle = conn.Handle(ref, l, b.Cells[r*len(row):(r+1)*len(row)], i)
				}
			}
		}
		out.Rows = append(out.Rows, rows...)
	}
	err = conn.BrowsePage(r.Context(), ref, l, q, func(f tile.Frame) error {
		switch {
		case f.Batch != nil && l.Paging != tile.PagingCursor:
			keep, full := budget.Take(0, f.Batch)
			add(&keep)
			if cut = full; cut {
				return engine.ErrStop
			}
		case f.Schema != nil:
			// A tile may select a column as text to keep the server's form of it, such as a
			// float, so the layout's kind, when it has one, says how to show and edit it.
			fs := slices.Clone(f.Schema.Fields)
			for i := range fs {
				if k, ok := kindOf(l, fs[i].Name); ok && k != tile.KindNull {
					fs[i].Kind = k
				}
			}
			out.Fields = encodeFields(fs)
		case f.Batch != nil:
			add(f.Batch)
		case f.Done != nil:
			out.Cursor = f.Done.Cursor
		}
		return nil
	})
	if err != nil {
		// Bad sort or filter input surfaces from the request builder, before any I/O.
		if strings.HasPrefix(err.Error(), "unknown ") {
			err = badRequest{err}
		}
		fail(w, err)
		return
	}
	out.More = cut || engine.MorePages(l, len(out.Rows), q.Limit, out.Cursor)
	writeJSON(w, http.StatusOK, out)
}

// --- whole values ---

// value answers with a value that a browse page showed a preview of, up to engine.ValueBytes.
// A longer one comes back as a longer preview; valueDownload has all of it.
func (s *Server) value(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Handle string `json:"handle"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	v, err := s.fetch(r, in.Handle, engine.ValueBytes)
	if err != nil {
		fail(w, err)
		return
	}
	out := encodeCell(v)
	if out.Cut {
		out.Handle = in.Handle
	}
	writeJSON(w, http.StatusOK, map[string]Cell{"value": out})
}

func (s *Server) valueDownload(w http.ResponseWriter, r *http.Request) {
	if crossSite(w, r) {
		return
	}
	v, err := s.fetch(r, r.URL.Query().Get("handle"), 0)
	if err != nil {
		fail(w, err)
		return
	}
	// Never a type a browser would render: the value is untrusted.
	ext, mime := "bin", "application/octet-stream"
	if v.Kind != tile.KindBytes && utf8.Valid(v.Raw) {
		ext, mime = "txt", "text/plain; charset=utf-8"
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Disposition", attachment(cmp.Or(r.URL.Query().Get("name"), "value")+"."+ext))
	h.Set("Cache-Control", "no-store")
	w.Write(v.Raw)
}

func (s *Server) fetch(r *http.Request, handle string, limit int) (tile.Value, error) {
	conn, release, err := s.api.acquire(r)
	if err != nil {
		return tile.Value{}, err
	}
	defer release()
	return conn.Fetch(r.Context(), handle, limit)
}

// --- running scripts ---

func consoleKey(r *http.Request, tab string) string {
	return sessionOf(r) + "\x00" + r.PathValue("name") + "\x00" + tab
}

// errLost answers a run on a tab whose connection ended, as when its plugin stopped.
const errLost = "the connection ended, so this tab's session was lost, with any open transaction; run again to start a new session"

// lockedConsole returns the tab's console, locked, or writes why there is none to run on. A
// console whose connection was replaced after a change of settings is replaced too, unless it
// holds a transaction.
func (a *api) lockedConsole(w http.ResponseWriter, r *http.Request, tab string) *console {
	for retried := false; ; retried = true {
		c, err := a.console(r, tab)
		if err != nil {
			fail(w, err)
			return nil
		}
		if !c.mu.TryLock() {
			writeError(w, http.StatusConflict, "busy", "this tab is still running a script")
			return nil
		}
		if c.closed {
			c.mu.Unlock()
			writeError(w, http.StatusConflict, "busy", "this tab was closed")
			return nil
		}
		lost := c.conn.Lost()
		if lost || !retried && !c.k.InTx() && !a.mgr.Current(c.conn) {
			a.mu.Lock()
			if a.consoles[consoleKey(r, tab)] == c {
				delete(a.consoles, consoleKey(r, tab))
			}
			a.mu.Unlock()
			c.close()
			c.mu.Unlock()
			if lost {
				writeError(w, http.StatusConflict, "lost", errLost)
				return nil
			}
			continue
		}
		return c
	}
}

func (a *api) console(r *http.Request, tab string) (*console, error) {
	profile := r.PathValue("name")
	key := consoleKey(r, tab)
	a.mu.Lock()
	c, ok := a.consoles[key]
	a.mu.Unlock()
	if ok {
		return c, nil
	}
	conn, release, err := a.acquire(r)
	if err != nil {
		return nil, err
	}
	c = &console{profile: profile, k: conn.NewConsole(), conn: conn, release: release, last: time.Now()}
	a.mu.Lock()
	defer a.mu.Unlock()
	if prev, ok := a.consoles[key]; ok {
		release() // another request for this tab won the race
		return prev, nil
	}
	a.consoles[key] = c
	return c, nil
}

// tabState says whether the tab has a transaction open. After a cancel, whose response is lost, it
// waits for the cancelled script to stop.
func (s *Server) tabState(w http.ResponseWriter, r *http.Request) {
	a := s.api
	a.mu.Lock()
	c := a.consoles[consoleKey(r, r.PathValue("tab"))]
	a.mu.Unlock()
	inTx := false
	if c != nil {
		for !c.mu.TryLock() {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		inTx = c.k.InTx() && !c.conn.Lost()
		c.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"inTx": inTx})
}

func (s *Server) closeTab(w http.ResponseWriter, r *http.Request) {
	a := s.api
	key := consoleKey(r, r.PathValue("tab"))
	a.mu.Lock()
	c, ok := a.consoles[key]
	if ok {
		delete(a.consoles, key)
	}
	a.mu.Unlock()
	if ok {
		// Wait for a running script to stop; the browser cancels it before closing a tab.
		c.mu.Lock()
		c.close()
		c.mu.Unlock()
	}
	w.WriteHeader(http.StatusNoContent)
}

type execEventJSON struct {
	T           string      `json:"t"`
	Stmt        int         `json:"stmt"`
	Fields      []fieldJSON `json:"fields,omitempty"`
	Rows        [][]Cell    `json:"rows,omitempty"`
	Affected    int64       `json:"affected,omitempty"`
	HasAffected bool        `json:"hasAffected,omitempty"`
	Tag         string      `json:"tag,omitempty"`
	Error       string      `json:"error,omitempty"`
	Code        string      `json:"code,omitempty"`
	InTx        bool        `json:"inTx,omitempty"`
	DDL         bool        `json:"ddl,omitempty"`
	// Finishing marks a truncated statement that runs to its end with its rows discarded.
	Finishing bool `json:"finishing,omitempty"`
	// Stale says the run used the connection's settings from before they changed, because the
	// tab holds a transaction it started then.
	Stale bool `json:"stale,omitempty"`
}

var riskNames = map[tile.Risk]string{tile.RiskNone: "none", tile.RiskWrite: "write", tile.RiskDestructive: "destructive"}

// exec runs a script on the tab's console and streams frames as NDJSON. Every statement
// passes the gate before any runs; statements that need confirmation come back as 409 with
// prompts, and the browser repeats the request naming the statements the user confirmed.
// Closing the request cancels the statement on the server.
func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tab     string   `json:"tab"`
		SQL     string   `json:"sql"`
		Confirm []string `json:"confirm"`
		// Begin, if set, opens a transaction first when the tab has none, for manual commit.
		Begin string `json:"begin"`
		// Budget, if set, is the bytes the browser still has room for across its tabs.
		Budget int `json:"budget"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Tab == "" {
		fail(w, badf("tab is required"))
		return
	}
	c := s.api.lockedConsole(w, r, in.Tab)
	if c == nil {
		return
	}
	defer c.mu.Unlock()
	c.last = time.Now()
	defer func() { c.last = time.Now() }()

	prompts, err := c.conn.Prompts(in.SQL)
	if err != nil {
		fail(w, err)
		return
	}
	var pending []promptJSON
	for _, p := range prompts {
		if !slices.Contains(in.Confirm, p.Statement) {
			pending = append(pending, promptJSON{p.Statement, p.Class.Verb, p.Class.Reason, riskNames[p.Class.Risk], p.Env})
		}
	}
	if len(pending) > 0 {
		writeJSON(w, http.StatusConflict, errorJSON{Error: "needs confirmation", Code: "confirm", Prompts: pending})
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	send := func(ev execEventJSON) error {
		if err := enc.Encode(ev); err != nil {
			return err
		}
		return rc.Flush()
	}
	maxBytes := engine.ResultBytes
	if in.Budget > 0 {
		maxBytes = min(maxBytes, in.Budget)
	}
	budget, at := engine.NewBudget(s.maxRows, maxBytes), -1
	confirm := func(p engine.Prompt) bool { return slices.Contains(in.Confirm, p.Statement) }
	err = c.k.Run(r.Context(), in.SQL, engine.RunOptions{Confirm: confirm, Preview: true, Begin: in.Begin, OnStop: func(stmt int, finishing bool) {
		send(execEventJSON{T: "truncated", Stmt: stmt, Affected: int64(budget.Rows()), Finishing: finishing})
	}}, func(stmt int, f tile.Frame) error {
		at = stmt
		switch {
		case f.Schema != nil:
			return send(execEventJSON{T: "schema", Stmt: stmt, Fields: encodeFields(f.Schema.Fields)})
		case f.Batch != nil:
			b, cut := budget.Take(stmt, f.Batch)
			if b.Rows > 0 {
				if err := send(execEventJSON{T: "rows", Stmt: stmt, Rows: encodeRows(&b)}); err != nil {
					return err
				}
			}
			if cut {
				return engine.ErrStop
			}
		case f.Done != nil:
			return send(execEventJSON{T: "done", Stmt: stmt, Affected: f.Done.RowsAffected, HasAffected: f.Done.HasAffected, Tag: f.Done.Tag})
		}
		return nil
	})
	if err != nil && r.Context().Err() == nil {
		send(execEventJSON{T: "error", Stmt: max(at, 0), Error: err.Error()})
	}
	send(execEventJSON{T: "end", InTx: c.k.InTx(), DDL: c.conn.IsDDL(in.SQL), Stale: !s.api.mgr.Current(c.conn)})
}

// --- edits ---

type changeJSON struct {
	Key []Cell          `json:"key"`
	Old map[string]Cell `json:"old"`
	Set map[string]Cell `json:"set"`
}

func (s *Server) plan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ref     refJSON      `json:"ref"`
		Changes []changeJSON `json:"changes"`
	}
	if !readJSONMax(w, r, &in, maxPlan) {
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
	ref := in.Ref.ref()
	l, err := conn.Layout(r.Context(), ref)
	if err != nil {
		fail(w, err)
		return
	}
	if len(l.Key) == 0 {
		fail(w, badf("this object cannot be edited: %s", l.Note))
		return
	}
	var cs tile.ChangeSet
	for _, ch := range in.Changes {
		if len(ch.Key) != len(l.Key) {
			fail(w, badf("a change needs %d key values", len(l.Key)))
			return
		}
		out := tile.Change{Old: map[string]tile.Value{}, Set: map[string]tile.Value{}}
		for i, k := range ch.Key {
			kind, _ := kindOf(l, l.Key[i])
			out.Key = append(out.Key, k.value(kind))
		}
		for name, v := range ch.Set {
			kind, ok := kindOf(l, name)
			if !ok {
				fail(w, badf("unknown field %q", name))
				return
			}
			old, ok := ch.Old[name]
			if !ok {
				fail(w, badf("a change to %q needs the value it replaces", name))
				return
			}
			out.Set[name] = v.value(kind)
			out.Old[name] = old.value(kind)
		}
		cs.Changes = append(cs.Changes, out)
	}
	p, err := conn.PlanChanges(ref, l, cs)
	if err != nil {
		fail(w, badRequest{err})
		return
	}
	writeJSON(w, http.StatusOK, s.api.keepPlan(r, conn, p))
}

func (s *Server) apply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string `json:"id"`
		Confirm bool   `json:"confirm"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	a := s.api
	a.mu.Lock()
	p, ok := a.plans[in.ID]
	ok = ok && p.session == sessionOf(r) && p.profile == r.PathValue("name")
	a.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such plan; preview the changes again")
		return
	}
	conn, release, err := a.acquire(r)
	if err != nil {
		fail(w, err)
		return
	}
	defer release()
	err = conn.Apply(r.Context(), p.p, engine.RunOptions{Confirm: func(engine.Prompt) bool { return in.Confirm }})
	if errors.Is(err, engine.ErrNeedsConfirm) || errors.Is(err, engine.ErrDeclined) {
		fail(w, err) // the plan stays, so the browser can confirm and apply it
		return
	}
	a.mu.Lock()
	delete(a.plans, in.ID)
	a.mu.Unlock()
	if err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
