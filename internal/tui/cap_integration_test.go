//go:build integration

package tui

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/tile"
)

// TestCapOnServers checks on real servers that a full grid neither undoes a write nor aborts an
// open transaction, and that a user's cancel still stops the statement at once.
func TestCapOnServers(t *testing.T) {
	const rows = 200_000
	many := map[string]string{
		"postgres": "SELECT a.i, b.i FROM generate_series(1, 200000) a(i), generate_series(1, 200000) b(i)",
		"mysql":    "WITH RECURSIVE g(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM g WHERE i < 1000) SELECT /*+ NO_BNL(a, b, c, d) */ a.i FROM g a, g b, g c, g d",
		"mariadb":  "SELECT a.seq FROM seq_1_to_200000 a, seq_1_to_200000 b",
	}
	few := map[string]string{
		"postgres": "SELECT i FROM generate_series(1, 200000) g(i)",
		"mysql":    "WITH RECURSIVE g(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM g WHERE i < 1000) SELECT a.i FROM g a, (SELECT i FROM g WHERE i <= 200) b",
		"mariadb":  "SELECT seq FROM seq_1_to_200000",
	}
	// MySQL has no RETURNING, so only its transactions are checked.
	returning := map[string]string{"postgres": " RETURNING *", "mariadb": " RETURNING *"}

	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			e, st := openServer(t, s)
			defer st.Close()
			conn, err := e.Open(context.Background(), "dev")
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			k := conn.NewConsole()
			defer k.Close()
			// run keeps up to 50,000 rows, and returns how many it kept and the last cell.
			run := func(ctx context.Context, text string, stopped func(bool)) (kept int, last string, err error) {
				budget := engine.NewBudget(engine.ResultRows, engine.ResultBytes)
				err = k.Run(ctx, text, engine.RunOptions{
					Confirm: func(engine.Prompt) bool { return true },
					OnStop:  func(_ int, f bool) { stopped(f) },
				}, func(stmt int, f tile.Frame) error {
					if f.Batch == nil {
						return nil
					}
					keep, cut := budget.Take(stmt, f.Batch)
					kept += keep.Rows
					if len(keep.Cells) > 0 {
						last = string(keep.Cells[len(keep.Cells)-1].Raw)
					}
					if cut {
						return engine.ErrStop
					}
					return nil
				})
				return kept, last, err
			}
			must := func(text string) string {
				t.Helper()
				_, last, err := run(context.Background(), text, func(bool) {})
				if err != nil {
					t.Fatalf("%s: %v", text, err)
				}
				return last
			}
			must("DROP TABLE IF EXISTS cap_items; CREATE TABLE cap_items (a BIGINT)")
			defer must("DROP TABLE cap_items")

			if suffix, ok := returning[s.name]; ok {
				var finishing bool
				kept, _, err := run(context.Background(), "INSERT INTO cap_items "+few[s.name]+suffix, func(f bool) { finishing = f })
				if err != nil || kept != engine.ResultRows || !finishing {
					t.Fatalf("kept %d, finishing %v, err %v", kept, finishing, err)
				}
				if n := must("SELECT count(*) FROM cap_items"); n != itoa(rows) {
					t.Fatalf("the cap undid the write: %s rows", n)
				}
			}

			must("DELETE FROM cap_items WHERE a >= 0; BEGIN; INSERT INTO cap_items VALUES (7)")
			if kept, _, err := run(context.Background(), few[s.name], func(bool) {}); err != nil || kept != engine.ResultRows {
				t.Fatalf("kept %d, err %v", kept, err)
			}
			must("COMMIT")
			if n := must("SELECT count(*) FROM cap_items"); n != "1" {
				t.Fatalf("the transaction was lost: %s rows", n)
			}

			// Outside a transaction the read is cancelled, or this would take hours.
			var finishing bool
			if kept, _, err := run(context.Background(), many[s.name], func(f bool) { finishing = f }); err != nil || kept != engine.ResultRows || finishing {
				t.Fatalf("kept %d, finishing %v, err %v", kept, finishing, err)
			}

			// Inside one it runs on, until the user cancels.
			must("BEGIN")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var cancelled time.Time
			_, _, err = run(ctx, many[s.name], func(bool) {
				time.AfterFunc(300*time.Millisecond, func() { cancelled = time.Now(); cancel() })
			})
			if !errors.Is(err, context.Canceled) || time.Since(cancelled) > 5*time.Second {
				t.Fatalf("cancel while finishing: err %v after %v", err, time.Since(cancelled))
			}
			must("ROLLBACK")
		})
	}
}
