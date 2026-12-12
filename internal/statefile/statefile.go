// Package statefile writes tess's own files safely when several tess processes share a config
// directory, such as tess serve and the CLI: a lock held across processes around each
// read-change-write, and replacement by rename so a reader never sees half a file.
package statefile

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Lock takes an exclusive lock on path+".lock", creating it, and waits until it is free. The
// operating system releases it if the process dies, so a crash leaves no stale lock. Call
// unlock when done.
//
// The lock is advisory and per open file, so two holders in one process exclude each other
// too. It cannot stop a text editor that ignores it.
func Lock(path string) (unlock func() error, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lock(f); err != nil {
		f.Close()
		return nil, err
	}
	var once sync.Once
	return func() error {
		var err error
		once.Do(func() { err = f.Close() }) // closing releases the lock
		return err
	}, nil
}

// Write replaces path with data atomically, readable only by the owner. Writers should hold
// Lock, so that two of them never rename over each other's change.
func Write(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	// Chmod is unsupported on Windows, where ACLs inherit from the user profile.
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	// The data must be on disk before the rename makes it the file, or a crash could leave
	// an empty vault.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Windows refuses a rename while another program, such as a virus scanner, has the file
	// open, so retry briefly there.
	for i := 0; ; i++ {
		err := os.Rename(tmp.Name(), path)
		if err == nil || runtime.GOOS != "windows" || i == 20 {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}
