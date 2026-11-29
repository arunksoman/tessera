//go:build modes

// Connection modes against a real server, started by the test itself inside the server's own
// image, so Unix sockets and peer authentication are real. Run with scripts/test-modes.sh.
package postgres

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/testcerts"
	"github.com/arunksoman/tessera/tile"
)

const modesHBA = `
local   all postgres                peer
local   all peer_user               peer map=me
local   all pw_user                 scram-sha-256
local   all cert_user               peer
hostssl all cert_user   127.0.0.0/8 cert
hostssl all mtls_user   127.0.0.0/8 scram-sha-256 clientcert=verify-ca
hostssl all tls_only    127.0.0.0/8 scram-sha-256
hostnossl all plain_only 127.0.0.0/8 scram-sha-256
host    all md5_user    127.0.0.0/8 md5
host    all pw_user     127.0.0.0/8 scram-sha-256
`

func modesServer(t *testing.T) (certs, socket string) {
	dir := t.TempDir()
	data, certs := filepath.Join(dir, "data"), filepath.Join(dir, "certs")
	socket = "/tmp" // a socket path has a short length limit
	if err := os.Mkdir(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	testcerts.Write(t, certs, "cert_user")
	command := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	command("initdb", "-U", "postgres", "-D", data, "--auth=trust")
	for file, text := range map[string]string{"pg_hba.conf": modesHBA, "pg_ident.conf": "me postgres peer_user\n"} {
		if err := os.WriteFile(filepath.Join(data, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := exec.Command("postgres", "-D", data, "-c", "listen_addresses=127.0.0.1,127.0.0.2", "-c", "unix_socket_directories="+socket,
		"-c", "ssl=on", "-c", "ssl_cert_file="+certs+"/server.pem", "-c", "ssl_key_file="+certs+"/server.key", "-c", "ssl_ca_file="+certs+"/ca.pem")
	srv.Stderr = os.Stderr
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Process.Signal(os.Interrupt); srv.Wait() })
	deadline := time.Now().Add(30 * time.Second)
	for exec.Command("pg_isready", "-q", "-h", socket).Run() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the server did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	command("psql", "-q", "-v", "ON_ERROR_STOP=1", "-h", socket, "-U", "postgres", "-c", `
		CREATE ROLE peer_user LOGIN; CREATE ROLE cert_user LOGIN;
		CREATE ROLE pw_user LOGIN PASSWORD 'pw'; CREATE ROLE mtls_user LOGIN PASSWORD 'pw';
		CREATE ROLE tls_only LOGIN PASSWORD 'pw'; CREATE ROLE plain_only LOGIN PASSWORD 'pw';
		SET password_encryption = 'md5'; CREATE ROLE md5_user LOGIN PASSWORD 'pw';`)
	return certs, socket
}

func TestModes(t *testing.T) {
	certs, socket := modesServer(t)
	ca, otherCA := certs+"/ca.pem", certs+"/other-ca.pem"
	crt, key := certs+"/client.pem", certs+"/client.key"
	rogueCrt, rogueKey := certs+"/rogue.pem", certs+"/rogue.key"
	type vals = map[string]string
	const (
		plain = "f" // pg_stat_ssl.ssl
		tls   = "t"
		fail  = ""
	)
	for _, c := range []struct {
		name string
		v    vals
		want string
	}{
		{"socket, peer", vals{"host": socket, "user": "peer_user"}, plain},
		{"socket, peer as another user", vals{"host": socket, "user": "cert_user"}, fail},
		{"socket, scram", vals{"host": socket, "user": "pw_user"}, plain},
		{"socket, wrong password", vals{"host": socket, "user": "pw_user", "pw": "no"}, fail},
		{"md5", vals{"user": "md5_user", "sslmode": "disable"}, plain},
		{"md5, wrong password", vals{"user": "md5_user", "sslmode": "disable", "pw": "no"}, fail},

		{"disable", vals{"user": "pw_user", "sslmode": "disable"}, plain},
		{"disable, server wants TLS", vals{"user": "tls_only", "sslmode": "disable"}, fail},
		{"allow", vals{"user": "pw_user", "sslmode": "allow"}, plain},
		{"allow, server wants TLS", vals{"user": "tls_only", "sslmode": "allow"}, tls},
		{"prefer", vals{"user": "pw_user", "sslmode": "prefer"}, tls},
		{"prefer, server refuses TLS", vals{"user": "plain_only", "sslmode": "prefer"}, plain},
		{"require", vals{"user": "pw_user", "sslmode": "require"}, tls},
		{"require, server refuses TLS", vals{"user": "plain_only", "sslmode": "require"}, fail},
		{"require with a CA checks it", vals{"user": "pw_user", "sslmode": "require", "sslrootcert": otherCA}, fail},
		{"verify-ca", vals{"user": "pw_user", "sslmode": "verify-ca", "sslrootcert": ca}, tls},
		{"verify-ca, other name", vals{"host": "127.0.0.2", "user": "pw_user", "sslmode": "verify-ca", "sslrootcert": ca}, tls},
		{"verify-ca, other CA", vals{"user": "pw_user", "sslmode": "verify-ca", "sslrootcert": otherCA}, fail},
		{"verify-ca, no CA", vals{"user": "pw_user", "sslmode": "verify-ca"}, fail},
		{"verify-full", vals{"user": "pw_user", "sslmode": "verify-full", "sslrootcert": ca}, tls},
		{"verify-full by name", vals{"host": "localhost", "user": "pw_user", "sslmode": "verify-full", "sslrootcert": ca}, tls},
		{"verify-full, other name", vals{"host": "127.0.0.2", "user": "pw_user", "sslmode": "verify-full", "sslrootcert": ca}, fail},
		{"verify-full, other CA", vals{"user": "pw_user", "sslmode": "verify-full", "sslrootcert": otherCA}, fail},
		{"verify-full, no CA", vals{"user": "pw_user", "sslmode": "verify-full"}, fail},
		{"verify-full, server refuses TLS", vals{"user": "plain_only", "sslmode": "verify-full", "sslrootcert": ca}, fail},
		{"default is verify-full", vals{"host": "127.0.0.2", "user": "pw_user", "sslrootcert": ca}, fail},
		{"default with a CA", vals{"user": "pw_user", "sslrootcert": ca}, tls},

		{"client certificate alone", vals{"user": "cert_user", "sslrootcert": ca, "sslcert": crt, "sslkey": key}, tls},
		{"client certificate missing", vals{"user": "cert_user", "sslrootcert": ca}, fail},
		{"client certificate from another CA", vals{"user": "cert_user", "sslrootcert": ca, "sslcert": rogueCrt, "sslkey": rogueKey}, fail},
		{"client certificate and password", vals{"user": "mtls_user", "sslrootcert": ca, "sslcert": crt, "sslkey": key}, tls},
		{"password without the client certificate", vals{"user": "mtls_user", "sslrootcert": ca}, fail},
	} {
		t.Run(c.name, func(t *testing.T) {
			v, pw := vals{"host": "127.0.0.1", "port": "5432", "database": "postgres"}, "pw"
			for k, s := range c.v {
				if k == "pw" {
					pw = s
				} else {
					v[k] = s
				}
			}
			env := tile.Env{Secret: func(context.Context, string) ([]byte, error) { return []byte(pw), nil }}
			conn, err := Tile{}.Open(context.Background(), tile.ConnConfig{Values: v}, env)
			if err != nil {
				if c.want != fail {
					t.Fatal(err)
				}
				t.Log(err)
				return
			}
			defer conn.Close()
			s, err := conn.Session(context.Background(), tile.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			st, err := s.Execute(context.Background(), tile.Request{Text: `SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()`})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			got := "nothing"
			for f, err := st.Next(context.Background()); f.Done == nil; f, err = st.Next(context.Background()) {
				if err != nil {
					t.Fatal(err)
				}
				if f.Batch != nil {
					got = string(f.Batch.Cells[0].Raw)
				}
			}
			if got != c.want {
				t.Fatalf("connected with ssl %q, want %q", got, c.want)
			}
		})
	}
}
