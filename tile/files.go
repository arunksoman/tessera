package tile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// FileLimit bounds the files on the host's machine that a connection may reach. A tile that
// opens files must check the file its profile names with Check, and must keep SQL or any other
// request from reaching another file.
type FileLimit struct {
	// Dir holds every file a profile may name. Empty means any file the profile names.
	Dir string `json:"dir,omitempty"`
}

// Check reports whether a profile may name path, following links. A nil limit allows everything.
func (l *FileLimit) Check(path string) error {
	if l == nil || l.Dir == "" {
		return nil
	}
	dir, err := realPath(l.Dir)
	if err != nil {
		return err
	}
	real, err := realPath(path)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(dir, real); err != nil || rel == "." || !filepath.IsLocal(rel) {
		return fmt.Errorf("%s is outside %s, the only folder tess may open files in", path, l.Dir)
	}
	return nil
}

// realPath resolves links. The last element may be missing, for a file about to be created.
func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if !errors.Is(err, fs.ErrNotExist) {
		return real, err
	}
	// A link to a missing file would be created at its target, so it is not "missing".
	if _, lerr := os.Lstat(abs); lerr == nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}
