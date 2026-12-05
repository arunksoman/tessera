package postgres

import (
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

func TestColumnKind(t *testing.T) {
	cases := map[string]tile.ValueKind{
		"bigint": tile.KindInt, "numeric(20,4)": tile.KindDecimal, "double precision": tile.KindFloat,
		"character varying(20)": tile.KindText, "bytea": tile.KindBytes, "boolean": tile.KindBool,
		"timestamp(3) with time zone": tile.KindTime, "jsonb": tile.KindJSON,
		"integer[]": tile.KindOther, "interval": tile.KindOther,
	}
	for native, want := range cases {
		if got := columnKind(native); got != want {
			t.Errorf("%s: %d, want %d", native, got, want)
		}
	}
}
