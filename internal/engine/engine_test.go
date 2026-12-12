package engine

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/arunksoman/tessera/internal/lang/sqlish"
	"github.com/arunksoman/tessera/internal/secrets"
	"github.com/arunksoman/tessera/internal/store"
	"github.com/arunksoman/tessera/tile"
)

// fakeTile records what reaches the "database".
type fakeTile struct {
	executed        []string
	readOnly        []bool
	secret          string
	dialled         bool
	failOn          string
	failMsg         string // the error for failOn, "boom" when empty
	closedStream    int
	closedSession   int
	closedConn      int
	opens           int
	pingErr         error
	inTx            func() (bool, error) // when set, sessions are TxReporters
	affected        *int64
	lang            tile.Language // sqlish.Postgres when nil
	tree            tile.ObjectTree
	batches         int  // extra batches before Done
	blockAfterBatch bool // Next then waits for the context
	perItem         bool // plans are AtomicPerItem, as on a table that cannot roll back
}

func (f *fakeTile) Manifest() tile.Manifest {
	return tile.Manifest{ID: "fake", Name: "Fake", ConnForm: tile.Form{Fields: []tile.FormField{
		{Name: "host", Label: "Host"}, {Name: "port", Label: "Port", Default: "5432"}, {Name: "sslmode", Label: "TLS"}, {Name: "database", Label: "Database"},
		{Name: "password", Label: "Password", Type: "secret"}, {Name: "token", Label: "Token", Type: "secret"},
	}}}
}

func (f *fakeTile) Open(ctx context.Context, _ tile.ConnConfig, env tile.Env) (tile.Conn, error) {
	pw, err := env.Secret(ctx, "password")
	if err != nil {
		return nil, err
	}
	f.secret = string(pw)
	f.opens++
	return fakeConn{f}, nil
}

type fakeConn struct{ f *fakeTile }

func (fakeConn) Capabilities() tile.Capabilities { return tile.Capabilities{} }
func (fakeConn) Ping(context.Context) error      { return nil }
func (c fakeConn) Close() error                  { c.f.closedConn++; return nil }
func (c fakeConn) Tree() tile.ObjectTree         { return c.f.tree }
func (c fakeConn) Language() tile.Language {
	if c.f.lang != nil {
		return c.f.lang
	}
	return sqlish.Postgres.Language()
}
func (c fakeConn) Session(_ context.Context, opt tile.SessionOptions) (tile.Session, error) {
	c.f.readOnly = append(c.f.readOnly, opt.ReadOnly)
	if c.f.inTx != nil {
		return reportingSession{fakeSession{c.f}}, nil
	}
	return fakeSession{c.f}, nil
}

type reportingSession struct{ fakeSession }

func (s reportingSession) InTx(ctx context.Context) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return s.f.inTx()
}

type fakeSession struct{ f *fakeTile }

func (s fakeSession) Close() error               { s.f.closedSession++; return nil }
func (s fakeSession) Ping(context.Context) error { return s.f.pingErr }
func (s fakeSession) Execute(ctx context.Context, req tile.Request) (tile.ResultStream, error) {
	s.f.executed = append(s.f.executed, req.Text)
	if s.f.failOn != "" && strings.Contains(req.Text, s.f.failOn) {
		if s.f.failMsg != "" {
			return nil, errors.New(s.f.failMsg)
		}
		return nil, errors.New("boom")
	}
	return &fakeStream{ctx: ctx, more: s.f.batches, f: s.f, args: len(req.Args), insert: strings.HasPrefix(req.Text, "INSERT")}, nil
}

type fakeStream struct {
	ctx    context.Context
	more   int
	f      *fakeTile
	i      int
	args   int
	insert bool // reports one added record per bound value
}

func (s *fakeStream) Close() error { s.f.closedStream++; return nil }
func (s *fakeStream) Next(context.Context) (tile.Frame, error) {
	if s.i == 2 && s.f.blockAfterBatch {
		<-s.ctx.Done()
		return tile.Frame{}, s.ctx.Err()
	}
	if s.i == 2 && s.more > 0 {
		s.more--
		s.i--
	}
	s.i++
	switch s.i {
	case 1:
		return tile.Frame{Schema: &tile.ResultSchema{Fields: []tile.Field{{Name: "n"}}}}, nil
	case 2:
		return tile.Frame{Batch: &tile.Batch{Rows: 2, Cells: []tile.Value{tile.Text("1"), tile.Text("2")}}}, nil
	case 3:
		sum := &tile.ResultSummary{}
		if s.insert {
			sum.HasAffected, sum.RowsAffected = true, int64(s.args)
		} else if s.f.affected != nil {
			sum.HasAffected, sum.RowsAffected = true, *s.f.affected
		}
		return tile.Frame{Done: sum}, nil
	}
	return tile.Frame{}, io.EOF
}

type fixture struct {
	e    *Engine
	f    *fakeTile
	s    *store.Store
	conn *Conn
}

func setup(t testing.TB, p store.Profile) fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	vault, err := secrets.OpenVault(dir, make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	p.Tile = "fake"
	if p.Name == "" {
		p.Name = "dev"
	}
	if err := st.SaveProfile(p, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := vault.Set(SecretName(p.Name, "password"), []byte("hunter2")); err != nil {
		t.Fatal(err)
	}
	f := &fakeTile{}
	e := New(st, vault, "tester", f)
	c, err := e.Open(context.Background(), p.Name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return fixture{e, f, st, c}
}

func run(fx fixture, text string, confirm Confirm) error {
	return fx.conn.Run(context.Background(), text, RunOptions{Confirm: confirm}, func(int, tile.Frame) error { return nil })
}

func always(bool2 bool) Confirm { return func(Prompt) bool { return bool2 } }

func TestSecretsReachTheTile(t *testing.T) {
	fx := setup(t, store.Profile{})
	if fx.f.secret != "hunter2" {
		t.Fatalf("secret = %q", fx.f.secret)
	}
}

func TestGate(t *testing.T) {
	cases := []struct {
		name     string
		profile  store.Profile
		text     string
		confirm  Confirm
		wantErr  error
		executed int
	}{
		{"read runs", store.Profile{}, "SELECT 1", nil, nil, 1},
		{"write runs in development", store.Profile{}, "UPDATE t SET a=1 WHERE b=2", nil, nil, 1},
		{"drop needs confirm", store.Profile{}, "DROP TABLE t", nil, ErrNeedsConfirm, 0},
		{"drop declined", store.Profile{}, "DROP TABLE t", always(false), ErrDeclined, 0},
		{"drop confirmed", store.Profile{}, "DROP TABLE t", always(true), nil, 1},
		{"unbounded delete needs confirm", store.Profile{}, "DELETE FROM t", nil, ErrNeedsConfirm, 0},
		{"production write needs confirm", store.Profile{Env: "production"}, "UPDATE t SET a=1 WHERE b=2", nil, ErrNeedsConfirm, 0},
		{"production read runs", store.Profile{Env: "production"}, "SELECT 1", nil, nil, 1},
		{"read-only refuses write", store.Profile{ReadOnly: true}, "UPDATE t SET a=1 WHERE b=2", always(true), ErrReadOnly, 0},
		{"read-only refuses drop even confirmed", store.Profile{ReadOnly: true}, "DROP TABLE t", always(true), ErrReadOnly, 0},
		{"read-only allows select", store.Profile{ReadOnly: true}, "SELECT 1", nil, nil, 1},
		{"script is gated before anything runs", store.Profile{}, "SELECT 1; INSERT INTO t VALUES (1); DROP TABLE t", nil, ErrNeedsConfirm, 0},
		{"read-only script is gated first", store.Profile{ReadOnly: true}, "SELECT 1; DELETE FROM t WHERE a=1", nil, ErrReadOnly, 0},
		{"each statement runs alone", store.Profile{}, "SELECT 1; SELECT 2", nil, nil, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := setup(t, c.profile)
			err := run(fx, c.text, c.confirm)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if len(fx.f.executed) != c.executed {
				t.Fatalf("executed %q, want %d statements", fx.f.executed, c.executed)
			}
		})
	}
}

func TestPromptExplainsTheRisk(t *testing.T) {
	fx := setup(t, store.Profile{Env: "production"})
	var got []Prompt
	err := run(fx, "SELECT 1; DROP TABLE t", func(p Prompt) bool { got = append(got, p); return true })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Statement != "DROP TABLE t" || got[0].Env != "production" || got[0].Class.Risk != tile.RiskDestructive {
		t.Fatalf("prompts = %+v", got)
	}
}

func TestReadOnlyProfileUsesReadOnlySession(t *testing.T) {
	fx := setup(t, store.Profile{ReadOnly: true})
	if err := run(fx, "SELECT 1", nil); err != nil {
		t.Fatal(err)
	}
	if len(fx.f.readOnly) != 1 || !fx.f.readOnly[0] {
		t.Fatalf("sessions = %v", fx.f.readOnly)
	}
}

func TestHistoryIsRedacted(t *testing.T) {
	for _, stmt := range []string{"CREATE ROLE a PASSWORD 'hunter2'", "CREATE ROLE a PASSWORD U&'hunter2'"} {
		fx := setup(t, store.Profile{})
		if err := run(fx, stmt, nil); err != nil {
			t.Fatal(err)
		}
		h, err := fx.s.History("dev", 10)
		if err != nil || len(h) != 1 {
			t.Fatalf("%+v %v", h, err)
		}
		if strings.Contains(h[0].Statement, "hunter2") {
			t.Fatalf("secret in history: %s", h[0].Statement)
		}
	}
}

// Databases quote statements in errors, so stored error text must not undo redaction.
func TestStoredErrorsHideSecrets(t *testing.T) {
	cases := []struct {
		name, stmt, msg string
		keep            string // still in the stored error
	}{
		{"redacted statement quoted back", "CREATE ROLE a PASSWORD 'hunter2'",
			`ERROR: syntax error at or near "'hunter2'" (SQLSTATE 42601)`, "(SQLSTATE 42601)"},
		{"redacted statement, not a syntax error", "ALTER ROLE a PASSWORD 'hunter2'",
			`ERROR: role "a" does not exist, given 'hunter2'`, "ERROR: role"},
		{"unparsed statement", "ALTER USER a IDENTIFIED BY hunter2",
			"Error 1064: You have an error in your SQL syntax; check the manual near 'hunter2' at line 1", "Error 1064"},
		{"unclosed quote", "ALTER USER a IDENTIFIED BY hunter2",
			"syntax error near 'hunter2", "syntax error near"},
		{"connection string in the error", "SELECT dblink_connect('c', 'host=h password=hunter2')",
			"could not establish connection: host=h password=hunter2", "could not establish connection"},
		{"multi-line error", "CREATE ROLE a PASSWORD 'hunter2'",
			"first line\nnear 'hunter2'", "first line\nnear "},
		{"unicode string password", "ALTER ROLE a PASSWORD U&'hunter2'",
			`ERROR: role "a" does not exist, given U&'hunter2'`, "ERROR: role"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := setup(t, store.Profile{})
			fx.f.failOn, fx.f.failMsg = "hunter2", c.msg
			err := run(fx, c.stmt, nil)
			if err == nil || !strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("the caller should get the whole error: %v", err)
			}
			h, _ := fx.s.History("dev", 1)
			if len(h) != 1 || strings.Contains(h[0].Error, "hunter2") || !strings.Contains(h[0].Error, c.keep) {
				t.Fatalf("history = %+v", h)
			}
			if _, err := fx.s.VerifyAudit(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStoredErrorKeepsOrdinaryText(t *testing.T) {
	fx := setup(t, store.Profile{})
	fx.f.failOn, fx.f.failMsg = "UPDATE", `ERROR: relation "t" does not exist`
	run(fx, "UPDATE t SET a = 'x' WHERE b = 1", nil)
	if h, _ := fx.s.History("dev", 1); len(h) != 1 || h[0].Error != `ERROR: relation "t" does not exist` {
		t.Fatalf("history = %+v", h)
	}
}

func TestAuditCoversWritesOnly(t *testing.T) {
	fx := setup(t, store.Profile{})
	if err := run(fx, "SELECT 1; UPDATE t SET a=1 WHERE b=2", nil); err != nil {
		t.Fatal(err)
	}
	if n, err := fx.s.VerifyAudit(); err != nil || n != 1 {
		t.Fatalf("audit entries = %d, %v", n, err)
	}
}

func TestFailureIsRecordedAndStopsTheScript(t *testing.T) {
	fx := setup(t, store.Profile{})
	fx.f.failOn = "UPDATE"
	err := run(fx, "SELECT 1; UPDATE t SET a=1 WHERE b=2; SELECT 3", nil)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if len(fx.f.executed) != 2 {
		t.Fatalf("executed = %q", fx.f.executed)
	}
	h, _ := fx.s.History("dev", 10)
	if len(h) != 2 || h[0].Error == "" || h[1].Error != "" {
		t.Fatalf("history = %+v", h)
	}
	if n, _ := fx.s.VerifyAudit(); n != 1 {
		t.Fatalf("a failed write must still be audited: %d", n)
	}
}

func TestSinkErrorStopsAndClosesStream(t *testing.T) {
	fx := setup(t, store.Profile{})
	stop := errors.New("stop")
	err := fx.conn.Run(context.Background(), "SELECT 1", RunOptions{}, func(int, tile.Frame) error { return stop })
	if !errors.Is(err, stop) {
		t.Fatalf("err = %v", err)
	}
	if fx.f.closedStream != 1 {
		t.Fatalf("stream closed %d times", fx.f.closedStream)
	}
}

func TestUnknownProfileAndTile(t *testing.T) {
	fx := setup(t, store.Profile{})
	if _, err := fx.e.Open(context.Background(), "nope"); err == nil {
		t.Fatal("want an error for an unknown profile")
	}
	if err := fx.s.SaveProfile(store.Profile{Name: "x", Tile: "mystery"}, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.e.Open(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "mystery") {
		t.Fatalf("err = %v", err)
	}
}

func TestPromptsListsEveryConfirmationWithoutRunning(t *testing.T) {
	fx := setup(t, store.Profile{})
	got, err := fx.conn.Prompts("SELECT 1; DROP TABLE a; DELETE FROM b")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Statement != "DROP TABLE a" || got[1].Statement != "DELETE FROM b" {
		t.Fatalf("prompts = %+v", got)
	}
	if len(fx.f.executed) != 0 {
		t.Fatalf("ran %q", fx.f.executed)
	}
	if got, err := fx.conn.Prompts("SELECT 1"); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}

	ro := setup(t, store.Profile{ReadOnly: true})
	if _, err := ro.conn.Prompts("DROP TABLE a"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only: %v", err)
	}
}

func TestSecretPresenceAndDelete(t *testing.T) {
	fx := setup(t, store.Profile{})
	if ok, err := fx.e.HasSecret("dev", "password"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if err := fx.e.vault.Delete(SecretName("dev", "password")); err != nil {
		t.Fatal(err)
	}
	if ok, err := fx.e.HasSecret("dev", "password"); err != nil || ok {
		t.Fatalf("after delete: %v %v", ok, err)
	}
}

func secretOf(t *testing.T, e *Engine, profile, name string) string {
	t.Helper()
	v, err := e.vault.Get(SecretName(profile, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(v)
}

// A blank secret keeps the saved one only while the profile reaches the same server.
func TestSaveProfileSecrets(t *testing.T) {
	fx := setup(t, store.Profile{Values: map[string]string{"host": "a", "database": "d"}}) // dev, password hunter2
	e := fx.e
	edit := func(values map[string]string, secrets map[string][]byte) error {
		return e.SaveProfile(store.Profile{Name: "dev", Tile: "fake", Values: values}, store.SaveOptions{From: "dev"}, secrets)
	}
	// Another database on the same server keeps the password, and so does a form that fills
	// in the default port.
	if err := edit(map[string]string{"host": "a", "database": "other"}, nil); err != nil || secretOf(t, e, "dev", "password") != "hunter2" {
		t.Fatalf("%v", err)
	}
	if err := edit(map[string]string{"host": "a", "port": "5432"}, nil); err != nil || secretOf(t, e, "dev", "password") != "hunter2" {
		t.Fatalf("default port: %v", err)
	}
	// A new host needs the password again, and nothing is saved until it is given.
	for _, values := range []map[string]string{{"host": "b"}, {"host": "a", "sslmode": "disable"}, {"host": "a", "port": "1"}, {"host": "a", "socket": "/s"}} {
		err := edit(values, nil)
		if !errors.Is(err, ErrSecretNeeded) || !strings.Contains(err.Error(), "Password") {
			t.Fatalf("%v: %v", values, err)
		}
		if p, _ := fx.s.Profile("dev"); p.Values["host"] != "a" || p.Values["sslmode"] != "" {
			t.Fatalf("saved %+v", p)
		}
	}
	if err := edit(map[string]string{"host": "b"}, map[string][]byte{"password": []byte("new")}); err != nil || secretOf(t, e, "dev", "password") != "new" {
		t.Fatalf("%v", err)
	}
	// A secret that was never saved needs nothing.
	if secretOf(t, e, "dev", "token") != "" {
		t.Fatal("token set")
	}
}

// urlTile stands for a plugin that names its own fields: its server is a url.
type urlTile struct{ *fakeTile }

func (urlTile) Manifest() tile.Manifest {
	return tile.Manifest{ID: "urlplug", Name: "URL plugin", ConnForm: tile.Form{Fields: []tile.FormField{
		{Name: "url", Label: "URL"}, {Name: "database", Label: "Database"}, {Name: "user", Label: "User"},
		{Name: "timeout", Label: "Timeout", Default: "30"}, {Name: "token", Label: "Token", Type: "secret"},
		{Name: "compress", Label: "Compress", Type: "bool"}, {Name: "mode", Label: "Mode", Type: "enum", Options: []string{"safe", "weak"}},
	}}}
}

// Any setting outside a short list counts as a server change, whatever a tile calls it.
func TestSaveProfileSecretsDefaultDeny(t *testing.T) {
	fx := setup(t, store.Profile{Values: map[string]string{"host": "a", "database": "d"}}) // dev, password hunter2
	e := New(fx.s, fx.e.vault, "tester", fx.f, urlTile{fx.f})
	plug := store.Profile{Name: "kv", Tile: "urlplug", Values: map[string]string{"url": "https://a", "database": "d", "user": "u"}}
	if err := e.SaveProfile(plug, store.SaveOptions{}, map[string][]byte{"token": []byte("tok")}); err != nil {
		t.Fatal(err)
	}
	edit := func(name, tileID string, values map[string]string, secrets map[string][]byte) error {
		return e.SaveProfile(store.Profile{Name: name, Tile: tileID, Values: values}, store.SaveOptions{From: name}, secrets)
	}
	// The same server under another database or user keeps the token, and so does a form that
	// fills in a default.
	for _, values := range []map[string]string{
		{"url": "https://a", "database": "other", "user": "u"},
		{"url": "https://a", "database": "other", "user": "v"},
		{"url": "https://a", "database": "other", "user": "v", "timeout": "30"},
		{"url": "https://a", "database": "other", "user": "v", "timeout": "30", "compress": "false", "mode": "safe"},
	} {
		if err := edit("kv", "urlplug", values, nil); err != nil || secretOf(t, e, "kv", "token") != "tok" {
			t.Fatalf("%v: %v", values, err)
		}
	}
	// A new url, or any other setting the engine does not know is safe, needs the token again,
	// and nothing is saved until it is given.
	for _, values := range []map[string]string{
		{"url": "https://evil", "database": "other", "user": "v"},
		{"url": "https://a", "database": "other", "user": "v", "timeout": "5"},
		{"url": "https://a", "database": "other", "user": "v", "region": "eu"},
		{"url": "https://a", "database": "other", "user": "v", "mode": "weak"},
		{"url": "https://a", "database": "other", "user": "v", "compress": "true"},
		{"database": "other", "user": "v"},
	} {
		err := edit("kv", "urlplug", values, nil)
		if !errors.Is(err, ErrSecretNeeded) || !strings.Contains(err.Error(), "Token") {
			t.Fatalf("%v: %v", values, err)
		}
		if p, _ := fx.s.Profile("kv"); p.Values["url"] != "https://a" || p.Values["database"] != "other" || p.Values["timeout"] != "30" || p.Values["region"] != "" {
			t.Fatalf("saved %+v", p)
		}
	}
	if err := edit("kv", "urlplug", map[string]string{"url": "https://b"}, map[string][]byte{"token": []byte("new")}); err != nil || secretOf(t, e, "kv", "token") != "new" {
		t.Fatalf("typed again: %v", err)
	}
	// The built-in fields of before still count, and so does a setting outside the form.
	for _, values := range []map[string]string{{"host": "a", "tlsmode": "skip-verify"}, {"host": "a", "options": "-c x=y"}} {
		if err := edit("dev", "fake", values, nil); !errors.Is(err, ErrSecretNeeded) {
			t.Fatalf("%v: %v", values, err)
		}
	}
	if err := edit("dev", "fake", map[string]string{"host": "a", "database": "x"}, nil); err != nil || secretOf(t, e, "dev", "password") != "hunter2" {
		t.Fatalf("same server: %v", err)
	}
}

// When a profile's tile is not loaded, the engine cannot tell its secrets from its server, so
// none is kept on edit.
func TestSaveProfileSecretsUnloadedTile(t *testing.T) {
	fx := setup(t, store.Profile{})
	gone := store.Profile{Name: "gone", Tile: "missing", Values: map[string]string{"url": "https://a"}}
	if err := fx.s.SaveProfile(gone, store.SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := fx.e.vault.Set(SecretName("gone", "token"), []byte("tok")); err != nil {
		t.Fatal(err)
	}
	moved := gone
	moved.Values = map[string]string{"url": "https://evil"}
	for _, p := range []store.Profile{gone, moved} {
		err := fx.e.SaveProfile(p, store.SaveOptions{From: "gone"}, nil)
		if !errors.Is(err, ErrSecretNeeded) || !strings.Contains(err.Error(), "token") || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("%+v: %v", p.Values, err)
		}
	}
	renamed := moved
	renamed.Name = "gone2"
	if err := fx.e.SaveProfile(renamed, store.SaveOptions{From: "gone"}, nil); !errors.Is(err, ErrSecretNeeded) {
		t.Fatalf("rename: %v", err)
	}
	if p, _ := fx.s.Profile("gone"); p.Values["url"] != "https://a" || secretOf(t, fx.e, "gone", "token") != "tok" {
		t.Fatalf("a refused save changed %+v", p)
	}
	// Typing the secret again saves, and a profile with no saved secret needs nothing.
	if err := fx.e.SaveProfile(moved, store.SaveOptions{From: "gone"}, map[string][]byte{"token": []byte("new")}); err != nil || secretOf(t, fx.e, "gone", "token") != "new" {
		t.Fatalf("typed again: %v", err)
	}
	if err := fx.e.vault.DeletePrefix("gone/"); err != nil {
		t.Fatal(err)
	}
	if err := fx.e.SaveProfile(gone, store.SaveOptions{From: "gone"}, nil); err != nil {
		t.Fatalf("no secrets: %v", err)
	}
}

func TestSaveProfileRenameAndReplace(t *testing.T) {
	fx := setup(t, store.Profile{Values: map[string]string{"host": "a"}}) // dev, password hunter2
	e := fx.e
	if err := e.SaveProfile(store.Profile{Name: "prod", Tile: "fake", Values: map[string]string{"host": "p"}}, store.SaveOptions{},
		map[string][]byte{"password": []byte("prodpw"), "token": []byte("prodtok")}); err != nil {
		t.Fatal(err)
	}
	// New or renamed onto a taken name is refused, and nothing changes.
	if err := e.SaveProfile(store.Profile{Name: "prod", Tile: "fake"}, store.SaveOptions{}, nil); !errors.Is(err, store.ErrProfileExists) {
		t.Fatalf("new: %v", err)
	}
	if err := e.SaveProfile(store.Profile{Name: "prod", Tile: "fake", Values: map[string]string{"host": "a"}}, store.SaveOptions{From: "dev"}, nil); !errors.Is(err, store.ErrProfileExists) {
		t.Fatalf("rename: %v", err)
	}
	if secretOf(t, e, "dev", "password") != "hunter2" || secretOf(t, e, "prod", "password") != "prodpw" {
		t.Fatal("a refused save changed secrets")
	}
	// Renaming to a free name moves the secrets.
	if err := e.SaveProfile(store.Profile{Name: "dev2", Tile: "fake", Values: map[string]string{"host": "a"}}, store.SaveOptions{From: "dev"}, nil); err != nil {
		t.Fatal(err)
	}
	if secretOf(t, e, "dev2", "password") != "hunter2" || secretOf(t, e, "dev", "password") != "" {
		t.Fatal("secret not moved")
	}
	// Renaming over another profile on purpose leaves none of that profile's secrets behind,
	// even one the renamed profile does not have.
	if err := e.SaveProfile(store.Profile{Name: "prod", Tile: "fake", Values: map[string]string{"host": "a"}}, store.SaveOptions{From: "dev2", Replace: true}, nil); err != nil {
		t.Fatal(err)
	}
	if secretOf(t, e, "prod", "password") != "hunter2" || secretOf(t, e, "prod", "token") != "" || secretOf(t, e, "dev2", "password") != "" {
		t.Fatal("replaced profile's secrets kept")
	}
	// Replacing with a new profile keeps no old secret either.
	if err := e.SaveProfile(store.Profile{Name: "prod", Tile: "fake", Values: map[string]string{"host": "x"}}, store.SaveOptions{Replace: true}, nil); err != nil {
		t.Fatal(err)
	}
	if secretOf(t, e, "prod", "password") != "" {
		t.Fatal("old password kept by a replacing profile")
	}
}

// Deleting a profile removes every secret it has, whatever its tile declares.
func TestDeleteProfileRemovesEverySecret(t *testing.T) {
	fx := setup(t, store.Profile{})
	if err := fx.e.vault.Set(SecretName("dev", "from_an_unloaded_plugin"), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := fx.e.DeleteProfile("dev"); err != nil {
		t.Fatal(err)
	}
	if secretOf(t, fx.e, "dev", "password") != "" || secretOf(t, fx.e, "dev", "from_an_unloaded_plugin") != "" {
		t.Fatal("secret kept")
	}
	if _, err := fx.s.Profile("dev"); err == nil {
		t.Fatal("profile kept")
	}
}
