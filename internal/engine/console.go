package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/arunksoman/tessera/tile"
)

// txWait bounds asking a session for its transaction state, which follows a cancel too.
const txWait = 5 * time.Second

// Console is a long-lived session for one editor tab, so SET state, temporary tables, and
// explicit transactions last between runs. It runs one script at a time.
type Console struct {
	c    *Conn
	sess tile.Session
	inTx atomic.Bool // read by the UI while a script runs
}

func (c *Conn) NewConsole() *Console { return &Console{c: c} }

// InTx reports whether a transaction opened in this console is still open.
func (k *Console) InTx() bool { return k.inTx.Load() }

// Close ends the session, which rolls back any open transaction.
func (k *Console) Close() error {
	k.inTx.Store(false)
	if k.sess == nil {
		return nil
	}
	s := k.sess
	k.sess = nil
	return s.Close()
}

// Run gates the script like Conn.Run, then runs it on the pinned session.
func (k *Console) Run(ctx context.Context, text string, opt RunOptions, sink Sink) error {
	stmts, classes, err := k.c.prepare(text, opt.Confirm)
	if err != nil || len(stmts) == 0 {
		return err
	}
	var begin []string
	var beginClass []tile.Classification
	if opt.Begin != "" {
		begin, beginClass, err = k.c.prepare(opt.Begin, opt.Confirm)
		if err != nil {
			return err
		}
		if len(begin) != 1 || beginClass[0].Tx != tile.TxBegin {
			return errors.New("not a statement that opens a transaction")
		}
	}
	if err := k.ensureSession(ctx); err != nil {
		return err
	}
	if opt.Begin != "" && !k.InTx() {
		if err := k.runAll(ctx, begin, beginClass, RunOptions{}, func(int, tile.Frame) error { return nil }); err != nil {
			return err
		}
	}
	return k.runAll(ctx, stmts, classes, opt, sink)
}

func (k *Console) ensureSession(ctx context.Context) error {
	if k.sess != nil {
		p, ok := k.sess.(tile.Pinger)
		if !ok || p.Ping(ctx) == nil {
			return nil
		}
		lost := k.inTx.Load()
		k.Close()
		if lost {
			return ErrSessionLost
		}
	}
	s, err := k.c.conn.Session(ctx, tile.SessionOptions{ReadOnly: k.c.profile.ReadOnly})
	if err != nil {
		return err
	}
	k.sess = s
	return nil
}

// track learns whether a transaction is open after a statement, from the session where it can
// say, also when the statement failed or was cancelled. Otherwise it follows the language's
// account of each statement that succeeded, so it works for any language with transactions, and
// stays off for databases without them.
func (k *Console) track(ctx context.Context, class tile.Classification, failed bool) {
	if r, ok := k.sess.(tile.TxReporter); ok {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txWait)
		in, err := r.InTx(ctx)
		cancel()
		if err == nil {
			k.inTx.Store(in)
			return
		}
	}
	if failed {
		return
	}
	switch class.Tx {
	case tile.TxBegin:
		k.inTx.Store(true)
		return
	case tile.TxEnd:
		k.inTx.Store(false)
		return
	}
	// Without transactional DDL the server commits implicitly.
	if class.Schema && k.inTx.Load() && !k.c.conn.Capabilities()[tile.CapTxDDL].Supported {
		k.inTx.Store(false)
	}
}

// StatementAt returns the statement around a byte offset, or the one before it when the
// offset sits between statements.
func (c *Conn) StatementAt(text string, offset int) string {
	spans := c.conn.Language().Split(text)
	found := ""
	for _, s := range spans {
		if s.Start > offset && found != "" {
			break
		}
		found = text[s.Start:s.End]
	}
	return found
}

// IsDDL reports whether a script changes object structure, so a front-end can refresh its tree.
func (c *Conn) IsDDL(text string) bool {
	lang := c.conn.Language()
	for _, s := range lang.Split(text) {
		if lang.Classify(text[s.Start:s.End]).Schema {
			return true
		}
	}
	return false
}

// Layout describes a browsable object.
func (c *Conn) Layout(ctx context.Context, ref tile.ObjectRef) (tile.Layout, error) {
	b, ok := c.conn.(tile.Browser)
	if !ok {
		return tile.Layout{}, ErrUnsupported
	}
	return b.Layout(ctx, ref)
}

// Keys describes an object's primary and foreign keys.
func (c *Conn) Keys(ctx context.Context, ref tile.ObjectRef) (tile.Keys, error) {
	kd, ok := c.conn.Tree().(tile.KeyDescriber)
	if !ok {
		return tile.Keys{}, ErrUnsupported
	}
	return kd.DescribeKeys(ctx, ref)
}

// Browse streams one page on a read-only session. It is engine-generated reading, so it
// skips the gate and history.
func (c *Conn) Browse(ctx context.Context, ref tile.ObjectRef, l tile.Layout, q tile.BrowseQuery, sink func(tile.Frame) error) error {
	b, ok := c.conn.(tile.Browser)
	if !ok {
		return ErrUnsupported
	}
	req, err := b.BrowseRequest(ref, l, q)
	if err != nil {
		return err
	}
	return c.readOnly(ctx, req, sink)
}

// BrowsePage is Browse for showing: large values come as previews, which Handle and Fetch read in
// full. The fields that order the records stay whole, since the next page starts from them.
func (c *Conn) BrowsePage(ctx context.Context, ref tile.ObjectRef, l tile.Layout, q tile.BrowseQuery, sink func(tile.Frame) error) error {
	b, ok := c.conn.(tile.Browser)
	if !ok {
		return ErrUnsupported
	}
	req, err := b.BrowseRequest(ref, l, q)
	if err != nil {
		return err
	}
	req.Preview = &tile.Preview{Bytes: PreviewBytes}
	for i, f := range l.Fields {
		sorted := slices.ContainsFunc(q.Sort, func(s tile.SortKey) bool { return s.Field == f.Name })
		if sorted || slices.Contains(l.Key, f.Name) {
			req.Preview.Whole = append(req.Preview.Whole, i)
		}
	}
	return c.readOnly(ctx, req, sink)
}

// Handle names one field of a record read by BrowsePage, for Fetch. It is empty when the value
// cannot be read again.
func (c *Conn) Handle(ref tile.ObjectRef, l tile.Layout, record []tile.Value, field int) string {
	f, ok := c.conn.(tile.Fetcher)
	if !ok {
		return ""
	}
	return f.Handle(ref, l, record, field)
}

// ErrGone means the record a value handle named is not there any more.
var ErrGone = errors.New("this record is not there any more; reload to see what is")

// ErrBadHandle means a value handle did not come from this kind of connection.
var ErrBadHandle = errors.New("cannot read this value")

// Fetch reads the value a handle names, or its first max bytes if max is positive. Like Browse,
// it is engine-generated reading on a read-only session.
func (c *Conn) Fetch(ctx context.Context, handle string, max int) (tile.Value, error) {
	f, ok := c.conn.(tile.Fetcher)
	if !ok || handle == "" {
		return tile.Value{}, ErrUnsupported
	}
	req, err := f.FetchRequest(handle)
	if err != nil {
		return tile.Value{}, fmt.Errorf("%w: %w", ErrBadHandle, err)
	}
	if max > 0 {
		req.Preview = &tile.Preview{Bytes: max}
	}
	var out tile.Value
	found := false
	err = c.readOnly(ctx, req, func(f tile.Frame) error {
		if f.Batch == nil || f.Batch.Rows == 0 {
			return nil
		}
		if found || f.Batch.Rows != 1 || len(f.Batch.Cells) != 1 {
			return errors.New("the handle names more than one value")
		}
		found, out = true, f.Batch.Cells[0]
		out.Raw = slices.Clone(out.Raw)
		return nil
	})
	if err == nil && !found {
		err = ErrGone
	}
	return out, err
}

// PageQuery fills in where the next browse page starts, from the rows already read: the last
// row or a count under keyset paging, or the previous page's cursor under cursor paging.
func PageQuery(l tile.Layout, q tile.BrowseQuery, last []tile.Value, read int64, cursor string) tile.BrowseQuery {
	q.After, q.Offset, q.Cursor = nil, 0, ""
	if l.Paging == tile.PagingCursor {
		q.Cursor = cursor
		return q
	}
	if last != nil && len(l.Key) > 0 {
		q.After = last
	} else {
		q.Offset = read
	}
	return q
}

// MorePages reports whether a browse page that returned rows records, and ended with cursor,
// may have a next page.
func MorePages(l tile.Layout, rows, limit int, cursor string) bool {
	if l.Paging == tile.PagingCursor {
		return cursor != ""
	}
	return rows >= limit
}

func (c *Conn) readOnly(ctx context.Context, req tile.Request, sink func(tile.Frame) error) error {
	sess, err := c.conn.Session(ctx, tile.SessionOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer sess.Close()
	_, _, err = execute(ctx, sess, req, func(_ int, f tile.Frame) error { return sink(f) }, 0, nil)
	if errors.Is(err, ErrStop) {
		return nil
	}
	return err
}

// Explain plans one statement without running it.
func (c *Conn) Explain(ctx context.Context, stmt string, format tile.ExplainFormat, sink func(tile.Frame) error) error {
	e, ok := c.conn.(tile.Explainer)
	if !ok {
		return ErrUnsupported
	}
	if spans := c.conn.Language().Split(stmt); len(spans) != 1 {
		return fmt.Errorf("explain takes one statement, got %d", len(spans))
	}
	req := e.ExplainRequest(stmt, format)
	if req.Text == "" {
		return ErrUnsupported
	}
	return c.readOnly(ctx, req, sink)
}

// Pending is a plan awaiting apply. Its hash proves the text previewed is the text run.
type Pending struct {
	Plan tile.Plan
	hash string
}

// PlanChanges turns intended edits into exact steps, with no side effects.
func (c *Conn) PlanChanges(ref tile.ObjectRef, l tile.Layout, cs tile.ChangeSet) (*Pending, error) {
	e, ok := c.conn.(tile.Editor)
	if !ok {
		return nil, ErrUnsupported
	}
	// A preview is not the value: as a key or a guard it matches nothing, and as a new value it
	// would cut the stored one short.
	for _, ch := range cs.Changes {
		cut := slices.ContainsFunc(ch.Key, func(v tile.Value) bool { return v.Truncated })
		for _, m := range []map[string]tile.Value{ch.Old, ch.Set} {
			for _, v := range m {
				cut = cut || v.Truncated
			}
		}
		if cut {
			return nil, errors.New("only a preview of this value is loaded; fetch all of it before editing")
		}
	}
	p, err := e.Plan(ref, l, cs)
	if err != nil {
		return nil, err
	}
	return &Pending{Plan: p, hash: planHash(p)}, nil
}

// Apply runs a previewed plan on one session. Any failure or row-count mismatch rolls the
// whole plan back, where the plan is atomic.
func (c *Conn) Apply(ctx context.Context, p *Pending, opt RunOptions) error {
	if planHash(p.Plan) != p.hash {
		return ErrPlanChanged
	}
	lang := c.conn.Language()
	classes := make([]tile.Classification, len(p.Plan.Steps))
	for i, st := range p.Plan.Steps {
		classes[i] = lang.Classify(st.Request.Text)
		if err := c.gate(st.Preview, classes[i], opt.Confirm); err != nil {
			return err
		}
	}
	sess, err := c.conn.Session(ctx, tile.SessionOptions{})
	if err != nil {
		return err
	}
	defer sess.Close()
	control := func(ctx context.Context, req tile.Request) error {
		if req.Text == "" {
			return nil
		}
		_, _, err := execute(ctx, sess, req, func(int, tile.Frame) error { return nil }, 0, nil)
		return err
	}
	if err := control(ctx, p.Plan.Begin); err != nil {
		return err
	}
	rollback := func(cause error) error {
		// The caller's context may be why this is failing.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return errors.Join(cause, control(rctx, p.Plan.Rollback))
	}
	for i, st := range p.Plan.Steps {
		start := time.Now()
		rows, affected, err := execute(ctx, sess, st.Request, func(int, tile.Frame) error { return nil }, 0, nil)
		if err == nil && st.ExpectRows >= 0 && affected != st.ExpectRows {
			err = fmt.Errorf("%w: change %d matched %d rows, want %d, so the record changed since it was read",
				ErrConflict, i+1, affected, st.ExpectRows)
		}
		// Plan text has placeholders, so no bound value reaches history or audit.
		if recErr := c.record(lang.Redact(st.Request.Text), classes[i], start, rows, affected, err); recErr != nil && err == nil {
			err = fmt.Errorf("recording statement: %w", recErr)
		}
		if classes[i].Schema && c.meta != nil {
			c.meta.Invalidate()
		}
		if err != nil {
			return rollback(applied(err, p.Plan.Atomicity, i))
		}
	}
	if err := control(ctx, p.Plan.Commit); err != nil {
		return rollback(applied(err, p.Plan.Atomicity, len(p.Plan.Steps)))
	}
	return nil
}

// applied adds to a failure what it left in place: nothing where the plan is atomic, and the
// first n changes where each one stands alone, as on a table that cannot roll back.
func applied(err error, a tile.Atomicity, n int) error {
	switch {
	case a == tile.AtomicAll || n == 0:
		return fmt.Errorf("%w; nothing was applied", err)
	case n == 1:
		return fmt.Errorf("%w; change 1 was applied and stays", err)
	}
	return fmt.Errorf("%w; changes 1 to %d were applied and stay", err, n)
}

func planHash(p tile.Plan) string {
	h := sha256.New()
	req := func(r tile.Request) {
		fmt.Fprintf(h, "%d:%s|", len(r.Text), r.Text)
		for _, a := range r.Args {
			fmt.Fprintf(h, "%d/%d:%s|", a.Kind, len(a.Raw), a.Raw)
		}
	}
	req(p.Begin)
	req(p.Commit)
	req(p.Rollback)
	for _, st := range p.Steps {
		req(st.Request)
		fmt.Fprintf(h, "%d|", st.ExpectRows)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Complete returns the text a chosen candidate replaces, and ranked candidates. It may read
// the catalog through ctx, so call it off the UI goroutine.
func (c *Conn) Complete(ctx context.Context, text string, cursor int) (string, []tile.Candidate) {
	lang, ok := c.conn.Language().(tile.Completer)
	if !ok || c.meta == nil {
		return "", nil
	}
	return lang.Complete(text, cursor, c.meta.Catalog(ctx))
}

// Refresh drops cached catalog data.
func (c *Conn) Refresh() {
	if c.meta != nil {
		c.meta.Invalidate()
	}
}
