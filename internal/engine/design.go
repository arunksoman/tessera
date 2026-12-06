package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/arunksoman/tessera/tile"
)

// Classify says what a statement does, as the safety gate sees it.
func (c *Conn) Classify(stmt string) tile.Classification {
	return c.conn.Language().Classify(stmt)
}

func (c *Conn) designer() (tile.Designer, error) {
	tree := c.conn.Tree()
	if tree == nil {
		return nil, ErrUnsupported
	}
	d, ok := tree.(tile.Designer)
	if !ok {
		return nil, ErrUnsupported
	}
	return d, nil
}

// Structure describes an object's fields, indexes, relations, and triggers.
func (c *Conn) Structure(ctx context.Context, ref tile.ObjectRef) (tile.Structure, error) {
	d, err := c.designer()
	if err != nil {
		return tile.Structure{}, err
	}
	return d.DescribeStructure(ctx, ref)
}

// CreateScript returns text that creates the object as it is now.
func (c *Conn) CreateScript(ctx context.Context, ref tile.ObjectRef) (string, error) {
	d, err := c.designer()
	if err != nil {
		return "", err
	}
	return d.CreateScript(ctx, ref)
}

// PlanStructure turns structure changes into exact steps, with no side effects. Apply runs
// them, through the gate, like edits.
func (c *Conn) PlanStructure(ref tile.ObjectRef, changes []tile.StructureChange) (*Pending, error) {
	d, err := c.designer()
	if err != nil {
		return nil, err
	}
	p, err := d.PlanStructure(ref, changes)
	if err != nil {
		return nil, err
	}
	if len(p.Steps) == 0 {
		return nil, errors.New("nothing to change")
	}
	return &Pending{Plan: p, hash: planHash(p)}, nil
}

// InsertScript renders records as text that adds them, for an SQL export.
func (c *Conn) InsertScript(ref tile.ObjectRef, fields []string, rows [][]tile.Value) (string, error) {
	l, ok := c.conn.(tile.Loader)
	if !ok {
		return "", ErrUnsupported
	}
	return l.InsertScript(ref, fields, rows)
}

// CanInsertScript reports whether InsertScript is supported, so an export can fail before
// it starts.
func (c *Conn) CanInsertScript() bool {
	_, ok := c.conn.(tile.Loader)
	return ok
}

const (
	loadRows = 500
	// SQLite allows 32766 bound values in one statement, PostgreSQL and MySQL 65535.
	loadValues = 30_000
	// exportPage is the page size for stores paged by a server cursor. Other stores stream
	// the whole object from one request.
	exportPage = 10_000
)

// Load adds records read from next until it returns io.EOF, in batches on one session. Every
// batch passes the gate. Where the tile's plan is atomic, all records go in one transaction,
// so a failure adds none. It returns how many records were added.
//
// Once a batch reaches the server, the import is one history and audit entry, with the number
// of records added and any error, rather than one per batch, which would push the user's own
// statements out of history. A plan that runs in one transaction is recorded before it
// commits, so if the entry cannot be written nothing is added, as for any audited write.
func (c *Conn) Load(ctx context.Context, ref tile.ObjectRef, fields []string, next func() ([]tile.Value, error), opt RunOptions) (int64, error) {
	start := time.Now()
	names := make([]string, len(ref.Path))
	for i, s := range ref.Path {
		names[i] = s.Name
	}
	recorded := false
	record := func(n int64, err error) error {
		text := fmt.Sprintf("-- import into %s (%s): %d records added", strings.Join(names, "."), strings.Join(fields, ", "), n)
		recErr := c.record(c.conn.Language(), text, tile.Classification{}, start, 0, n, err)
		recorded = recErr == nil
		return recErr
	}
	ran := false
	n, err := c.load(ctx, ref, fields, next, opt, &ran, record)
	if !ran || recorded {
		return n, err
	}
	if recErr := record(n, err); recErr != nil {
		err = errors.Join(err, fmt.Errorf("the import ended, but recording it failed: %w", recErr))
	}
	return n, err
}

// load records the import itself only before committing a plan that runs in one
// transaction; Load records every other ending.
func (c *Conn) load(ctx context.Context, ref tile.ObjectRef, fields []string, next func() ([]tile.Value, error), opt RunOptions, ran *bool, record func(int64, error) error) (int64, error) {
	l, ok := c.conn.(tile.Loader)
	if !ok {
		return 0, ErrUnsupported
	}
	if len(fields) == 0 {
		return 0, errors.New("no fields to load")
	}
	batch := max(1, min(loadRows, loadValues/len(fields)))
	lang := c.conn.Language()
	var (
		sess  tile.Session
		first tile.Plan
		total int64
		// partial is set when the server ran a batch and it failed.
		partial bool
		rows    = make([][]tile.Value, 0, batch)
	)
	control := func(ctx context.Context, req tile.Request) error {
		if req.Text == "" || sess == nil {
			return nil
		}
		_, _, err := execute(ctx, sess, req, func(int, tile.Frame) error { return nil }, 0, nil)
		return err
	}
	flush := func() error {
		if len(rows) == 0 {
			return nil
		}
		p, err := l.InsertPlan(ref, fields, rows)
		if err != nil {
			return err
		}
		classes := make([]tile.Classification, len(p.Steps))
		for i, st := range p.Steps {
			classes[i] = lang.Classify(st.Request.Text)
			if err := c.gate(st.Request.Text, classes[i], opt.Confirm); err != nil {
				return err
			}
		}
		if sess == nil {
			if sess, err = c.conn.Session(ctx, tile.SessionOptions{}); err != nil {
				return err
			}
			first = p
			if err := control(ctx, p.Begin); err != nil {
				return err
			}
		}
		for _, st := range p.Steps {
			*ran = true
			_, affected, err := execute(ctx, sess, st.Request, func(int, tile.Frame) error { return nil }, 0, nil)
			if err == nil && st.ExpectRows >= 0 && affected != st.ExpectRows {
				err = fmt.Errorf("%w: a batch added %d records, want %d", ErrConflict, affected, st.ExpectRows)
			}
			if err != nil {
				// A server may keep the records of a refused batch before the bad one, as
				// MySQL does on a table without transactions.
				partial = true
				return err
			}
		}
		total += int64(len(rows))
		rows = rows[:0]
		return nil
	}
	fail := func(cause error) (int64, error) {
		if sess == nil {
			return 0, fmt.Errorf("%w; nothing was added", cause)
		}
		defer sess.Close()
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if first.Atomicity == tile.AtomicAll {
			total = 0
		}
		switch {
		case first.Atomicity == tile.AtomicAll || total == 0 && !partial:
			cause = fmt.Errorf("%w; nothing was added", cause)
		case total == 0:
			cause = fmt.Errorf("%w; some records of the failing batch may have been added and stay", cause)
		case partial:
			cause = fmt.Errorf("%w; at least the %d records before the failing batch were added and stay, and some of that batch may too", cause, total)
		default:
			cause = fmt.Errorf("%w; the %d records before it were added and stay", cause, total)
		}
		return total, errors.Join(cause, control(rctx, first.Rollback))
	}
	for {
		row, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(err)
		}
		if len(row) != len(fields) {
			return fail(fmt.Errorf("record %d has %d values, want %d", total+int64(len(rows))+1, len(row), len(fields)))
		}
		rows = append(rows, row)
		if len(rows) == batch {
			if err := flush(); err != nil {
				return fail(err)
			}
		}
	}
	if err := flush(); err != nil {
		return fail(err)
	}
	if sess == nil {
		return 0, nil
	}
	defer sess.Close()
	if first.Atomicity == tile.AtomicAll {
		if err := record(total, nil); err != nil {
			return fail(fmt.Errorf("recording the import: %w", err))
		}
	}
	if err := control(ctx, first.Commit); err != nil {
		n, err := fail(err)
		// The entry already written says the records were added; a second one says they were not.
		if recErr := record(n, err); recErr != nil {
			err = errors.Join(err, fmt.Errorf("recording the failed commit: %w", recErr))
		}
		return n, err
	}
	return total, nil
}

// ReadStatement returns one statement of a script, for ExportStatement. It must only read,
// because an export runs it again.
func (c *Conn) ReadStatement(text string, index int) (string, error) {
	lang := c.conn.Language()
	spans := lang.Split(text)
	if index < 0 || index >= len(spans) {
		return "", fmt.Errorf("the script has no statement %d", index+1)
	}
	stmt := text[spans[index].Start:spans[index].End]
	if class := lang.Classify(stmt); !class.ReadOnly || class.Risk != tile.RiskNone {
		return "", fmt.Errorf("%w: %s", ErrNotRead, class.Reason)
	}
	return stmt, nil
}

// ExportStatement runs one reading statement again on its own read-only session and streams
// every row, so it sees neither an editor's open transaction nor its temporary objects.
func (c *Conn) ExportStatement(ctx context.Context, stmt string, sink func(tile.Frame) error) error {
	stmt, err := c.ReadStatement(stmt, 0)
	if err != nil {
		return err
	}
	start := time.Now()
	lang := c.conn.Language()
	sess, err := c.conn.Session(ctx, tile.SessionOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer sess.Close()
	rows, affected, err := execute(ctx, sess, tile.Request{Text: stmt}, func(_ int, f tile.Frame) error { return sink(f) }, 0, nil)
	if recErr := c.record(lang, stmt, lang.Classify(stmt), start, rows, affected, err); recErr != nil && err == nil {
		err = fmt.Errorf("recording statement: %w", recErr)
	}
	return err
}

// Export streams every record of an object on read-only sessions: one Schema frame, then
// Batches. Like Browse, it is engine-generated reading, so it skips the gate and history.
func (c *Conn) Export(ctx context.Context, ref tile.ObjectRef, sink func(tile.Frame) error) error {
	l, err := c.Layout(ctx, ref)
	if err != nil {
		return err
	}
	q := tile.BrowseQuery{Limit: math.MaxInt}
	if l.Paging == tile.PagingCursor {
		q.Limit = exportPage
	}
	var schema bool
	var read int64
	for {
		rows, cursor := 0, ""
		err := c.Browse(ctx, ref, l, q, func(f tile.Frame) error {
			switch {
			case f.Schema != nil:
				if schema {
					return nil
				}
				schema = true
			case f.Batch != nil:
				rows += f.Batch.Rows
			case f.Done != nil:
				cursor = f.Done.Cursor
				return nil
			}
			return sink(f)
		})
		if err != nil {
			return err
		}
		read += int64(rows)
		if !MorePages(l, rows, q.Limit, cursor) {
			return nil
		}
		q = PageQuery(l, q, nil, read, cursor)
	}
}
