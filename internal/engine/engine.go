// Package engine holds what every front-end shares: opening profiles, the safety gate,
// statement execution, history, and audit.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/arunksoman/tessera/internal/meta"
	"github.com/arunksoman/tessera/internal/redact"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

var (
	ErrReadOnly     = errors.New("this connection is read-only")
	ErrNeedsConfirm = errors.New("this statement needs confirmation")
	ErrDeclined     = errors.New("declined")
	// ErrStop is returned by a Sink that wants no more of the current statement's rows. It is
	// not a failure, and the script continues with the next statement. The server's work stops
	// only where that is harmless; see RunOptions.OnStop.
	ErrStop         = errors.New("stop reading")
	ErrSessionLost  = errors.New("the connection was lost and the open transaction rolled back")
	ErrConflict     = errors.New("conflict")
	ErrPlanChanged  = errors.New("the plan changed after it was previewed")
	ErrUnsupported  = errors.New("not supported by this connection")
	ErrNotRead      = errors.New("only a statement that reads can run again for an export")
	ErrTooManyConns = errors.New("too many open connections")
)

// EnvProduction raises confirmations on writes.
const EnvProduction = "production"

// SecretName is a profile secret's vault key.
func SecretName(profile, name string) string { return profile + "/" + name }

type Engine struct {
	store *store.Store
	vault *secrets.Vault
	actor string
	tiles map[string]tile.Tile
	files *tile.FileLimit
}

func New(st *store.Store, vault *secrets.Vault, actor string, tiles ...tile.Tile) *Engine {
	m := make(map[string]tile.Tile, len(tiles))
	for _, t := range tiles {
		m[t.Manifest().ID] = t
	}
	return &Engine{store: st, vault: vault, actor: actor, tiles: m}
}

// Tile returns a registered tile.
func (e *Engine) Tile(id string) (tile.Tile, bool) {
	t, ok := e.tiles[id]
	return t, ok
}

// LimitFiles bounds the files that connections opened from now on may reach.
func (e *Engine) LimitFiles(l *tile.FileLimit) { e.files = l }

// Conn is an open profile.
type Conn struct {
	e       *Engine
	profile store.Profile
	conn    tile.Conn
	meta    *meta.Cache
}

const metaTTL = 5 * time.Minute

func (e *Engine) Open(ctx context.Context, profile string) (*Conn, error) {
	p, err := e.store.Profile(profile)
	if err != nil {
		return nil, err
	}
	t, ok := e.tiles[p.Tile]
	if !ok {
		return nil, fmt.Errorf("profile %q uses unknown tile %q", p.Name, p.Tile)
	}
	env := tile.Env{Files: e.files, Secret: func(_ context.Context, name string) ([]byte, error) {
		return e.vault.Get(SecretName(p.Name, name))
	}}
	c, err := t.Open(ctx, tile.ConnConfig{Values: p.Values}, env)
	if err != nil {
		return nil, fmt.Errorf("connecting to %q: %w", p.Name, err)
	}
	if settings, err := e.store.Settings(); err == nil && settings.HistoryKeep > 0 {
		e.store.PruneHistory(settings.HistoryKeep) // a failed prune must not stop a connection
	}
	var cache *meta.Cache
	if tree := c.Tree(); tree != nil {
		cache = meta.New(tree, metaTTL)
	}
	return &Conn{e: e, profile: p, conn: c, meta: cache}, nil
}

// Warnings names weak settings in a profile, such as a TLS mode that allows plaintext.
func (e *Engine) Warnings(p store.Profile) []string {
	if w, ok := e.tiles[p.Tile].(tile.ConfigWarner); ok {
		return w.ConfigWarnings(tile.ConnConfig{Values: p.Values})
	}
	return nil
}

// Store returns the engine's store, for front-ends that manage profiles.
func (e *Engine) Store() *store.Store { return e.store }

// HasSecret reports whether a profile's secret is set, without revealing it.
func (e *Engine) HasSecret(profile, name string) (bool, error) {
	v, err := e.vault.Get(SecretName(profile, name))
	return len(v) > 0, err
}

// ErrSecretNeeded refuses to keep a saved secret for a profile that now reaches another server.
var ErrSecretNeeded = errors.New("a saved secret must be entered again")

// sameServerKeys are the settings that can change while a profile still reaches the same
// server. Tiles name their own fields, so every other setting counts as a server change: a
// saved password would otherwise be sent to a server it was not given for.
var sameServerKeys = []string{"create", "database", "user"}

// SameServerKeys returns the settings that can change without a saved secret being entered
// again, for front-ends that show the rule as a form is filled in.
func SameServerKeys() []string { return slices.Clone(sameServerKeys) }

// serverChange names the first setting that sends p to another server than old, or returns ""
// when it reaches the same one. form is p's tile's form.
func serverChange(old, p store.Profile, form []tile.FormField) string {
	if old.Tile != p.Tile {
		return "database type"
	}
	empty, secret := map[string]string{}, map[string]bool{}
	for _, f := range form {
		secret[f.Name] = f.Type == "secret"
		// A form shows an empty setting as the default, a bool as false, and an enum as its
		// first option, and saves what it shows, so those are the same setting.
		switch {
		case f.Default != "":
			empty[f.Name] = f.Default
		case f.Type == "bool":
			empty[f.Name] = "false"
		case f.Type == "enum" && len(f.Options) > 0:
			empty[f.Name] = f.Options[0]
		}
	}
	value := func(p store.Profile, k string) string {
		if v := p.Values[k]; v != "" {
			return v
		}
		return empty[k]
	}
	keys := slices.Concat(slices.Collect(maps.Keys(old.Values)), slices.Collect(maps.Keys(p.Values)))
	slices.Sort(keys)
	for _, k := range keys {
		if !secret[k] && !slices.Contains(sameServerKeys, k) && value(old, k) != value(p, k) {
			return k
		}
	}
	return ""
}

// SaveProfile saves a profile and its secrets, for every front-end. secrets holds the ones the
// user typed; a secret left out keeps the saved one, but only while the profile still reaches
// the same server: when its tile or any setting outside SameServerKeys changes, a saved secret
// must be entered again. A profile whose tile is not loaded keeps none, since its secrets
// cannot be told from its settings. A profile that a rename or Replace takes the name of
// loses all its secrets, so none of them reach another server.
func (e *Engine) SaveProfile(p store.Profile, opt store.SaveOptions, secrets map[string][]byte) error {
	t, loaded := e.tiles[p.Tile]
	var form, fields []tile.FormField
	if loaded {
		form = t.Manifest().ConnForm.Fields
		for _, f := range form {
			if f.Type == "secret" {
				fields = append(fields, f)
			}
		}
	}
	kept := map[string][]byte{} // saved secrets of the edited profile that stay
	if opt.From != "" {
		old, err := e.store.Profile(opt.From)
		if err != nil {
			return err
		}
		if !loaded {
			names, err := e.vault.Names(opt.From + "/")
			if err != nil {
				return err
			}
			for _, n := range names {
				if n = strings.TrimPrefix(n, opt.From+"/"); len(secrets[n]) == 0 {
					return fmt.Errorf("%w: %s, because the database type %q is not loaded", ErrSecretNeeded, n, p.Tile)
				}
			}
		}
		changed := serverChange(old, p, form)
		for _, f := range fields {
			if len(secrets[f.Name]) > 0 {
				continue
			}
			v, err := e.vault.Get(SecretName(opt.From, f.Name))
			if err != nil {
				return err
			}
			if len(v) == 0 {
				continue
			}
			if changed != "" {
				return fmt.Errorf("%w: %s, because the %s changed", ErrSecretNeeded, f.Label, changed)
			}
			kept[f.Name] = v
		}
	}
	if err := e.store.SaveProfile(p, opt); err != nil {
		return err
	}
	if opt.From != p.Name {
		// A new or renamed profile starts with no secrets: drop any left by a profile it
		// replaced, then bring the edited profile's along.
		if err := e.vault.DeletePrefix(p.Name + "/"); err != nil {
			return err
		}
		for name, v := range kept {
			if err := e.vault.Set(SecretName(p.Name, name), v); err != nil {
				return err
			}
		}
		if opt.From != "" {
			if err := e.vault.DeletePrefix(opt.From + "/"); err != nil {
				return err
			}
		}
	}
	for name, v := range secrets {
		if len(v) > 0 {
			if err := e.vault.Set(SecretName(p.Name, name), v); err != nil {
				return err
			}
		}
	}
	return nil
}

// DeleteProfile removes a profile and every secret it has, whether or not its tile is loaded.
func (e *Engine) DeleteProfile(name string) error {
	if err := e.store.DeleteProfile(name); err != nil {
		return err
	}
	return e.vault.DeletePrefix(name + "/")
}

// Tiles returns the registered tiles sorted by ID.
func (e *Engine) Tiles() []tile.Tile {
	out := make([]tile.Tile, 0, len(e.tiles))
	for _, t := range e.tiles {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b tile.Tile) int { return strings.Compare(a.Manifest().ID, b.Manifest().ID) })
	return out
}

func (c *Conn) Close() error { return c.conn.Close() }

// Lost reports whether the connection ended on its own, as one served by a plugin does when the
// plugin's process exits. Only such connections tell, through a Done channel.
func (c *Conn) Lost() bool {
	d, ok := c.conn.(interface{ Done() <-chan struct{} })
	if !ok {
		return false
	}
	select {
	case <-d.Done():
		return true
	default:
		return false
	}
}

func (c *Conn) Profile() store.Profile { return c.profile }

func (c *Conn) Ping(ctx context.Context) error { return c.conn.Ping(ctx) }

// Tree returns the object tree.
func (c *Conn) Tree() tile.ObjectTree { return c.conn.Tree() }

// Prompt describes a statement awaiting confirmation.
type Prompt struct {
	Statement string
	Class     tile.Classification
	Env       string
}

// Confirm asks the user. A nil Confirm refuses anything that needs confirmation.
type Confirm func(Prompt) bool

type RunOptions struct {
	Confirm Confirm
	// Preview shortens large values, for a result shown rather than written out.
	Preview bool
	// Begin, if set, is the statement that opens a transaction. A Console runs it first when none is
	// open, and the sink does not see it.
	Begin string
	// OnStop, if set, hears about a Sink's ErrStop. With finishing false the statement is
	// cancelled. With finishing true it runs to its end while its rows are discarded, because
	// cancelling it could undo a write or abort the open transaction; the sink still gets
	// Done. Cancelling the context stops it either way.
	OnStop func(stmt int, finishing bool)
}

// Sink receives each statement's frames. Raw bytes are valid only during the call.
type Sink func(statement int, f tile.Frame) error

// Run executes a script. Every statement passes the gate before the first one runs,
// so a refused script has no partial effect.
func (c *Conn) Run(ctx context.Context, text string, opt RunOptions, sink Sink) error {
	stmts, classes, err := c.prepare(text, opt.Confirm)
	if err != nil || len(stmts) == 0 {
		return err
	}
	sess, err := c.conn.Session(ctx, tile.SessionOptions{ReadOnly: c.profile.ReadOnly})
	if err != nil {
		return err
	}
	k := &Console{c: c, sess: sess}
	defer k.Close()
	return k.runAll(ctx, stmts, classes, opt, sink)
}

// Prompts lists the statements in a script that need confirmation, without running any.
// A read-only profile's refusal is returned as an error, since no confirmation lifts it.
func (c *Conn) Prompts(text string) ([]Prompt, error) {
	var out []Prompt
	_, _, err := c.prepare(text, func(p Prompt) bool { out = append(out, p); return true })
	return out, err
}

func (c *Conn) prepare(text string, confirm Confirm) ([]string, []tile.Classification, error) {
	lang := c.conn.Language()
	spans := lang.Split(text)
	stmts := make([]string, len(spans))
	classes := make([]tile.Classification, len(spans))
	for i, s := range spans {
		stmts[i] = text[s.Start:s.End]
		classes[i] = lang.Classify(stmts[i])
		if err := c.gate(stmts[i], classes[i], confirm); err != nil {
			return nil, nil, err
		}
	}
	return stmts, classes, nil
}

func (k *Console) runAll(ctx context.Context, stmts []string, classes []tile.Classification, opt RunOptions, sink Sink) error {
	c, lang := k.c, k.c.conn.Language()
	var preview *tile.Preview
	if opt.Preview {
		preview = &tile.Preview{Bytes: PreviewBytes}
	}
	for i, stmt := range stmts {
		start := time.Now()
		onStop := func() bool {
			finish := !classes[i].ReadOnly || k.InTx()
			if opt.OnStop != nil {
				opt.OnStop(i, finish)
			}
			return finish
		}
		rows, affected, err := execute(ctx, k.sess, tile.Request{Text: stmt, Preview: preview}, sink, i, onStop)
		if errors.Is(err, ErrStop) {
			err = nil
		}
		k.track(ctx, classes[i], err != nil)
		if recErr := c.record(lang, stmt, classes[i], start, rows, affected, err); recErr != nil && err == nil {
			err = fmt.Errorf("recording statement: %w", recErr)
		}
		if err != nil {
			return err
		}
		if classes[i].Schema && c.meta != nil {
			c.meta.Invalidate()
		}
	}
	return nil
}

func (c *Conn) gate(stmt string, class tile.Classification, confirm Confirm) error {
	if c.profile.ReadOnly && !class.ReadOnly {
		return fmt.Errorf("%w: %s", ErrReadOnly, class.Reason)
	}
	needs := class.Risk == tile.RiskDestructive || (c.profile.Env == EnvProduction && class.Risk != tile.RiskNone)
	if !needs {
		return nil
	}
	if confirm == nil {
		return fmt.Errorf("%w: %s", ErrNeedsConfirm, class.Reason)
	}
	if !confirm(Prompt{Statement: stmt, Class: class, Env: c.profile.Env}) {
		return ErrDeclined
	}
	return nil
}

// execute runs one request. When the sink returns ErrStop, onStop says whether to discard the
// remaining rows instead of stopping the server; a nil onStop never does.
func execute(ctx context.Context, sess tile.Session, req tile.Request, sink Sink, index int, onStop func() bool) (rows, affected int64, err error) {
	st, err := sess.Execute(ctx, req)
	if err != nil {
		return 0, 0, err
	}
	defer st.Close()
	discarding := false
	for {
		f, err := st.Next(ctx)
		if errors.Is(err, io.EOF) {
			return rows, affected, nil
		}
		if err != nil {
			return rows, affected, err
		}
		if f.Batch != nil {
			rows += int64(f.Batch.Rows)
			if req.Preview != nil {
				// The tile may have done this already, or not know how.
				b := req.Preview.Cut(*f.Batch)
				f.Batch = &b
			}
		}
		if f.Done != nil && f.Done.HasAffected {
			affected = f.Done.RowsAffected
		}
		if discarding && f.Done == nil {
			continue
		}
		err = sink(index, f)
		if errors.Is(err, ErrStop) && f.Done == nil && onStop != nil && onStop() {
			discarding = true
			continue
		}
		if err != nil {
			return rows, affected, err
		}
	}
}

// record keeps redacted text only, so history and audit never hold a password.
func (c *Conn) record(lang tile.Language, stmt string, class tile.Classification, start time.Time, rows, affected int64, runErr error) error {
	redacted := lang.Redact(stmt)
	msg := ""
	if runErr != nil {
		msg = storedError(stmt, redacted, runErr.Error())
	}
	var err error
	if !c.profile.NoHistory {
		err = c.e.store.AddHistory(store.HistoryEntry{
			Profile: c.profile.Name, Statement: redacted, ElapsedMS: time.Since(start).Milliseconds(), Rows: rows + affected, Error: msg,
		})
	}
	if class.ReadOnly {
		return err
	}
	return errors.Join(err, c.e.store.AddAudit(store.AuditEntry{
		Actor: c.e.actor, Profile: c.profile.Name, Statement: redacted, Rows: affected, Error: msg,
	}))
}

// storedError is the error text kept in history and audit. Databases quote the statement in
// errors, so when redaction hid part of it, or it did not parse and redaction may have missed
// a secret, quoted text is cut from each line. The caller still gets the whole error.
func storedError(stmt, redacted, msg string) string {
	msg = redact.Text(msg)
	if redacted == stmt && !strings.Contains(strings.ToLower(msg), "syntax") {
		return msg
	}
	lines := strings.Split(msg, "\n")
	for i, l := range lines {
		first := strings.IndexAny(l, "'\"`")
		if first < 0 {
			continue
		}
		last := strings.LastIndexAny(l, "'\"`")
		if last == first {
			last = len(l) - 1 // an unclosed quote runs to the end of the line
		}
		lines[i] = l[:first] + quotedHidden + l[last+1:]
	}
	return strings.Join(lines, "\n")
}

const quotedHidden = "[quoted text hidden]"
