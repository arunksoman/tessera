package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/engine"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

var fakeBinary []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tess-fakeplugin-")
	if err != nil {
		panic(err)
	}
	out := filepath.Join(dir, "fakeplugin")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/fakeplugin")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("building fake plugin: %v\n%s", err, b))
	}
	fakeBinary, err = os.ReadFile(out)
	if err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

var platform = runtime.GOOS + "/" + runtime.GOARCH

// release is a plugin release served over https.
type release struct {
	files  map[string][]byte
	srv    *httptest.Server
	pubKey string
	key    []byte
}

func newRelease(t *testing.T) *release {
	t.Helper()
	pub, priv, err := Keygen()
	if err != nil {
		t.Fatal(err)
	}
	r := &release{files: map[string][]byte{}, pubKey: pub, key: priv}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Path, "/redirect-http/") {
			http.Redirect(w, req, "http://"+req.Host+strings.TrimPrefix(req.URL.Path, "/redirect-http"), http.StatusFound)
			return
		}
		b, ok := r.files[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// publish adds a descriptor for name with the fake binary, signed when sign is true.
func (r *release) publish(t *testing.T, name string, sign bool, edit func(*Descriptor)) string {
	t.Helper()
	r.files["/"+name+"/bin"] = fakeBinary
	d := Descriptor{Name: name, Version: "1.0.0", APIVersion: tile.APIVersion,
		Artifacts: map[string]Artifact{platform: {URL: "bin", SHA256: sum(fakeBinary)}}}
	if edit != nil {
		edit(&d)
	}
	b, _ := json.Marshal(d)
	r.files["/"+name+"/"+DescriptorFile] = b
	if sign {
		sig, err := Sign(r.key, b)
		if err != nil {
			t.Fatal(err)
		}
		r.files["/"+name+"/"+DescriptorFile+".sig"] = sig
	}
	return r.srv.URL + "/" + name + "/" + DescriptorFile
}

func (r *release) installer(t *testing.T) *Installer {
	return &Installer{Root: t.TempDir(), TrustedKeys: map[string]string{"acme": r.pubKey},
		Builtins: []string{"postgres", "mysql"}, HTTP: r.srv.Client()}
}

func install(t *testing.T, in *Installer, name string, opt Options) (Record, error) {
	t.Helper()
	p, err := in.Resolve(context.Background(), name, opt)
	if err != nil {
		return Record{}, err
	}
	return in.Install(context.Background(), p)
}

func TestInstallSignedAndRun(t *testing.T) {
	t.Setenv("TESSERA_PLUGIN_TEST_SECRET", "leaked")
	r := newRelease(t)
	in := r.installer(t)
	src := r.publish(t, "redis", true, nil)
	in.Sources = map[string]string{"redis": src}
	p, err := in.Resolve(context.Background(), "redis", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Publisher != "acme" || p.Descriptor.Version != "1.0.0" || p.Artifact.SHA256 != sum(fakeBinary) {
		t.Fatalf("pending = %+v", p)
	}
	rec, err := in.Install(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Manifest.ID != "redis" || !rec.Signed() || !rec.ConfigWarner {
		t.Fatalf("record = %+v", rec)
	}

	tiles, errs := Load(in.Root, in.Builtins, "")
	if len(errs) > 0 || len(tiles) != 1 {
		t.Fatalf("load = %v, %v", tiles, errs)
	}
	pt := tiles[0]
	defer pt.Close()
	tl := AsTile(pt)
	if tl.Manifest().Name != "Fake redis" {
		t.Fatal(tl.Manifest())
	}
	w := tl.(tile.ConfigWarner).ConfigWarnings(tile.ConnConfig{})
	if len(w) != 1 || w[0] != "env:" {
		t.Fatalf("plugin saw tess's environment: %q", w)
	}
	env := tile.Env{Secret: func(context.Context, string) ([]byte, error) { return []byte("pw"), nil }}
	c, err := tl.Open(context.Background(), tile.ConnConfig{}, env)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Session(context.Background(), tile.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.Execute(context.Background(), tile.Request{Text: "rows 3"})
	if err != nil {
		t.Fatal(err)
	}
	var rows int
	for {
		f, err := st.Next(context.Background())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if f.Batch != nil {
			rows += f.Batch.Rows
		}
	}
	if rows != 3 {
		t.Fatalf("rows = %d", rows)
	}
	c.Close()
	if err := Verify(in.Root, "redis"); err != nil {
		t.Fatal(err)
	}
}

func TestTamperedBinaryDoesNotRun(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	in.Sources = map[string]string{"redis": r.publish(t, "redis", true, nil)}
	rec, err := install(t, in, "redis", Options{})
	if err != nil {
		t.Fatal(err)
	}
	path := rec.binaryPath(in.Root)
	b, _ := os.ReadFile(path)
	os.WriteFile(path, append(b, 0), 0o700)
	if err := Verify(in.Root, "redis"); !errors.Is(err, errHash) {
		t.Fatalf("verify = %v", err)
	}
	tiles, _ := Load(in.Root, in.Builtins, "")
	_, err = tiles[0].Open(context.Background(), tile.ConnConfig{}, tile.Env{})
	if err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("open of a tampered plugin = %v", err)
	}
}

func TestUnsignedNeedsConsent(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	src := r.publish(t, "redis", false, nil)
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src}); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Fatalf("err = %v", err)
	}
	p, err := in.Resolve(context.Background(), "redis", Options{From: src, AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Publisher != "" {
		t.Fatal("unsigned plugin has a publisher")
	}
}

func TestUntrustedSignatureRefused(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	src := r.publish(t, "redis", true, nil)
	other, _, _ := Keygen()
	in.TrustedKeys = map[string]string{"other": other}
	_, err := in.Resolve(context.Background(), "redis", Options{From: src, AllowUnsigned: true})
	if err == nil || !strings.Contains(err.Error(), "trusted key") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditedDescriptorRefused(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	src := r.publish(t, "redis", true, nil)
	path := "/redis/" + DescriptorFile
	r.files[path] = []byte(strings.Replace(string(r.files[path]), "1.0.0", "1.0.1", 1))
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src}); err == nil {
		t.Fatal("a descriptor edited after signing was accepted")
	}
}

func TestHashMismatchInstallsNothing(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	src := r.publish(t, "redis", true, nil)
	r.files["/redis/bin"] = append([]byte("evil"), fakeBinary...)
	_, err := install(t, in, "redis", Options{From: src})
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v", err)
	}
	if recs, _ := List(in.Root); len(recs) != 0 {
		t.Fatal("a mismatched binary was installed")
	}
	entries, _ := os.ReadDir(in.Root)
	if len(entries) != 0 {
		t.Fatalf("staging left behind: %v", entries)
	}
}

func TestSHA256Pin(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	src := r.publish(t, "redis", true, nil)
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src, SHA256: strings.Repeat("0", 64)}); err == nil {
		t.Fatal("wrong pin accepted")
	}
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src, SHA256: sum(fakeBinary)}); err != nil {
		t.Fatal(err)
	}
}

func TestDescriptorChecks(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	cases := map[string]func(*Descriptor){
		"describes plugin": func(d *Descriptor) { d.Name = "other" },
		"tile API":         func(d *Descriptor) { d.APIVersion = tile.APIVersion + 1 },
		"no build":         func(d *Descriptor) { d.Artifacts = map[string]Artifact{"plan9/mips": {URL: "bin", SHA256: sum(nil)}} },
		"not https": func(d *Descriptor) {
			d.Artifacts = map[string]Artifact{platform: {URL: "http://example.com/bin", SHA256: sum(fakeBinary)}}
		},
	}
	for want, edit := range cases {
		t.Run(want, func(t *testing.T) {
			src := r.publish(t, "redis", true, edit)
			if _, err := in.Resolve(context.Background(), "redis", Options{From: src}); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}
}

func TestNamesAndSources(t *testing.T) {
	in := &Installer{Root: t.TempDir(), Builtins: []string{"postgres"}}
	for _, name := range []string{"postgres", "../x", "Redis", ""} {
		if _, err := in.Resolve(context.Background(), name, Options{From: "x"}); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	for _, src := range []string{"http://example.com/p.json", "ftp://example.com/p.json", "github:a/..", "github:a", "https://user:pw@example.com/p.json"} {
		if _, err := parseSource(src); err == nil {
			t.Errorf("source %q accepted", src)
		}
	}
	l, err := parseSource("github:acme/tessera-redis")
	if err != nil || l.String() != "https://github.com/acme/tessera-redis/releases/latest/download/tessera-plugin.json" {
		t.Fatalf("%v %v", l, err)
	}
	l, err = parseSource("github:acme/tessera-redis@v1.2.0")
	if err != nil || l.String() != "https://github.com/acme/tessera-redis/releases/download/v1.2.0/tessera-plugin.json" {
		t.Fatalf("%v %v", l, err)
	}
}

func TestRedirectToHTTPRefused(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	r.publish(t, "redis", true, nil)
	src := r.srv.URL + "/redirect-http/redis/" + DescriptorFile
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src}); err == nil || !strings.Contains(err.Error(), "not https") {
		t.Fatalf("err = %v", err)
	}
}

func TestIndex(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	src := r.publish(t, "redis", true, nil)
	r.files["/index.json"] = []byte(`{"plugins":{"redis":"` + src + `","local":"/tmp/x"}}`)
	in.Indexes = []string{r.srv.URL + "/missing.json", r.srv.URL + "/index.json"}
	p, err := in.Resolve(context.Background(), "redis", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != src {
		t.Fatal(p.Source)
	}
	if _, err := in.Resolve(context.Background(), "local", Options{AllowUnsigned: true}); err == nil || !strings.Contains(err.Error(), "local source") {
		t.Fatalf("err = %v", err)
	}
	if _, err := in.Resolve(context.Background(), "nothing", Options{}); err == nil || !strings.Contains(err.Error(), "no source") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalBinaryAndForce(t *testing.T) {
	in := &Installer{Root: t.TempDir()}
	bin := filepath.Join(t.TempDir(), "build")
	os.WriteFile(bin, fakeBinary, 0o700)
	if _, err := install(t, in, "es", Options{From: bin}); err == nil {
		t.Fatal("bare binary installed without --allow-unsigned")
	}
	rec, err := install(t, in, "es", Options{From: bin, AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Signed() || rec.Version != "local" {
		t.Fatalf("record = %+v", rec)
	}
	if _, err := in.Resolve(context.Background(), "es", Options{From: bin, AllowUnsigned: true}); err == nil {
		t.Fatal("reinstall without --force")
	}
	if _, err := install(t, in, "es", Options{From: bin, AllowUnsigned: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := Remove(in.Root, "es"); err != nil {
		t.Fatal(err)
	}
	if recs, _ := List(in.Root); len(recs) != 0 {
		t.Fatal("not removed")
	}
}

func TestPluginClaimingAnotherNameRefused(t *testing.T) {
	in := &Installer{Root: t.TempDir()}
	bin := filepath.Join(t.TempDir(), "build")
	os.WriteFile(bin, fakeBinary, 0o700)
	// The fake plugin calls itself postgres when installed under a name starting with liar.
	_, err := install(t, in, "liar", Options{From: bin, AllowUnsigned: true})
	if err == nil || !strings.Contains(err.Error(), "calls itself") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadSkipsBuiltinNames(t *testing.T) {
	in := &Installer{Root: t.TempDir()}
	bin := filepath.Join(t.TempDir(), "build")
	os.WriteFile(bin, fakeBinary, 0o700)
	if _, err := install(t, in, "pgx", Options{From: bin, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	// A later tess may build in a tile with the same name; the built-in wins.
	tiles, errs := Load(in.Root, []string{"pgx"}, "")
	if len(tiles) != 0 || len(errs) != 1 {
		t.Fatalf("tiles %v, errs %v", tiles, errs)
	}
}

func TestSignFile(t *testing.T) {
	dir := t.TempDir()
	pub, priv, _ := Keygen()
	keyFile := filepath.Join(dir, "key")
	os.WriteFile(keyFile, priv, 0o600)
	desc := filepath.Join(dir, DescriptorFile)
	b, _ := json.Marshal(Descriptor{Name: "redis", Version: "1", Artifacts: map[string]Artifact{}})
	os.WriteFile(desc, b, 0o644)
	if err := SignFile(keyFile, desc); err != nil {
		t.Fatal(err)
	}
	sig, _ := os.ReadFile(desc + ".sig")
	if who, err := verify(map[string]string{"me": pub}, b, sig); err != nil || who != "me" {
		t.Fatalf("%q %v", who, err)
	}
}

func TestDescriptorTessBounds(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	in.TessVersion = "0.3.0"
	for _, c := range []struct {
		min, max string
		want     string
	}{
		{"0.4.0", "", "needs tess 0.4.0 or newer"},
		{"", "0.2.9", "only up to tess 0.2.9"},
		{"soon", "", "not a version"},
	} {
		src := r.publish(t, "redis", true, func(d *Descriptor) { d.MinTess, d.MaxTess = c.min, c.max })
		if _, err := in.Resolve(context.Background(), "redis", Options{From: src}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("min %q max %q: err = %v", c.min, c.max, err)
		}
	}
	src := r.publish(t, "redis", true, func(d *Descriptor) { d.MinTess, d.MaxTess = "0.3.0", "0.3.0" })
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src}); err != nil {
		t.Fatalf("bounds are inclusive: %v", err)
	}
}

// A plugin's stability is shown to users, so only the known words are accepted, never
// arbitrary text from the binary.
func TestManifestStability(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "build")
	os.WriteFile(bin, fakeBinary, 0o700)
	in := &Installer{Root: t.TempDir()}
	if _, err := install(t, in, "shaky", Options{From: bin, AllowUnsigned: true}); err == nil || !strings.Contains(err.Error(), "stability") {
		t.Fatalf("install err = %v", err)
	}
	rec, err := install(t, in, "betadb", Options{From: bin, AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Manifest.Stability != "beta" {
		t.Fatalf("stability = %q", rec.Manifest.Stability)
	}
}

// The binary's own manifest is checked too, at install and again at each start, since the
// descriptor could be wrong and tess could change after install.
func TestManifestTessBounds(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "build")
	os.WriteFile(bin, fakeBinary, 0o700)
	in := &Installer{Root: t.TempDir(), TessVersion: "0.3.0"}
	if _, err := install(t, in, "futuredb", Options{From: bin, AllowUnsigned: true}); err == nil || !strings.Contains(err.Error(), "needs tess 99.0.0") {
		t.Fatalf("install err = %v", err)
	}
	// A development build is newer than any release, so it installs.
	in.TessVersion = ""
	if _, err := install(t, in, "futuredb", Options{From: bin, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	tiles, errs := Load(in.Root, nil, "0.3.0")
	if len(tiles) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Error(), "99.0.0") {
		t.Fatalf("load on an old tess: %v %v", tiles, errs)
	}
	tiles, errs = Load(in.Root, nil, "")
	if len(tiles) != 1 || len(errs) != 0 {
		t.Fatalf("load on dev: %v %v", tiles, errs)
	}
	// If the record were edited to hide the bound, the binary still refuses at start.
	tl := tiles[0]
	tl.tess = "0.3.0"
	defer tl.Close()
	if _, err := tl.Open(context.Background(), tile.ConnConfig{}, tile.Env{}); err == nil || !strings.Contains(err.Error(), "99.0.0") {
		t.Fatalf("start err = %v", err)
	}
}

// A compromised source could serve an older signed release with a known hole, so replacing a
// signed install with an older version needs an explicit choice.
func TestDowngradeRefused(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	at := func(v string) string {
		return r.publish(t, "redis", true, func(d *Descriptor) { d.Version = v })
	}
	if _, err := install(t, in, "redis", Options{From: at("1.2.0")}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1.1.9", "1.2.0-rc.1", "not-a-version"} {
		_, err := in.Resolve(context.Background(), "redis", Options{From: at(v), Force: true})
		if err == nil || !strings.Contains(err.Error(), "--allow-downgrade") {
			t.Errorf("%s over 1.2.0: err = %v", v, err)
		}
	}
	for _, v := range []string{"1.2.0", "1.3.0"} {
		if _, err := in.Resolve(context.Background(), "redis", Options{From: at(v), Force: true}); err != nil {
			t.Errorf("%s over 1.2.0: %v", v, err)
		}
	}
	rec, err := install(t, in, "redis", Options{From: at("1.0.0"), Force: true, AllowDowngrade: true})
	if err != nil || rec.Version != "1.0.0" {
		t.Fatalf("explicit downgrade: %+v, %v", rec, err)
	}
}

// A local build has no version to compare, so it never blocks a later signed install, and an
// unreadable record does not block a repair.
func TestDowngradeCheckSkipsUnversioned(t *testing.T) {
	r := newRelease(t)
	in := r.installer(t)
	bin := filepath.Join(t.TempDir(), "build")
	os.WriteFile(bin, fakeBinary, 0o700)
	if _, err := install(t, in, "redis", Options{From: bin, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	src := r.publish(t, "redis", true, func(d *Descriptor) { d.Version = "0.1.0" })
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src, Force: true}); err != nil {
		t.Fatalf("signed over local: %v", err)
	}
	os.WriteFile(filepath.Join(in.Root, "redis", recordFile), []byte("{"), 0o600)
	if _, err := in.Resolve(context.Background(), "redis", Options{From: src, Force: true}); err != nil {
		t.Fatalf("over a broken record: %v", err)
	}
}

// A plugin that crashes must not leave the manager handing out its dead connection: the next
// request starts the plugin again.
func TestCrashedPluginRestarts(t *testing.T) {
	in := &Installer{Root: t.TempDir()}
	bin := filepath.Join(t.TempDir(), "build")
	os.WriteFile(bin, fakeBinary, 0o700)
	if _, err := install(t, in, "kv", Options{From: bin, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	tiles, errs := Load(in.Root, nil, "")
	if len(errs) > 0 || len(tiles) != 1 {
		t.Fatalf("load = %v, %v", tiles, errs)
	}
	pt := tiles[0]
	defer pt.Close()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	vault, err := secrets.OpenVault(dir, make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveProfile(store.Profile{Name: "kv", Tile: "kv"}, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := vault.Set(engine.SecretName("kv", "password"), []byte("pw")); err != nil {
		t.Fatal(err)
	}
	m := engine.NewManager(engine.New(st, vault, "tester", AsTile(pt)), 4, time.Minute)
	defer m.Close()
	ctx := context.Background()
	c, release, err := m.Acquire(ctx, "kv")
	if err != nil {
		t.Fatal(err)
	}
	release()

	pt.mu.Lock()
	p := pt.proc
	pt.mu.Unlock()
	p.cmd.Process.Kill()
	<-p.client.Done()
	if !c.Lost() {
		t.Fatal("the connection of a killed plugin is not lost")
	}

	fresh, release, err := m.Acquire(ctx, "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if fresh == c {
		t.Fatal("the dead connection was handed out again")
	}
	if err := fresh.Ping(ctx); err != nil {
		t.Fatalf("the restarted plugin does not answer: %v", err)
	}
}
