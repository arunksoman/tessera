package tile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileLimit(t *testing.T) {
	root := t.TempDir()
	dir, sibling := filepath.Join(root, "data"), filepath.Join(root, "data2")
	for _, d := range []string{filepath.Join(dir, "sub"), sibling} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	in, out := filepath.Join(dir, "in.db"), filepath.Join(sibling, "out.db")
	for _, f := range []string{in, out} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := &FileLimit{Dir: dir}
	cases := map[string]bool{
		in:                                      true,
		filepath.Join(dir, "new.db"):            true,
		filepath.Join(dir, "sub", "new.db"):     true,
		filepath.Join(dir, "sub", "..", "a.db"): true,
		out:                                     false,
		filepath.Join(sibling, "new.db"):        false,
		dir + "/../data2/out.db":                false,
		dir:                                     false,
		filepath.Join(dir, "missing", "new.db"): false,
	}
	// Links need a privilege on Windows.
	link, dangling, linkDir := filepath.Join(dir, "link.db"), filepath.Join(dir, "dangling.db"), filepath.Join(dir, "linkdir")
	if os.Symlink(out, link) == nil {
		os.Symlink(filepath.Join(sibling, "nothing.db"), dangling)
		os.Symlink(sibling, linkDir)
		cases[link], cases[dangling], cases[filepath.Join(linkDir, "new.db")] = false, false, false
	}
	for path, want := range cases {
		if err := l.Check(path); (err == nil) != want {
			t.Errorf("Check(%s) = %v, want allowed %v", path, err, want)
		}
	}
	for _, l := range []*FileLimit{nil, {}} {
		if err := l.Check(out); err != nil {
			t.Errorf("%+v refused: %v", l, err)
		}
	}
	if err := (&FileLimit{Dir: filepath.Join(root, "gone", "x")}).Check(in); err == nil {
		t.Error("a limit on a missing folder allowed a file")
	}
}
