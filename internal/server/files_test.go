package server

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func listFiles(t *testing.T, f *fixture, path string) (int, filesJSON) {
	t.Helper()
	var out filesJSON
	code := f.call("GET", "/api/files?path="+url.QueryEscape(path), nil, &out)
	return code, out
}

func TestFilesListsFoldersFirst(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.db"), []byte("12345"), 0o644)
	os.WriteFile(filepath.Join(dir, "Z.txt"), nil, 0o644)
	f := newFixture(t)
	f.login()

	code, out := listFiles(t, f, dir)
	if code != http.StatusOK || out.Kind != "dir" || out.Path != dir || out.Parent != filepath.Dir(dir) {
		t.Fatalf("%d %+v", code, out)
	}
	var names []string
	for _, e := range out.Entries {
		names = append(names, e.Name)
	}
	if !slices.Equal(names, []string{"b", "a.db", "Z.txt"}) || !out.Entries[0].Dir || out.Entries[1].Size != 5 {
		t.Fatalf("entries = %+v", out.Entries)
	}
	if len(out.Roots) == 0 || out.Sep == "" {
		t.Fatalf("roots %v sep %q", out.Roots, out.Sep)
	}

	if _, out = listFiles(t, f, filepath.Join(dir, "a.db")); out.Kind != "file" || out.Size != 5 {
		t.Fatalf("file: %+v", out)
	}
	if _, out = listFiles(t, f, filepath.Join(dir, "new.db")); out.Kind != "missing" || !out.ParentExists {
		t.Fatalf("missing: %+v", out)
	}
	if _, out = listFiles(t, f, filepath.Join(dir, "nope", "new.db")); out.Kind != "missing" || out.ParentExists {
		t.Fatalf("missing folder: %+v", out)
	}
	home, _ := os.UserHomeDir()
	if _, out = listFiles(t, f, ""); out.Path != home || out.Home != home {
		t.Fatalf("empty path: %+v", out)
	}
}

func TestFilesOnlyOnLoopback(t *testing.T) {
	remote := newFixtureAt(t, Config{Addr: "0.0.0.0:0", BehindProxy: true, AllowedHosts: []string{"127.0.0.1"}})
	remote.login()
	if code, _ := listFiles(t, remote, t.TempDir()); code != http.StatusForbidden {
		t.Fatalf("remote: %d", code)
	}
}

// Off loopback, a profile may name a file only inside --file-dir, and the engine passes the
// limit to every tile.
func TestFileDir(t *testing.T) {
	dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "x.pem")
	save := func(f *fixture, ca string) int {
		return f.call("PUT", "/api/profiles/"+filepath.Base(ca), map[string]any{"tile": "fake", "values": map[string]string{"host": "h", "ca": ca}}, nil)
	}
	off := Config{Addr: "0.0.0.0:0", BehindProxy: true, AllowedHosts: []string{"127.0.0.1"}}
	for _, c := range []struct {
		name        string
		dir         string
		offLoopback bool
		in, out     int
		limited     bool
	}{
		{"loopback", "", false, 200, 200, false},
		{"loopback with a folder", dir, false, 200, 400, true},
		{"elsewhere", "", true, 400, 400, true},
		{"elsewhere with a folder", dir, true, 200, 400, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := Config{}
			if c.offLoopback {
				cfg = off
			}
			cfg.FileDir = c.dir
			f := newFixtureAt(t, cfg)
			f.login()
			if code := save(f, filepath.Join(dir, "in.pem")); code != c.in {
				t.Errorf("inside: %d, want %d", code, c.in)
			}
			if code := save(f, outside); code != c.out {
				t.Errorf("outside: %d, want %d", code, c.out)
			}
			if code := f.call("PUT", "/api/profiles/y", map[string]any{"tile": "fake", "values": map[string]string{"host": "h"}}, nil); code != 200 {
				t.Fatalf("no file: %d", code)
			}
			conn, err := f.e.Open(t.Context(), "y")
			if err != nil {
				t.Fatal(err)
			}
			conn.Close()
			if l := f.db.files; (l != nil) != c.limited || (l != nil && l.Dir != c.dir) {
				t.Errorf("tile got %+v", l)
			}
		})
	}
}
