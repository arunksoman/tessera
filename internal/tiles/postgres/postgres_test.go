package postgres

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arunksoman/tessera/tile"
)

func TestConnStringCannotInjectSettings(t *testing.T) {
	hostile := `x' sslmode='disable`
	cfg, err := pgconn.ParseConfig(connString(map[string]string{
		"host": "db.example.com", "user": hostile, "database": `a\b`, "sslmode": "require",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != hostile {
		t.Fatalf("user = %q", cfg.User)
	}
	if cfg.Database != `a\b` {
		t.Fatalf("database = %q", cfg.Database)
	}
	if cfg.TLSConfig == nil {
		t.Fatal("a value in user turned TLS off")
	}
}

func TestConnStringIgnoresUnknownKeys(t *testing.T) {
	got := connString(map[string]string{"host": "h", "servicefile": "/etc/passwd", "passfile": "/x", "password": "secret"})
	if got != "host='h' sslmode='verify-full' " {
		t.Fatalf("connString = %q", got)
	}
}

func TestNewProfilesVerifyTLSByDefault(t *testing.T) {
	t.Setenv("PGSSLMODE", "disable") // the environment must not weaken a profile either
	cfg, err := pgconn.ParseConfig(connString(map[string]string{"host": "db.example.com", "user": "u"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLSConfig == nil || cfg.TLSConfig.InsecureSkipVerify || cfg.TLSConfig.ServerName != "db.example.com" {
		t.Fatalf("TLS = %+v", cfg.TLSConfig)
	}
	if len(cfg.Fallbacks) != 0 {
		t.Fatalf("a verify-full profile must not fall back to plaintext: %+v", cfg.Fallbacks)
	}
}

var _ tile.KeyDescriber = tree{}

func TestAppendBytea(t *testing.T) {
	for _, in := range []string{`\x00ff5c27`, `\000\377\\'`} { // hex, then the escape format
		got, err := appendBytea([]byte("keep"), []byte(in))
		if err != nil || string(got) != "keep\x00\xff\\'" {
			t.Errorf("%s: %q, %v", in, got, err)
		}
	}
	if _, err := appendBytea(nil, []byte(`\xzz`)); err == nil {
		t.Error("bad hex decoded")
	}
}

// An import moves each identity or serial sequence to the largest value loaded into its column.
func TestAdvanceStepTakesTheLargestLoadedValue(t *testing.T) {
	null := tile.Value{Kind: tile.KindNull}
	seqs := map[string]string{"id": `public."T_id_seq"`, "n": "public.t_n_seq", "absent": "public.x"}
	rows := [][]tile.Value{
		{tile.Text("9"), tile.Text("-5"), tile.Text("a")},
		{tile.Text("10"), null, tile.Text("b")},
		{tile.Text("2"), tile.Text("-7"), tile.Text("c")},
	}
	st, ok := advanceStep(seqs, []string{"id", "n", "v"}, rows)
	if !ok {
		t.Fatal("no step")
	}
	var args []string
	for _, a := range st.Request.Args {
		args = append(args, string(a.Raw))
	}
	if got := strings.Join(args, "|"); got != `public."T_id_seq"|10|public.t_n_seq|-5` {
		t.Fatalf("args = %s", got)
	}
	if !strings.HasPrefix(st.Request.Text, "SELECT setval(v.seq, v.m) FROM (VALUES ($1::regclass, $2::bigint), ($3::regclass, $4::bigint))") || st.ExpectRows != -1 {
		t.Fatalf("step = %+v", st)
	}
	if !strings.Contains(st.Preview, `('public."T_id_seq"'::regclass, 10)`) {
		t.Fatalf("preview = %s", st.Preview)
	}
	// No sequence among the fields, or only NULLs, needs no step.
	if _, ok := advanceStep(seqs, []string{"v"}, [][]tile.Value{{tile.Text("x")}}); ok {
		t.Fatal("a step for a field without a sequence")
	}
	if _, ok := advanceStep(seqs, []string{"id"}, [][]tile.Value{{null}}); ok {
		t.Fatal("a step for NULLs only")
	}
}
