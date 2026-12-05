package mysql

import (
	"context"
	sqldriver "database/sql/driver"
	"errors"
	"strings"
	"testing"

	driver "github.com/go-sql-driver/mysql"

	"github.com/arunksoman/tessera/tile"
)

func TestConfigSafeDefaults(t *testing.T) {
	cfg, err := config(map[string]string{"host": "db.example.com", "user": "u"}, "pw")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ClientFoundRows {
		t.Error("ClientFoundRows must be on, or guarded updates report false conflicts")
	}
	if cfg.MultiStatements || cfg.AllowAllFiles || cfg.AllowCleartextPasswords || cfg.AllowOldPasswords {
		t.Errorf("unsafe option on: %+v", cfg)
	}
	if cfg.TLS == nil || cfg.TLS.InsecureSkipVerify || cfg.TLS.ServerName != "db.example.com" {
		t.Errorf("new connections must verify the server identity by default: %+v", cfg.TLS)
	}
	if cfg.AllowFallbackToPlaintext {
		t.Error("fallback to plaintext must be off by default")
	}
}

func TestConfigTLSModes(t *testing.T) {
	for mode, check := range map[string]struct{ tls, skip, verifier, fallback bool }{
		"DISABLED":        {},
		"PREFERRED":       {tls: true, skip: true, fallback: true},
		"REQUIRED":        {tls: true, skip: true},
		"VERIFY_CA":       {tls: true, skip: true, verifier: true},
		"VERIFY_IDENTITY": {tls: true},
	} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := config(map[string]string{"host": "h", "tlsmode": mode}, "")
			if err != nil {
				t.Fatal(err)
			}
			if (cfg.TLS != nil) != check.tls || cfg.AllowFallbackToPlaintext != check.fallback {
				t.Fatalf("tls=%v fallback=%v", cfg.TLS, cfg.AllowFallbackToPlaintext)
			}
			if cfg.TLS != nil {
				if cfg.TLS.InsecureSkipVerify != check.skip || (cfg.TLS.VerifyPeerCertificate != nil) != check.verifier {
					t.Fatalf("skip=%v verifier=%v", cfg.TLS.InsecureSkipVerify, cfg.TLS.VerifyPeerCertificate != nil)
				}
			}
		})
	}
	if _, err := config(map[string]string{"tlsmode": "NOPE"}, ""); err == nil || !strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("err = %v", err)
	}
}

func TestConfigValuesCannotInject(t *testing.T) {
	hostile := "u:pw@tcp(evil:1)/x?allowAllFiles=true"
	cfg, err := config(map[string]string{"user": hostile, "database": hostile, "tlsmode": "DISABLED"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != hostile || cfg.DBName != hostile || cfg.AllowAllFiles {
		t.Fatalf("%+v", cfg)
	}
}

func TestConfigSocketSkipsTLS(t *testing.T) {
	cfg, err := config(map[string]string{"socket": "/run/mysqld/mysqld.sock", "user": "u"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Net != "unix" || cfg.Addr != "/run/mysqld/mysqld.sock" || cfg.TLS != nil {
		t.Fatalf("%+v", cfg)
	}
}

var _ tile.KeyDescriber = tree{}

type flakyConnector struct {
	sqldriver.Connector
	errs  []error
	calls int
}

func (f *flakyConnector) Connect(context.Context) (sqldriver.Conn, error) {
	f.calls++
	if f.calls <= len(f.errs) {
		return nil, f.errs[f.calls-1]
	}
	return nil, nil
}

func TestRetryLogin(t *testing.T) {
	malformed, denied := driver.ErrMalformPkt, errors.New("access denied")
	for _, c := range []struct {
		errs  []error
		calls int
		want  error
	}{
		{nil, 1, nil},
		{[]error{malformed, malformed}, 3, nil},
		// A refused password is never tried twice, which could lock an account.
		{[]error{denied, denied}, 1, denied},
		{[]error{malformed, denied, denied}, 2, denied},
		{[]error{malformed, malformed, malformed, malformed, malformed}, 4, malformed},
	} {
		f := &flakyConnector{errs: c.errs}
		if _, err := (retryLogin{f}).Connect(context.Background()); !errors.Is(err, c.want) || f.calls != c.calls {
			t.Errorf("%v: %d calls, %v", c.errs, f.calls, err)
		}
	}
}

func TestColumnKind(t *testing.T) {
	cases := map[string]tile.ValueKind{
		"bigint unsigned": tile.KindInt, "tinyint(1)": tile.KindInt, "decimal(20,4)": tile.KindDecimal,
		"varchar(20)": tile.KindText, "varbinary(16)": tile.KindBytes, "longblob": tile.KindBytes,
		"timestamp": tile.KindTime, "json": tile.KindJSON, "enum('a','b')": tile.KindText, "point": tile.KindBytes,
	}
	for native, want := range cases {
		if got := columnKind(native); got != want {
			t.Errorf("%s: %d, want %d", native, got, want)
		}
	}
}
