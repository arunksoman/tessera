//go:build modes

// Connection modes against a real server, started by the test itself inside the server's own
// image, so Unix sockets are real. Run with scripts/test-modes.sh.
package mysql

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arunksoman/tessera/internal/testcerts"
	"github.com/arunksoman/tessera/tile"
)

func modesServer(t *testing.T, mariadb bool) (certs, socket string) {
	dir := t.TempDir()
	data, certs := filepath.Join(dir, "data"), filepath.Join(dir, "certs")
	socket = "/tmp/modes.sock" // a socket path has a short length limit
	if err := os.Mkdir(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	testcerts.Write(t, certs, "cert_user")
	name, args := "mysqld", []string{"--no-defaults", "--initialize-insecure", "--datadir=" + data}
	if mariadb {
		name, args = "mariadb-install-db", []string{"--no-defaults", "--datadir=" + data, "--skip-test-db", "--auth-root-authentication-method=normal"}
	}
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
	args = []string{"--no-defaults", "--datadir=" + data, "--socket=" + socket, "--port=3306", "--bind-address=0.0.0.0", "--skip-name-resolve",
		"--pid-file=" + dir + "/pid", "--ssl-ca=" + certs + "/ca.pem", "--ssl-cert=" + certs + "/server.pem", "--ssl-key=" + certs + "/server.key"}
	if mariadb {
		name, args = "mariadbd", append(args, "--plugin-load-add=auth_ed25519")
	} else {
		name, args = "mysqld", append(args, "--mysqlx=OFF")
		// 8.0 always has the native password plugin, and no flag for it.
		if out, _ := exec.Command("mysqld", "--version").Output(); !strings.Contains(string(out), "Ver 8.0.") {
			args = append(args, "--mysql-native-password=ON")
		}
	}
	srv := exec.Command(name, args...)
	srv.Stderr = os.Stderr
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Process.Signal(syscall.SIGTERM); srv.Wait() })
	db, err := sql.Open("mysql", "root@unix("+socket+")/")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deadline := time.Now().Add(60 * time.Second)
	for db.Ping() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the server did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	stmts := []string{
		`CREATE USER tls_only@'%' IDENTIFIED BY 'pw' REQUIRE SSL`,
		`CREATE USER cert_user@'%' IDENTIFIED BY 'pw' REQUIRE SUBJECT '/CN=cert_user'`,
		`CREATE USER x509_user@'%' IDENTIFIED BY 'pw' REQUIRE X509`,
		`CREATE USER pw_user@'%' IDENTIFIED BY 'pw'`,
	}
	if mariadb {
		stmts = append(stmts, `CREATE USER ed_user@'%' IDENTIFIED VIA ed25519 USING PASSWORD('pw')`,
			`CREATE USER native_user@'%' IDENTIFIED VIA mysql_native_password USING PASSWORD('pw')`,
			`CREATE OR REPLACE USER mysql@localhost IDENTIFIED VIA unix_socket`)
	} else {
		stmts = append(stmts, `CREATE USER sha256_user@'%' IDENTIFIED WITH sha256_password BY 'pw'`,
			`CREATE USER caching_user@'%' IDENTIFIED WITH caching_sha2_password BY 'pw'`,
			`CREATE USER native_user@'%' IDENTIFIED WITH mysql_native_password BY 'pw'`)
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return certs, socket
}

func TestModes(t *testing.T) {
	_, err := exec.LookPath("mariadbd")
	mariadb := err == nil
	certs, socket := modesServer(t, mariadb)
	ca, otherCA := certs+"/ca.pem", certs+"/other-ca.pem"
	crt, key := certs+"/client.pem", certs+"/client.key"
	rogueCrt, rogueKey := certs+"/rogue.pem", certs+"/rogue.key"
	type vals = map[string]string
	const (
		plain = "plain"
		tls   = "tls"
		fail  = "fail"
	)
	type mode struct {
		name string
		v    vals
		want string
	}
	cases := []mode{
		{"socket", vals{"socket": socket, "user": "pw_user"}, plain},
		{"socket, wrong password", vals{"socket": socket, "user": "pw_user", "pw": "no"}, fail},
		{"DISABLED", vals{"user": "pw_user", "tlsmode": "DISABLED"}, plain},
		{"DISABLED, server wants TLS", vals{"user": "tls_only", "tlsmode": "DISABLED"}, fail},
		{"PREFERRED", vals{"user": "pw_user", "tlsmode": "PREFERRED"}, tls},
		{"REQUIRED", vals{"user": "tls_only", "tlsmode": "REQUIRED"}, tls},
		{"VERIFY_CA", vals{"user": "pw_user", "tlsmode": "VERIFY_CA", "tlsca": ca}, tls},
		{"VERIFY_CA, other name", vals{"host": "127.0.0.2", "user": "pw_user", "tlsmode": "VERIFY_CA", "tlsca": ca}, tls},
		{"VERIFY_CA, other CA", vals{"user": "pw_user", "tlsmode": "VERIFY_CA", "tlsca": otherCA}, fail},
		{"VERIFY_CA, no CA", vals{"user": "pw_user", "tlsmode": "VERIFY_CA"}, fail},
		{"VERIFY_IDENTITY", vals{"user": "pw_user", "tlsmode": "VERIFY_IDENTITY", "tlsca": ca}, tls},
		{"VERIFY_IDENTITY by name", vals{"host": "localhost", "user": "pw_user", "tlsmode": "VERIFY_IDENTITY", "tlsca": ca}, tls},
		{"VERIFY_IDENTITY, other name", vals{"host": "127.0.0.2", "user": "pw_user", "tlsmode": "VERIFY_IDENTITY", "tlsca": ca}, fail},
		{"VERIFY_IDENTITY, other CA", vals{"user": "pw_user", "tlsmode": "VERIFY_IDENTITY", "tlsca": otherCA}, fail},
		{"VERIFY_IDENTITY, no CA", vals{"user": "pw_user", "tlsmode": "VERIFY_IDENTITY"}, fail},
		{"default is VERIFY_IDENTITY", vals{"host": "127.0.0.2", "user": "pw_user", "tlsca": ca}, fail},
		{"default with a CA", vals{"user": "pw_user", "tlsca": ca}, tls},

		{"client certificate by subject", vals{"user": "cert_user", "tlsca": ca, "tlscert": crt, "tlskey": key}, tls},
		{"client certificate, any", vals{"user": "x509_user", "tlsca": ca, "tlscert": crt, "tlskey": key}, tls},
		{"client certificate missing", vals{"user": "x509_user", "tlsca": ca}, fail},
		{"client certificate from another CA", vals{"user": "x509_user", "tlsca": ca, "tlscert": rogueCrt, "tlskey": rogueKey}, fail},
		{"client certificate, wrong password", vals{"user": "x509_user", "pw": "no", "tlsca": ca, "tlscert": crt, "tlskey": key}, fail},

		{"native password", vals{"user": "native_user", "tlsca": ca}, tls},
		{"native password, no TLS", vals{"user": "native_user", "tlsmode": "DISABLED"}, plain},
	}
	if mariadb {
		cases = append(cases,
			mode{"ed25519", vals{"user": "ed_user", "tlsca": ca}, tls},
			mode{"ed25519, no TLS", vals{"user": "ed_user", "tlsmode": "DISABLED"}, plain},
			mode{"ed25519, wrong password", vals{"user": "ed_user", "tlsca": ca, "pw": "no"}, fail},
			mode{"socket, unix_socket auth", vals{"socket": socket, "user": "mysql", "pw": ""}, plain})
	} else {
		cases = append(cases,
			// Without TLS the driver encrypts the password with the server's RSA key.
			mode{"sha256", vals{"user": "sha256_user", "tlsca": ca}, tls},
			mode{"sha256, no TLS", vals{"user": "sha256_user", "tlsmode": "DISABLED"}, plain},
			mode{"sha256, wrong password", vals{"user": "sha256_user", "tlsca": ca, "pw": "no"}, fail},
			mode{"caching_sha2, no TLS", vals{"user": "caching_user", "tlsmode": "DISABLED"}, plain},
			mode{"caching_sha2", vals{"user": "caching_user", "tlsca": ca}, tls},
			mode{"caching_sha2, wrong password", vals{"user": "caching_user", "tlsca": ca, "pw": "no"}, fail})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, pw := vals{"host": "127.0.0.1", "port": "3306"}, "pw"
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
			st, err := s.Execute(context.Background(), tile.Request{Text: `SHOW SESSION STATUS LIKE 'Ssl_cipher'`})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			got := plain
			for f, err := st.Next(context.Background()); f.Done == nil; f, err = st.Next(context.Background()) {
				if err != nil {
					t.Fatal(err)
				}
				if f.Batch != nil && len(f.Batch.Cells[1].Raw) > 0 {
					got = tls
				}
			}
			if c.name == "ed25519" {
				// 1 challenge in 256 ends in a zero byte, which the driver mishandles.
				for range 1500 {
					conn, err := Tile{}.Open(context.Background(), tile.ConnConfig{Values: v}, env)
					if err != nil {
						t.Fatal(err)
					}
					conn.Close()
				}
			}
			if got != c.want {
				t.Fatalf("connected with %s, want %s", got, c.want)
			}
		})
	}
}
