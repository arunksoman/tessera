package cli

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/internal/tiles/mysql"
	"github.com/arunksoman/tessera/internal/tiles/postgres"
	"github.com/arunksoman/tessera/tile"
)

type result struct {
	code        int
	stdout, err string
}

func tess(stdin string, args ...string) result {
	var out, errb bytes.Buffer
	a := &App{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, Version: "test",
		Tiles: []tile.Tile{postgres.Tile{}, mysql.Tile{}}}
	code := a.Run(args)
	return result{code, out.String(), errb.String()}
}

// env isolates a test from the real config directory and OS keychain.
func env(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "master.key")
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TESSERA_CONFIG_DIR", dir)
	t.Setenv("TESSERA_MASTER_KEY_FILE", key)
	return dir
}

func TestVersionAndHelp(t *testing.T) {
	if r := tess("", "version"); r.code != 0 || r.stdout != "tess test\n" {
		t.Fatalf("%+v", r)
	}
	if r := tess(""); r.code != exitUsage || !strings.Contains(r.err, "Usage") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "nope"); r.code != exitUsage || !strings.Contains(r.err, `unknown command "nope"`) {
		t.Fatalf("%+v", r)
	}
}

func TestProfileLifecycle(t *testing.T) {
	dir := env(t)
	r := tess("hunter2\n", "profile", "add", "dev", "--tile", "postgres", "--host", "h", "--user", "u",
		"--database", "d", "--tls", "disable", "--env", "production", "--read-only", "--password-stdin")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	r = tess("", "profile", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "dev\tpostgres\th [production] [read-only]") {
		t.Fatalf("%+v", r)
	}
	for _, f := range []string{"config.toml", "secrets.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "hunter2") {
			t.Fatalf("plaintext password in %s", f)
		}
	}
	if r = tess("", "profile", "rm", "dev"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if r = tess("", "profile", "list"); r.stdout != "" {
		t.Fatalf("%+v", r)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if strings.Contains(string(raw), "dev/password") {
		t.Fatal("removing a profile must remove its secret")
	}
}

func TestProfileAddValidates(t *testing.T) {
	env(t)
	if r := tess("", "profile", "add", "x", "--tile", "oracle"); r.code != exitUsage {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "profile", "add", "--tile", "postgres"); r.code != exitUsage {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "profile", "add", "a/b", "--tile", "postgres"); r.code != exitError {
		t.Fatalf("%+v", r)
	}
}

func TestQueryValidates(t *testing.T) {
	env(t)
	if r := tess("", "query", "SELECT 1"); r.code != exitUsage || !strings.Contains(r.err, "-c PROFILE") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "query", "-c", "x", "-f", "xml", "SELECT 1"); r.code != exitUsage {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "query", "-c", "missing", "SELECT 1"); r.code != exitError || !strings.Contains(r.err, `no profile named "missing"`) {
		t.Fatalf("%+v", r)
	}
}

func TestConfirmerRules(t *testing.T) {
	drop := engine.Prompt{Statement: "DROP TABLE t", Class: tile.Classification{Risk: tile.RiskDestructive, Reason: "DROP removes data"}}
	prod := drop
	prod.Env = engine.EnvProduction
	app := func(stdin string, tty bool) (*App, *bytes.Buffer) {
		var errb bytes.Buffer
		return &App{Stdin: strings.NewReader(stdin), Stdout: &bytes.Buffer{}, Stderr: &errb, TTY: tty}, &errb
	}

	if a, _ := app("yes\n", false); a.confirmer(false, false, "dev") != nil {
		t.Error("without a terminal nobody can answer, so it must refuse")
	}
	if a, _ := app("yes\n", true); a.confirmer(false, true, "dev") != nil {
		t.Error("when SQL came from stdin, stdin cannot also answer")
	}
	if a, _ := app("yes\n", true); !a.confirmer(false, false, "dev")(drop) {
		t.Error("typing yes must confirm")
	}
	if a, _ := app("y\n", true); a.confirmer(false, false, "dev")(drop) {
		t.Error("only the exact word confirms")
	}
	if a, _ := app("yes\n", true); a.confirmer(false, false, "prod-db")(prod) {
		t.Error("production needs the profile name, not yes")
	}
	a, errb := app("prod-db\n", true)
	if !a.confirmer(false, false, "prod-db")(prod) {
		t.Error("the profile name must confirm on production")
	}
	if !strings.Contains(errb.String(), "PRODUCTION") || !strings.Contains(errb.String(), "DROP TABLE t") {
		t.Errorf("prompt must show the statement and the environment: %q", errb.String())
	}
	if a, _ := app("", false); !a.confirmer(true, true, "dev")(prod) {
		t.Error("--yes must confirm for scripts")
	}
}

func TestTUINeedsATerminal(t *testing.T) {
	env(t)
	r := tess("", "tui")
	if r.code != exitError || !strings.Contains(r.err, "needs a terminal") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "tui", "a", "b"); r.code != exitUsage {
		t.Fatalf("%+v", r)
	}
}

func TestProfileAddWarnsOnWeakTLSAndKeepsNoHistory(t *testing.T) {
	env(t)
	r := tess("", "profile", "add", "weak", "--tile", "postgres", "--host", "h", "--tls", "disable", "--no-history")
	if r.code != 0 || !strings.Contains(r.err, "plaintext") {
		t.Fatalf("%+v", r)
	}
	r = tess("", "profile", "add", "strong", "--tile", "postgres", "--host", "h")
	if r.code != 0 || strings.Contains(r.err, "warning") {
		t.Fatalf("%+v", r)
	}
}

// profile add never replaces a profile by accident, and replacing drops the old password, so
// it cannot be sent to the new host.
func TestProfileAddOnATakenName(t *testing.T) {
	dir := env(t)
	add := func(stdin string, extra ...string) result {
		args := append([]string{"profile", "add", "dev", "--tile", "postgres", "--tls", "disable"}, extra...)
		return tess(stdin, args...)
	}
	if r := add("hunter2\n", "--host", "old", "--password-stdin"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if r := add("", "--host", "evil"); r.code != exitError || !strings.Contains(r.err, "already exists") || !strings.Contains(r.err, "--replace") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "profile", "list"); !strings.Contains(r.stdout, "old") || strings.Contains(r.stdout, "evil") {
		t.Fatalf("profile changed: %+v", r)
	}
	if r := add("", "--host", "new", "--replace"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	st, vault := openState(t, dir)
	if pw, err := vault.Get(engine.SecretName("dev", "password")); err != nil || pw != nil {
		t.Fatalf("the replaced profile's password was kept: %q, %v", pw, err)
	}
	if p, _ := st.Profile("dev"); p.Values["host"] != "new" {
		t.Fatalf("%+v", p)
	}
	st.Close()
}

// profile rm removes every secret of the profile, not only the password, even when the tile
// that declared them is not loaded.
func TestProfileRemoveDropsEverySecret(t *testing.T) {
	dir := env(t)
	if r := tess("hunter2\n", "profile", "add", "dev", "--tile", "postgres", "--host", "h", "--tls", "disable", "--password-stdin"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	st, vault := openState(t, dir)
	if err := vault.Set(engine.SecretName("dev", "plugin_token"), []byte("tok")); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if r := tess("", "profile", "rm", "dev"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	st, vault = openState(t, dir)
	defer st.Close()
	for _, name := range []string{"password", "plugin_token"} {
		if v, err := vault.Get(engine.SecretName("dev", name)); err != nil || v != nil {
			t.Fatalf("%s kept: %q, %v", name, v, err)
		}
	}
}

func openState(t *testing.T, dir string) (*store.Store, *secrets.Vault) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	key, err := secrets.MasterKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := secrets.OpenVault(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	return st, vault
}

func TestClearHistoryAndAudit(t *testing.T) {
	dir := env(t)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a", "b"} {
		st.AddHistory(store.HistoryEntry{Profile: p, Statement: "CREATE ROLE x PASSWORD 'old'"})
		st.AddAudit(store.AuditEntry{Actor: "me", Profile: p, Statement: "CREATE ROLE x PASSWORD 'old'"})
	}
	st.Close()

	if r := tess("", "history", "clear", "-c", "a"); r.code != 0 || !strings.Contains(r.stdout, "1 history entries removed") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "history", "-c", "b"); r.code != 0 || !strings.Contains(r.stdout, "PASSWORD") {
		t.Fatalf("another profile's history went: %+v", r)
	}
	if r := tess("", "history", "clear"); r.code != 0 || !strings.Contains(r.stdout, "1 history entries removed") {
		t.Fatalf("%+v", r)
	}
	// Without a terminal, clearing the audit log needs --yes.
	if r := tess("", "audit", "clear"); r.code != exitError || !strings.Contains(r.err, "--yes") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "audit", "verify"); r.code != 0 || r.stdout != "audit log intact: 2 entries\n" {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "audit", "clear", "--yes"); r.code != 0 || !strings.Contains(r.stdout, "2 audit entries removed") {
		t.Fatalf("%+v", r)
	}
	r := tess("", "audit", "verify")
	if r.code != 0 || !strings.Contains(r.stdout, "audit log intact: 1 entries") || !strings.Contains(r.stdout, "cleared by") ||
		!strings.Contains(r.stdout, "2 entries removed") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "audit", "nope"); r.code != exitUsage {
		t.Fatalf("%+v", r)
	}
}
