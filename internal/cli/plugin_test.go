package cli

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/ioformat"
	"github.com/arunksoman/tessera/internal/plugins"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

// runThrough runs text on a profile through the engine tess builds, installed plugins
// included, and returns the result as CSV.
func runThrough(t *testing.T, profile, text string) string {
	t.Helper()
	a := &App{Stdout: io.Discard, Stderr: io.Discard, Version: "test"}
	e, done, err := a.OpenEngine()
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	conn, err := e.Open(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var b strings.Builder
	if _, err := ioformat.Copy(ioformat.NewCSV(&b, true), func(sink func(tile.Frame) error) error {
		return conn.Run(context.Background(), text, engine.RunOptions{}, func(_ int, f tile.Frame) error { return sink(f) })
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestPluginTrust(t *testing.T) {
	env(t)
	if r := tess("", "plugin", "trust", "acme", "not-a-key"); r.code != exitError {
		t.Fatalf("bad key accepted: %+v", r)
	}
	key := filepath.Join(t.TempDir(), "key")
	r := tess("", "plugin", "keygen", "--out", key)
	if r.code != exitOK {
		t.Fatal(r)
	}
	pub := strings.TrimSpace(r.stdout)
	if r := tess("", "plugin", "keygen", "--out", key); r.code == exitOK {
		t.Fatal("keygen overwrote an existing key")
	}
	if r := tess("", "plugin", "trust", "acme", pub); r.code != exitOK {
		t.Fatal(r)
	}
	if r := tess("", "plugin", "keys"); !strings.Contains(r.stdout, "acme\t"+pub) {
		t.Fatal(r)
	}
	if r := tess("", "plugin", "untrust", "acme"); r.code != exitOK {
		t.Fatal(r)
	}
	if r := tess("", "plugin", "keys"); r.stdout != "" {
		t.Fatal(r)
	}
}

func TestPluginInstallNeedsConsent(t *testing.T) {
	env(t)
	// tess() has no terminal, so without --yes nobody can confirm.
	r := tess("", "plugin", "install", "redis", "--from", "github:acme/tessera-redis")
	if r.code != exitError || !strings.Contains(r.err, "confirmation") {
		t.Fatalf("%+v", r)
	}
	r = tess("", "plugin", "install", "postgres", "--yes", "--from", "./x")
	if r.code != exitError || !strings.Contains(r.err, "built into tess") {
		t.Fatalf("%+v", r)
	}
	r = tess("", "plugin", "install", "redis", "--yes")
	if r.code != exitError || !strings.Contains(r.err, "no source") {
		t.Fatalf("%+v", r)
	}
}

// TestPluginEndToEnd installs a locally built plugin, uses it in a profile, and removes it.
func TestPluginEndToEnd(t *testing.T) {
	env(t)
	bin := filepath.Join(t.TempDir(), "build")
	cmd := exec.Command("go", "build", "-o", bin, "../plugins/testdata/fakeplugin")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if r := tess("", "plugin", "install", "kv", "--yes", "--from", bin); r.code != exitError || !strings.Contains(r.err, "--allow-unsigned") {
		t.Fatalf("unsigned binary: %+v", r)
	}
	r := tess("", "plugin", "install", "kv", "--yes", "--serve", "--allow-unsigned", "--from", bin)
	if r.code != exitOK || !strings.Contains(r.stdout, "installed kv") || !strings.Contains(r.err, "not signed") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "plugin", "serve"); !strings.Contains(r.stdout, "on") {
		t.Fatalf("--serve did not allow plugins in tess serve: %+v", r)
	}
	// A plugin that states no stability shows "-" in that column.
	if r := tess("", "plugin", "list"); !strings.Contains(r.stdout, "kv\tlocal\t-\tunsigned") {
		t.Fatal(r)
	}
	if r := tess("", "plugin", "verify"); r.code != exitOK || !strings.Contains(r.stdout, "kv\tok") {
		t.Fatal(r)
	}
	r = tess("pw\n", "profile", "add", "cache", "--tile", "kv", "--host", "h", "--set", "db=3", "--password-stdin")
	if r.code != exitOK {
		t.Fatalf("%+v", r)
	}
	if got := runThrough(t, "cache", "rows 2"); got != "n\n1\n2\n" {
		t.Fatalf("query through plugin: %q", got)
	}
	if r := tess("", "plugin", "remove", "kv"); r.code != exitOK {
		t.Fatal(r)
	}
	if r := tess("", "connect", "cache"); r.code != exitError || !strings.Contains(r.err, "unknown tile") {
		t.Fatalf("%+v", r)
	}
}

// Tests never reach the official index over the network.
func init() { officialIndex = "" }

// With no configuration, installs trust the project's own key and try its index last, after
// any the user configured; a key the user saved under the same name wins.
func TestInstallerDefaults(t *testing.T) {
	in := newInstaller(store.PluginSettings{}, "root", "1.0.0", "https://official/index.json")
	if in.TrustedKeys[plugins.OfficialPublisher] != plugins.OfficialKey || !slices.Equal(in.Indexes, []string{"https://official/index.json"}) {
		t.Fatalf("%+v", in)
	}
	ps := store.PluginSettings{TrustedKeys: map[string]string{plugins.OfficialPublisher: "mine"}, Indexes: []string{"https://mine"}}
	in = newInstaller(ps, "root", "1.0.0", "https://official/index.json")
	if in.TrustedKeys[plugins.OfficialPublisher] != "mine" || !slices.Equal(in.Indexes, []string{"https://mine", "https://official/index.json"}) {
		t.Fatalf("%+v", in)
	}
	if ps.TrustedKeys[plugins.OfficialPublisher] != "mine" || len(ps.Indexes) != 1 {
		t.Fatal("newInstaller changed the saved settings")
	}
	if _, err := plugins.ParseKey(plugins.OfficialKey); err != nil {
		t.Fatal(err)
	}
}

// tess plugin serve turns plugins in tess serve on and off, so nobody edits config.toml by hand.
func TestPluginServe(t *testing.T) {
	dir := env(t)
	allowed := func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
		return strings.Contains(string(b), "allow_in_server = true")
	}
	if r := tess("", "plugin", "serve", "maybe"); r.code != exitUsage {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "plugin", "serve"); r.code != exitOK || !strings.Contains(r.stdout, "off") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "plugin", "serve", "on"); r.code != exitOK || !allowed() {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "plugin", "serve"); !strings.Contains(r.stdout, "on") {
		t.Fatalf("%+v", r)
	}
	if r := tess("", "plugin", "serve", "off"); r.code != exitOK || allowed() {
		t.Fatalf("%+v", r)
	}
}
