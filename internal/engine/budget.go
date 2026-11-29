package engine

import "github.com/arunksoman/tessera/tile"

const (
	// ResultRows and ResultBytes bound what a front-end holds on screen: rows per statement,
	// and bytes per script run. HeldBytes bounds everything it holds across tabs.
	ResultRows  = 50_000
	ResultBytes = 64 << 20
	HeldBytes   = 256 << 20
	// BrowseBytes ends a browse page early, so a page of large records stays small.
	BrowseBytes = 8 << 20

	// PreviewBytes is how much of a value a front-end holds until someone asks for all of it, and
	// ValueBytes how much it then shows or edits.
	PreviewBytes = 64 << 10
	ValueBytes   = 1 << 20

	// cellBytes is charged for every cell, so NULLs and empty strings are not free.
	cellBytes = 32
	// Once a run's bytes are spent, each later statement still shows a few small rows, so a
	// count after a large SELECT is not lost.
	floorRows  = 100
	floorBytes = 64 << 10
)

// Budget decides how many of a run's rows a front-end keeps.
type Budget struct {
	rows, bytes         int
	stmt                int
	stmtRows, stmtBytes int
	used                int
}

// NewBudget allows rows per statement and bytes per run.
func NewBudget(rows, bytes int) *Budget { return &Budget{rows: rows, bytes: bytes} }

// Rows is how many rows of the current statement were kept.
func (b *Budget) Rows() int { return b.stmtRows }

// Cost is what a row counts for against a budget.
func Cost(row []tile.Value) int {
	n := cellBytes * len(row)
	for _, c := range row {
		n += len(c.Raw)
	}
	return n
}

// Take returns the rows of batch to keep, and whether any were dropped. A sink that dropped
// rows returns ErrStop.
func (b *Budget) Take(stmt int, batch *tile.Batch) (tile.Batch, bool) {
	if stmt != b.stmt {
		b.stmt, b.stmtRows, b.stmtBytes = stmt, 0, 0
	}
	if batch.Rows == 0 {
		return *batch, false
	}
	width := len(batch.Cells) / batch.Rows
	n := 0
	for n < batch.Rows && b.stmtRows < b.rows {
		cost := Cost(batch.Cells[n*width : (n+1)*width])
		// The first row of a run always fits, so a page of one huge record still advances.
		within := b.used == 0 || b.used+cost <= b.bytes
		floor := b.stmtRows < floorRows && b.stmtBytes+cost <= floorBytes
		if !within && !floor {
			break
		}
		b.used += cost
		b.stmtBytes += cost
		b.stmtRows++
		n++
	}
	return tile.Batch{Rows: n, Cells: batch.Cells[:n*width]}, n < batch.Rows
}
