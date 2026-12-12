//go:build integration

package cli

import (
	"strings"
	"testing"
)

// The tests of statements, safety, and redaction that ran through tess query now run on the
// engine, in internal/engine/integration_test.go.

var servers = []struct{ name, tile, port, tlsMode string }{
	{"postgres", "postgres", "55418", "disable"},
	{"mysql", "mysql", "53384", "DISABLED"},
	{"mariadb", "mysql", "53114", "DISABLED"},
}

func each(t *testing.T, extra []string, f func(t *testing.T)) {
	eachIn(t, "tessera_test", extra, f)
}

// eachIn runs f against every server with a "dev" profile on the given database.
func eachIn(t *testing.T, database string, extra []string, f func(t *testing.T)) {
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			env(t)
			args := append([]string{"profile", "add", "dev", "--tile", s.tile, "--host", "127.0.0.1", "--port", s.port,
				"--user", "tessera", "--database", database, "--tls", s.tlsMode, "--password-stdin"}, extra...)
			if r := tess("tessera_dev\n", args...); r.code != 0 {
				t.Fatalf("%+v", r)
			}
			f(t)
		})
	}
}

func TestEndToEndConnect(t *testing.T) {
	each(t, nil, func(t *testing.T) {
		if r := tess("", "connect", "dev"); r.code != 0 || !strings.Contains(r.stdout, "connected to dev") {
			t.Fatalf("%+v", r)
		}
	})
}

func TestEndToEndWrongPassword(t *testing.T) {
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			env(t)
			if r := tess("not-the-password\n", "profile", "add", "dev", "--tile", s.tile, "--host", "127.0.0.1", "--port", s.port,
				"--user", "tessera", "--database", "tessera_test", "--tls", s.tlsMode, "--password-stdin"); r.code != 0 {
				t.Fatalf("%+v", r)
			}
			r := tess("", "connect", "dev")
			if r.code != exitError {
				t.Fatalf("%+v", r)
			}
			if strings.Contains(r.err, "not-the-password") {
				t.Fatalf("password in error output: %s", r.err)
			}
		})
	}
}
