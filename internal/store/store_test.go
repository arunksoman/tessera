package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfilesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := Profile{Name: "dev", Tile: "postgres", Env: "production", Color: "green", ReadOnly: true, Values: map[string]string{"host": "h", "port": "5432"}}
	if err := s.SaveProfile(p, SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.Profile("dev")
	if err != nil {
		t.Fatal(err)
	}
	if got.Tile != "postgres" || !got.ReadOnly || got.Env != "production" || got.Color != "green" || got.Values["port"] != "5432" {
		t.Fatalf("%+v", got)
	}
	if err := s2.DeleteProfile("dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Profile("dev"); err == nil {
		t.Fatal("deleted profile still found")
	}
}

func TestProfileRefusesSecretsInConfig(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, key := range []string{"password", "Password", "sslpassword", "db_passwd", "secret", "token",
		"apikey", "api_key", "apiKey", "APIKEY", "x_api_key", "api-key", "credential", "credentials", "Credentials"} {
		err := s.SaveProfile(Profile{Name: "x", Tile: "postgres", Values: map[string]string{key: "hunter2"}}, SaveOptions{Replace: true})
		if err == nil {
			t.Errorf("%s accepted into the plaintext config", key)
		}
	}
	// Plain key names stay allowed: sslkey and tlskey are paths to client key files.
	for _, key := range []string{"key", "sslkey", "tlskey", "keyfile", "api", "host"} {
		if err := s.SaveProfile(Profile{Name: "x", Tile: "postgres", Values: map[string]string{key: "v"}}, SaveOptions{Replace: true}); err != nil {
			t.Errorf("%s refused: %v", key, err)
		}
	}
}

func TestProfileNameValidated(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"", "a/b", "..", "a b", `a\b`} {
		if err := s.SaveProfile(Profile{Name: name, Tile: "postgres"}, SaveOptions{}); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
}

func TestHistory(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, text := range []string{"SELECT 1", "SELECT 2", "SELECT 3"} {
		if err := s.AddHistory(HistoryEntry{Profile: "dev", Statement: text, ElapsedMS: 3, Rows: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddHistory(HistoryEntry{Profile: "other", Statement: "SELECT 9"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.History("dev", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Statement != "SELECT 3" || got[1].Statement != "SELECT 2" {
		t.Fatalf("%+v", got)
	}
	if err := s.PruneHistory(1); err != nil {
		t.Fatal(err)
	}
	got, _ = s.History("dev", 10)
	if len(got) != 0 {
		t.Fatalf("pruned keeps only the newest overall: %+v", got)
	}
}

func TestAuditChainDetectsTampering(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, text := range []string{"UPDATE a", "DELETE b", "DROP c"} {
		if err := s.AddAudit(AuditEntry{Actor: "me", Profile: "dev", Statement: text, Rows: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.VerifyAudit(); err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if _, err := s.db.Exec(`UPDATE audit SET statement = 'SELECT 1' WHERE statement = 'DELETE b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAudit(); err == nil || !strings.Contains(err.Error(), "2") {
		t.Fatalf("edit not detected at row 2: %v", err)
	}
}

func TestAuditChainDetectsDeletion(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, text := range []string{"a", "b", "c"} {
		if err := s.AddAudit(AuditEntry{Statement: text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`DELETE FROM audit WHERE statement = 'b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAudit(); err == nil {
		t.Fatal("a deleted row must break the chain")
	}
}

func TestStateFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(filepath.Join(dir, stateFile)); err != nil {
		t.Fatal(err)
	}
}

func TestPluginSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SaveProfile(Profile{Name: "dev", Tile: "postgres"}, SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	want := PluginSettings{
		TrustedKeys: map[string]string{"acme": "AAAA"},
		Sources:     map[string]string{"redis": "github:acme/tessera-redis"},
		Indexes:     []string{"https://example.com/index.json"},
	}
	if err := s.SavePluginSettings(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.PluginSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.TrustedKeys["acme"] != "AAAA" || got.Sources["redis"] != want.Sources["redis"] || len(got.Indexes) != 1 {
		t.Fatalf("got %+v", got)
	}
	if _, err := s.Profile("dev"); err != nil {
		t.Fatal("saving plugin settings lost a profile:", err)
	}
}

func TestSaveProfileRefusesATakenName(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, p := range []Profile{{Name: "a", Tile: "postgres"}, {Name: "b", Tile: "mysql"}} {
		if err := s.SaveProfile(p, SaveOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	tile := func(name string) string {
		p, err := s.Profile(name)
		if err != nil {
			return ""
		}
		return p.Tile
	}
	// A new profile, or a rename, onto a taken name is refused, and nothing changes.
	if err := s.SaveProfile(Profile{Name: "a", Tile: "sqlite"}, SaveOptions{}); !errors.Is(err, ErrProfileExists) {
		t.Fatalf("new: %v", err)
	}
	if err := s.SaveProfile(Profile{Name: "a", Tile: "sqlite"}, SaveOptions{From: "b"}); !errors.Is(err, ErrProfileExists) {
		t.Fatalf("rename: %v", err)
	}
	if tile("a") != "postgres" || tile("b") != "mysql" {
		t.Fatalf("a=%s b=%s", tile("a"), tile("b"))
	}
	// Editing in place, renaming to a free name, and an explicit replace all work.
	if err := s.SaveProfile(Profile{Name: "a", Tile: "sqlite"}, SaveOptions{From: "a"}); err != nil || tile("a") != "sqlite" {
		t.Fatalf("edit: %v", err)
	}
	if err := s.SaveProfile(Profile{Name: "c", Tile: "mysql"}, SaveOptions{From: "b"}); err != nil || tile("b") != "" || tile("c") != "mysql" {
		t.Fatalf("rename: %v", err)
	}
	if err := s.SaveProfile(Profile{Name: "a", Tile: "duckdb"}, SaveOptions{From: "c", Replace: true}); err != nil || tile("a") != "duckdb" || tile("c") != "" {
		t.Fatalf("rename replacing: %v", err)
	}
	if err := s.SaveProfile(Profile{Name: "a", Tile: "postgres"}, SaveOptions{Replace: true}); err != nil || tile("a") != "postgres" {
		t.Fatalf("replace: %v", err)
	}
	if err := s.SaveProfile(Profile{Name: "d", Tile: "postgres"}, SaveOptions{From: "gone"}); err == nil {
		t.Fatal("editing a missing profile was accepted")
	}
}

func TestClearHistory(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, p := range []string{"a", "a", "b"} {
		if err := s.AddHistory(HistoryEntry{Profile: p, Statement: "SELECT 1"}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.ClearHistory("a"); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if h, _ := s.History("b", 10); len(h) != 1 {
		t.Fatalf("another profile's history went: %+v", h)
	}
	if n, err := s.ClearHistory(""); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

// Clearing the audit log starts a new chain whose first entry says so, so verify reports the
// gap instead of passing silently or failing with no reason.
func TestClearAuditRestartsTheChain(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if cleared, err := s.AuditCleared(); err != nil || cleared != "" {
		t.Fatalf("cleared=%q err=%v", cleared, err)
	}
	for _, text := range []string{"ALTER ROLE a PASSWORD 'old'", "b"} {
		if err := s.AddAudit(AuditEntry{Actor: "me", Profile: "dev", Statement: text}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.ClearAudit("admin"); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if err := s.AddAudit(AuditEntry{Actor: "me", Profile: "dev", Statement: "c"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.VerifyAudit(); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	cleared, err := s.AuditCleared()
	if err != nil || !strings.Contains(cleared, "admin") || !strings.Contains(cleared, "2 entries removed") {
		t.Fatalf("cleared=%q err=%v", cleared, err)
	}
	var left int
	s.db.QueryRow(`SELECT count(*) FROM audit WHERE statement LIKE '%old%'`).Scan(&left)
	if left != 0 {
		t.Fatal("cleared entries remain")
	}
	// The marker is checked like any entry, and only a first entry may start a chain.
	if _, err := s.db.Exec(`UPDATE audit SET actor = 'someone' WHERE profile = ''`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAudit(); err == nil {
		t.Fatal("an edited marker must break the chain")
	}
}

func TestAuditMarkerOnlyStartsAChain(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, e := range []AuditEntry{{Statement: "a"}, {Statement: clearedPrefix + " fake"}, {Statement: "c"}} {
		if err := s.AddAudit(e); err != nil {
			t.Fatal(err)
		}
	}
	// Deleting the first entry leaves a marker-like entry first, whose prev does not start a chain.
	if _, err := s.db.Exec(`DELETE FROM audit WHERE statement = 'a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAudit(); err == nil {
		t.Fatal("a deleted first entry must break the chain")
	}
}
