package secrets

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"
)

// TestMain lets the test binary act as another tess process writing to the vault.
func TestMain(m *testing.M) {
	if dir := os.Getenv("VAULT_CHILD_DIR"); dir != "" {
		v, err := OpenVault(dir, testKey())
		if err == nil {
			err = setMany(v, os.Getenv("VAULT_CHILD_PREFIX"), 50)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func setMany(v *Vault, prefix string, n int) error {
	for i := range n {
		if err := v.Set(fmt.Sprintf("%s%d/password", prefix, i), []byte(prefix)); err != nil {
			return err
		}
	}
	return nil
}

func checkAll(t *testing.T, v *Vault, prefixes []string, n int) {
	t.Helper()
	for _, p := range prefixes {
		for i := range n {
			if got, err := v.Get(fmt.Sprintf("%s%d/password", p, i)); err != nil || string(got) != p {
				t.Fatalf("%s%d: %q, %v", p, i, got, err)
			}
		}
	}
}

func TestTwoVaultsKeepEverySecret(t *testing.T) {
	dir := t.TempDir()
	prefixes := []string{"a", "b", "c", "d"}
	var wg sync.WaitGroup
	for _, p := range prefixes {
		v, err := OpenVault(dir, testKey()) // a vault each, as separate processes have
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			if err := setMany(v, p, 25); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	v, _ := OpenVault(dir, testKey())
	checkAll(t, v, prefixes, 25)
}

func TestProcessesKeepEverySecret(t *testing.T) {
	dir := t.TempDir()
	var cmds []*exec.Cmd
	for _, p := range []string{"x", "y"} {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "VAULT_CHILD_DIR="+dir, "VAULT_CHILD_PREFIX="+p)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	v, err := OpenVault(dir, testKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := setMany(v, "z", 50); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	checkAll(t, v, []string{"x", "y", "z"}, 50)
}

// openTogether starts n vaults on one directory at once, as tess serve and the CLI might on
// first use, and checks each can read what every other one saved.
func openTogether(t *testing.T, dir string, n int) {
	t.Helper()
	vaults := make([]*Vault, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			key, err := MasterKey(dir)
			if err != nil {
				t.Error(err)
				return
			}
			if vaults[i], err = OpenVault(dir, key); err != nil {
				t.Error(err)
				return
			}
			if err := vaults[i].Set(fmt.Sprintf("p%d/password", i), []byte("pw")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	for _, v := range vaults {
		for i := range n {
			if got, err := v.Get(fmt.Sprintf("p%d/password", i)); err != nil || string(got) != "pw" {
				t.Fatalf("secret %d: %q, %v", i, got, err)
			}
		}
	}
}

func TestFirstStartWithPassphrase(t *testing.T) {
	keyring.MockInitWithError(fmt.Errorf("no keychain"))
	t.Setenv(EnvKeyFile, "")
	t.Setenv(EnvPassphrase, "correct horse")
	for range 4 {
		openTogether(t, t.TempDir(), 4)
	}
}

func TestFirstStartWithKeychain(t *testing.T) {
	t.Setenv(EnvKeyFile, "")
	t.Setenv(EnvPassphrase, "")
	for range 10 {
		keyring.MockInit() // an empty keychain each time
		openTogether(t, t.TempDir(), 6)
	}
}

// After creating the key, the stored one is what is used, even if another process, perhaps on
// another config directory, replaced it in between, so no secret is sealed with a lost key.
func TestKeychainKeyIsReadBack(t *testing.T) {
	keyring.MockInit()
	t.Setenv(EnvKeyFile, "")
	t.Setenv(EnvPassphrase, "")
	stored := bytes.Repeat([]byte{3}, KeySize)
	setKeychain = func(service, user, _ string) error {
		return keyring.Set(service, user, hex.EncodeToString(stored)) // another process won
	}
	t.Cleanup(func() { setKeychain = keyring.Set })
	got, err := MasterKey(t.TempDir())
	if err != nil || !bytes.Equal(got, stored) {
		t.Fatalf("%x, %v", got, err)
	}
}
