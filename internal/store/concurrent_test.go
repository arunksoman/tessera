package store

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestMain lets the test binary act as another tess process saving profiles.
func TestMain(m *testing.M) {
	if dir := os.Getenv("STORE_CHILD_DIR"); dir != "" {
		os.Exit(saveMany(dir, os.Getenv("STORE_CHILD_PREFIX"), 50))
	}
	os.Exit(m.Run())
}

func saveMany(dir, prefix string, n int) int {
	s, err := Open(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer s.Close()
	for i := range n {
		if err := s.SaveProfile(Profile{Name: fmt.Sprintf("%s%d", prefix, i), Tile: "postgres"}, SaveOptions{}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

func countProfiles(t *testing.T, dir string) int {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ps, err := s.Profiles()
	if err != nil {
		t.Fatal(err)
	}
	return len(ps)
}

// Two stores on one directory, as tess serve and the CLI are, keep every profile either saves.
func TestTwoStoresKeepEveryProfile(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for _, prefix := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			if saveMany(dir, prefix, 50) != 0 {
				t.Error("save failed")
			}
		})
	}
	wg.Wait()
	if n := countProfiles(t, dir); n != 200 {
		t.Fatalf("%d profiles, want 200", n)
	}
}

func TestProcessesKeepEveryProfile(t *testing.T) {
	dir := t.TempDir()
	var cmds []*exec.Cmd
	for _, prefix := range []string{"x", "y"} {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "STORE_CHILD_DIR="+dir, "STORE_CHILD_PREFIX="+prefix)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	if saveMany(dir, "z", 50) != 0 {
		t.Fatal("save failed")
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	if n := countProfiles(t, dir); n != 150 {
		t.Fatalf("%d profiles, want 150", n)
	}
}

// A key this version does not know would be lost by rewriting the file, so saving refuses.
func TestSaveRefusesToDropUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	const text = "future = \"x\"\n\n[profiles.dev]\ntile = \"postgres\"\nnew_option = true\n"
	if err := os.WriteFile(filepath.Join(dir, configFile), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if p, err := s.Profile("dev"); err != nil || p.Tile != "postgres" {
		t.Fatalf("reading should still work: %+v, %v", p, err)
	}
	for name, save := range map[string]func() error{
		"profile":  func() error { return s.SaveProfile(Profile{Name: "other", Tile: "mysql"}, SaveOptions{}) },
		"delete":   func() error { return s.DeleteProfile("dev") },
		"settings": func() error { return s.SaveSettings(Settings{Theme: "dark"}) },
		"plugins":  func() error { return s.SavePluginSettings(PluginSettings{AllowInServer: true}) },
	} {
		err := save()
		if err == nil || !strings.Contains(err.Error(), "future") || !strings.Contains(err.Error(), "profiles.dev.new_option") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, configFile)); string(raw) != text {
		t.Fatalf("file changed:\n%s", raw)
	}
}

// Audit and history writes from several goroutines and two stores on one directory all
// succeed, and the audit chain stays whole.
func TestConcurrentAuditAndHistory(t *testing.T) {
	dir := t.TempDir()
	var stores []*Store
	for range 2 {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stores = append(stores, s)
	}
	var wg sync.WaitGroup
	for g := range 8 {
		s := stores[g%2]
		wg.Go(func() {
			for i := range 50 {
				if err := s.AddAudit(AuditEntry{Actor: "me", Profile: "dev", Statement: fmt.Sprintf("UPDATE %d %d", g, i)}); err != nil {
					t.Error(err)
					return
				}
				if err := s.AddHistory(HistoryEntry{Profile: "dev", Statement: "SELECT 1"}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if n, err := stores[0].VerifyAudit(); err != nil || n != 400 {
		t.Fatalf("audit = %d, %v", n, err)
	}
}

// Processes started together on an empty directory all open it: the migration runs once.
func TestFirstOpenFromSeveralStores(t *testing.T) {
	for range 5 {
		dir := t.TempDir()
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				s, err := Open(dir)
				if err != nil {
					t.Error(err)
					return
				}
				s.Close()
			})
		}
		wg.Wait()
	}
}
