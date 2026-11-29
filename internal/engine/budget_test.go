package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

func batchOf(rows, width int, cell string) *tile.Batch {
	b := &tile.Batch{Rows: rows}
	for range rows * width {
		b.Cells = append(b.Cells, tile.Text(cell))
	}
	return b
}

func TestBudgetCapsRowsPerStatement(t *testing.T) {
	b := NewBudget(150, 1<<30)
	if got, cut := b.Take(0, batchOf(100, 2, "x")); got.Rows != 100 || cut {
		t.Fatalf("%d %v", got.Rows, cut)
	}
	if got, cut := b.Take(0, batchOf(50, 2, "x")); got.Rows != 50 || cut {
		t.Fatalf("a result of exactly the cap is complete: %d %v", got.Rows, cut)
	}
	if got, cut := b.Take(0, batchOf(1, 2, "x")); got.Rows != 0 || len(got.Cells) != 0 || !cut {
		t.Fatalf("%d %v", got.Rows, cut)
	}
	if got, cut := b.Take(1, batchOf(100, 2, "x")); got.Rows != 100 || cut || b.Rows() != 100 {
		t.Fatalf("the next statement has its own rows: %d %v", got.Rows, cut)
	}
}

func TestBudgetBytesSpanTheRun(t *testing.T) {
	b := NewBudget(1<<30, 1<<20)
	if got, cut := b.Take(0, batchOf(100, 1, strings.Repeat("x", 100<<10))); got.Rows != 10 || !cut {
		t.Fatalf("%d %v", got.Rows, cut)
	}
	b.used = b.bytes
	// A later statement still shows small rows, but not many, and no large one.
	if got, cut := b.Take(1, batchOf(1, 1, "42")); got.Rows != 1 || cut {
		t.Fatalf("%d %v", got.Rows, cut)
	}
	if got, cut := b.Take(2, batchOf(5000, 1, "x")); got.Rows != floorRows || !cut {
		t.Fatalf("%d %v", got.Rows, cut)
	}
	if got, _ := b.Take(3, batchOf(1, 1, strings.Repeat("x", 100<<10))); got.Rows != 0 {
		t.Fatal("a large row fit a spent budget")
	}
}

func TestBudgetChargesEmptyCells(t *testing.T) {
	b := NewBudget(1<<30, 1<<20)
	got, cut := b.Take(0, &tile.Batch{Rows: 1000, Cells: make([]tile.Value, 1000*1000)})
	if got.Rows > 1<<20/(1000*cellBytes)+1 || !cut {
		t.Fatalf("kept %d rows of NULLs", got.Rows)
	}
}

func TestBudgetKeepsAFirstHugeRow(t *testing.T) {
	b := NewBudget(10, 1<<10)
	if got, cut := b.Take(0, batchOf(2, 1, strings.Repeat("x", 1<<20))); got.Rows != 1 || !cut {
		t.Fatalf("%d %v", got.Rows, cut)
	}
	if got, cut := b.Take(0, &tile.Batch{}); got.Rows != 0 || cut {
		t.Fatal("an empty batch drops nothing")
	}
}

// capped runs text and stops each statement at its first batch, as a full grid does.
func capped(ctx context.Context, k *Console, text string) (finishing []bool, batches, dones int, err error) {
	err = k.Run(ctx, text, RunOptions{
		Confirm: always(true),
		OnStop:  func(_ int, f bool) { finishing = append(finishing, f) },
	}, func(_ int, f tile.Frame) error {
		switch {
		case f.Batch != nil:
			batches++
			return ErrStop
		case f.Done != nil:
			dones++
		}
		return nil
	})
	return
}

func TestStopNeverCancelsAWrite(t *testing.T) {
	fx := setup(t, store.Profile{})
	fx.f.batches = 5
	k := fx.conn.NewConsole()
	defer k.Close()
	finishing, batches, dones, err := capped(context.Background(), k, "UPDATE t SET a=1 WHERE b=2 RETURNING a")
	if err != nil || len(finishing) != 1 || !finishing[0] || batches != 1 || dones != 1 {
		t.Fatalf("finishing %v, batches %d, dones %d, err %v", finishing, batches, dones, err)
	}
	if h, _ := fx.s.History("dev", 1); len(h) != 1 || h[0].Rows != 12 {
		t.Fatalf("discarded rows still count in history: %+v", h)
	}
}

func TestRunWithoutAConsoleKeepsTransactions(t *testing.T) {
	fx := setup(t, store.Profile{})
	stops := map[int]bool{}
	err := fx.conn.Run(context.Background(), "BEGIN; SELECT 1; COMMIT; SELECT 2",
		RunOptions{OnStop: func(i int, f bool) { stops[i] = f }},
		func(i int, f tile.Frame) error {
			if f.Batch != nil && i%2 == 1 {
				return ErrStop
			}
			return nil
		})
	if err != nil || len(stops) != 2 || !stops[1] || stops[3] {
		t.Fatalf("%v %v", stops, err)
	}
}

func TestStopKeepsAnOpenTransaction(t *testing.T) {
	fx := setup(t, store.Profile{})
	k := fx.conn.NewConsole()
	defer k.Close()
	if err := k.Run(context.Background(), "BEGIN", RunOptions{}, discard); err != nil {
		t.Fatal(err)
	}
	if finishing, _, dones, err := capped(context.Background(), k, "SELECT 1"); err != nil || !finishing[0] || dones != 1 {
		t.Fatalf("%v %d %v", finishing, dones, err)
	}
	if err := k.Run(context.Background(), "ROLLBACK", RunOptions{}, discard); err != nil {
		t.Fatal(err)
	}
	if finishing, _, dones, err := capped(context.Background(), k, "SELECT 1"); err != nil || finishing[0] || dones != 0 {
		t.Fatalf("outside a transaction a read is cancelled: %v %d %v", finishing, dones, err)
	}
}

func TestCancelStopsADiscardedStatement(t *testing.T) {
	fx := setup(t, store.Profile{})
	fx.f.blockAfterBatch = true
	k := fx.conn.NewConsole()
	defer k.Close()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	finishing, _, dones, err := capped(ctx, k, "DELETE FROM t WHERE a=1 RETURNING a")
	if !errors.Is(err, context.Canceled) || len(finishing) != 1 || dones != 0 || fx.f.closedStream != 1 {
		t.Fatalf("finishing %v, dones %d, closed %d, err %v", finishing, dones, fx.f.closedStream, err)
	}
	if h, _ := fx.s.History("dev", 1); len(h) != 1 || h[0].Error == "" {
		t.Fatalf("a user's cancel is recorded: %+v", h)
	}
}

func TestExportStatementOnlyReads(t *testing.T) {
	fx := setup(t, store.Profile{})
	rows := 0
	sink := func(f tile.Frame) error {
		if f.Batch != nil {
			rows += f.Batch.Rows
		}
		return nil
	}
	stmt, err := fx.conn.ReadStatement("DELETE FROM t; SELECT 2", 1)
	if err != nil || stmt != "SELECT 2" {
		t.Fatalf("%q %v", stmt, err)
	}
	if err := fx.conn.ExportStatement(context.Background(), stmt, sink); err != nil || rows != 2 {
		t.Fatalf("%d %v", rows, err)
	}
	if ro := fx.f.readOnly; len(ro) != 1 || !ro[0] {
		t.Fatalf("sessions %v", ro)
	}
	if h, _ := fx.s.History("dev", 1); len(h) != 1 {
		t.Fatal("not in history")
	}
	if err := fx.conn.ExportStatement(context.Background(), "DELETE FROM t", sink); !errors.Is(err, ErrNotRead) {
		t.Fatal(err)
	}
	if _, err := fx.conn.ReadStatement("SELECT 1", 1); err == nil {
		t.Fatal("statement out of range")
	}
	if len(fx.f.executed) != 1 {
		t.Fatalf("%q", fx.f.executed)
	}
}
