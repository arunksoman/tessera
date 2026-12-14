package tiletest

import (
	"context"
	"testing"

	"github.com/arunksoman/tessera/tile"
)

// testDroppedIdle checks that work goes on after the server drops a connection the tile keeps
// idle, as a server restart, an idle timeout, or an administrator's kill does.
func testDroppedIdle(t *testing.T, h Harness) {
	if h.ConnIDSQL == "" {
		t.Skip("no way to drop a connection")
	}
	c := h.Open(t)
	uses := map[string]func() error{
		"session": func() error {
			s, err := c.Session(context.Background(), tile.SessionOptions{})
			if err != nil {
				return err
			}
			defer s.Close()
			_, err = collect(context.Background(), s, tile.Request{Text: `SELECT 1`})
			return err
		},
		"tree": func() error {
			_, _, err := c.Tree().Children(context.Background(), h.Schema, tile.Page{})
			return err
		},
	}
	for name, use := range uses {
		t.Run(name, func(t *testing.T) {
			victim, err := c.Session(context.Background(), tile.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			id := string(mustCollect(t, victim, h.ConnIDSQL).rows[0][0].Raw)
			// The killer stays open, so the next use takes the victim's connection if the tile kept it.
			killer := session(t, c, tile.SessionOptions{})
			victim.Close()
			mustCollect(t, killer, h.KillSQL(id))
			if err := use(); err != nil {
				t.Fatalf("first use after the server dropped an idle connection: %v", err)
			}
		})
	}
}
