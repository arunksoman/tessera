package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/arunksoman/tessera/tile"
	"github.com/arunksoman/tessera/tile/tiletest"
)

// A limited connection reaches only its own file, whatever the SQL says.
func TestFileLimit(t *testing.T)             { testFileLimit(t, Tile{}) }
func TestFileLimitOutOfProcess(t *testing.T) { testFileLimit(t, tiletest.OutOfProcess(t)) }

func testFileLimit(t *testing.T, tl tile.Tile) {
	ctx := context.Background()
	path, secret := fixtureDB(t), fixtureDB(t)
	s := newSession(t, openPath(t, Tile{}, secret), tile.SessionOptions{})
	exec(t, s, `CREATE TABLE hidden (a)`)
	s.Close()

	c, err := tl.Open(ctx, tile.ConnConfig{Values: map[string]string{"path": path}}, tile.Env{Files: &tile.FileLimit{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	q := "'" + secret + "'"
	half := len(secret) / 2
	split := "'" + secret[:half] + "' || '" + secret[half:] + "'"
	out := filepath.Join(t.TempDir(), "out.db")
	for _, readOnly := range []bool{false, true} {
		s := newSession(t, c, tile.SessionOptions{ReadOnly: readOnly})
		for _, text := range []string{
			`ATTACH ` + q + ` AS x`,
			`attach database ` + q + ` as x`,
			`ATTACH "` + secret + `" AS x`,
			`ATTACH 'file:///` + filepath.ToSlash(secret) + `' AS x`,
			`ATTACH ` + split + ` AS x`,
			`ATTACH (SELECT ` + q + `) AS x`,
			`VACUUM; ATTACH ` + split + ` AS x`,
			`VACUUM INTO '` + out + `'`,
			`VACUUM main INTO '` + out + `'`,
			`VACUUM /* */ INTO '` + out[:3] + `' || '` + out[3:] + `'`,
			`PRAGMA temp_store_directory = '` + filepath.Dir(out) + `'`,
			`PRAGMA main."Data_Store_Directory" = '` + filepath.Dir(out) + `'`,
		} {
			if _, err := run(s, text); err == nil {
				t.Errorf("read-only %v: ran %s", readOnly, text)
			}
		}
		if _, err := run(s, `ATTACH ? AS x`, tile.Text(secret)); err == nil {
			t.Error("attached a bound file name")
		}
		if _, err := run(s, `SELECT * FROM x.hidden`); err == nil {
			t.Error("the other database is readable")
		}
		s.Close()
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("VACUUM INTO wrote a file: %v", err)
	}

	// Ordinary work, VACUUM included, is unchanged.
	s = newSession(t, c, tile.SessionOptions{})
	exec(t, s, `CREATE TABLE a (b)`)
	exec(t, s, `INSERT INTO a VALUES (1)`)
	exec(t, s, `CREATE TEMP TABLE c AS SELECT * FROM a`)
	exec(t, s, `VACUUM`)
	exec(t, s, ` vacuum main ; `)
	if r := exec(t, s, `SELECT count(*) FROM a`); string(r.rows[0][0].Raw) != "1" {
		t.Fatalf("rows = %s", r.rows[0][0].Raw)
	}
	s.Close()

	// Without a limit, ATTACH and VACUUM INTO still work.
	s = newSession(t, openPath(t, tl, path), tile.SessionOptions{})
	exec(t, s, `ATTACH `+q+` AS x`)
	exec(t, s, `SELECT * FROM x.hidden`)
	exec(t, s, `DETACH x`)
	exec(t, s, `VACUUM INTO '`+out+`'`)
	s.Close()

	open := func(path, dir string) error {
		c, err := tl.Open(ctx, tile.ConnConfig{Values: map[string]string{"path": path, "create": "true"}}, tile.Env{Files: &tile.FileLimit{Dir: dir}})
		if err == nil {
			c.Close()
		}
		return err
	}
	if err := open(path, filepath.Dir(path)); err != nil {
		t.Fatalf("a file in the allowed folder: %v", err)
	}
	if err := open(secret, filepath.Dir(path)); err == nil {
		t.Fatal("opened a file outside the allowed folder")
	}
}
