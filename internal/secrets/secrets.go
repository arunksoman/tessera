// Package secrets stores credentials. A master key lives in the OS keychain, or comes
// from a key file or passphrase on headless hosts, and encrypts each secret with AES-256-GCM.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arunksoman/tessera/internal/redact"
	"github.com/arunksoman/tessera/internal/statefile"
	"github.com/zalando/go-keyring"
	"golang.org/x/crypto/argon2"
)

const (
	KeySize = 32

	EnvKeyFile    = "TESSERA_MASTER_KEY_FILE"
	EnvPassphrase = "TESSERA_PASSPHRASE"

	vaultFile       = "secrets.json"
	saltFile        = "secrets.salt"
	keyringService  = "tessera"
	keyringAccount  = "master-key"
	redactedDisplay = redact.Hidden
)

// Secret holds a sensitive value. Every way of printing it gives "[redacted]".
type Secret struct{ value []byte }

func New(v []byte) Secret { return Secret{value: v} }

// Reveal returns the value. Call it only at the point of use.
func (s Secret) Reveal() []byte { return s.value }

func (Secret) String() string               { return redactedDisplay }
func (Secret) GoString() string             { return redactedDisplay }
func (Secret) LogValue() slog.Value         { return slog.StringValue(redactedDisplay) }
func (Secret) MarshalJSON() ([]byte, error) { return json.Marshal(redactedDisplay) }
func (Secret) MarshalText() ([]byte, error) { return []byte(redactedDisplay), nil }
func (Secret) Format(f fmt.State, _ rune)   { f.Write([]byte(redactedDisplay)) }

// MasterKey returns the key from, in order: the key file, the passphrase, the OS keychain.
// The first keychain use creates a random key.
func MasterKey(dir string) ([]byte, error) {
	if path := os.Getenv(EnvKeyFile); path != "" {
		key, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", EnvKeyFile, err)
		}
		if len(key) != KeySize {
			return nil, fmt.Errorf("%s must hold exactly %d bytes, found %d", EnvKeyFile, KeySize, len(key))
		}
		return key, nil
	}
	if pass := os.Getenv(EnvPassphrase); pass != "" {
		salt, err := loadSalt(dir)
		if err != nil {
			return nil, err
		}
		return argon2.IDKey([]byte(pass), salt, 3, 64*1024, 4, KeySize), nil
	}
	return keychainKey(dir)
}

// setKeychain is keyring.Set, replaced in tests.
var setKeychain = keyring.Set

// keychainKey creates the key on first use under the vault's lock, so two processes on one
// config directory started together, such as tess serve and the CLI, cannot each create one.
// It then uses the key read back from the keychain, never its own copy, so even a process on
// another directory that wrote in between cannot leave secrets sealed with a lost key.
func keychainKey(dir string) ([]byte, error) {
	key, err := readKeychainKey()
	if !errors.Is(err, keyring.ErrNotFound) {
		return key, err
	}
	unlock, err := statefile.Lock(filepath.Join(dir, vaultFile))
	if err != nil {
		return nil, err
	}
	defer unlock()
	if key, err := readKeychainKey(); !errors.Is(err, keyring.ErrNotFound) {
		return key, err
	}
	key = make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := setKeychain(keyringService, keyringAccount, hex.EncodeToString(key)); err != nil {
		return nil, noKeychain(err)
	}
	return readKeychainKey()
}

// readKeychainKey returns keyring.ErrNotFound unwrapped when there is no key yet.
func readKeychainKey() ([]byte, error) {
	stored, err := keyring.Get(keyringService, keyringAccount)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, noKeychain(err)
	}
	key, err := hex.DecodeString(stored)
	if err != nil || len(key) != KeySize {
		return nil, errors.New("the master key in the OS keychain is corrupt")
	}
	return key, nil
}

func noKeychain(err error) error {
	return fmt.Errorf("OS keychain unavailable (%w). Set %s to a %d-byte key file, or %s to a passphrase",
		err, EnvKeyFile, KeySize, EnvPassphrase)
}

// loadSalt creates the salt on first use under the vault's lock, so that two processes started
// together cannot each write one, and returns what is on disk, never its own copy.
func loadSalt(dir string) ([]byte, error) {
	path := filepath.Join(dir, saltFile)
	unlock, err := statefile.Lock(filepath.Join(dir, vaultFile))
	if err != nil {
		return nil, err
	}
	defer unlock()
	salt, err := os.ReadFile(path)
	if err == nil {
		return salt, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	salt = make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if err := statefile.Write(path, salt); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// Vault is an encrypted name-to-secret file. Every read and change holds a lock that other
// tess processes respect, so two processes never lose each other's secrets.
type Vault struct {
	path string
	aead cipher.AEAD
}

func OpenVault(dir string, key []byte) (*Vault, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("master key must be %d bytes", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{path: filepath.Join(dir, vaultFile), aead: aead}, nil
}

// locked runs f on the vault's contents under the lock. A reader takes it too, because on
// Windows a reader holding the file open makes a writer's rename fail.
func (v *Vault) locked(f func(map[string]string) error) error {
	unlock, err := statefile.Lock(v.path)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := v.load()
	if err != nil {
		return err
	}
	return f(m)
}

func (v *Vault) load() (map[string]string, error) {
	raw, err := os.ReadFile(v.path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	return m, json.Unmarshal(raw, &m)
}

func (v *Vault) save(m map[string]string) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return statefile.Write(v.path, raw)
}

// Get returns nil if the secret is not set.
func (v *Vault) Get(name string) ([]byte, error) {
	var enc string
	var ok bool
	if err := v.locked(func(m map[string]string) error {
		enc, ok = m[name]
		return nil
	}); err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	blob, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(blob) < v.aead.NonceSize() {
		return nil, fmt.Errorf("secret %q is corrupt", name)
	}
	nonce, sealed := blob[:v.aead.NonceSize()], blob[v.aead.NonceSize():]
	// The name is authenticated, so a blob moved to another name fails to open.
	plain, err := v.aead.Open(nil, nonce, sealed, []byte(name))
	if err != nil {
		return nil, fmt.Errorf("secret %q cannot be decrypted: wrong master key or a changed file", name)
	}
	return plain, nil
}

func (v *Vault) Set(name string, value []byte) error {
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	sealed := base64.StdEncoding.EncodeToString(v.aead.Seal(nonce, nonce, value, []byte(name)))
	return v.locked(func(m map[string]string) error {
		m[name] = sealed
		return v.save(m)
	})
}

func (v *Vault) Delete(name string) error {
	return v.locked(func(m map[string]string) error {
		delete(m, name)
		return v.save(m)
	})
}

// Names returns the sorted names of the secrets that start with prefix, such as all of a profile's.
func (v *Vault) Names(prefix string) ([]string, error) {
	var out []string
	err := v.locked(func(m map[string]string) error {
		for name := range m {
			if strings.HasPrefix(name, prefix) {
				out = append(out, name)
			}
		}
		return nil
	})
	slices.Sort(out)
	return out, err
}

// DeletePrefix removes every secret whose name starts with prefix, such as all of a profile's.
func (v *Vault) DeletePrefix(prefix string) error {
	return v.locked(func(m map[string]string) error {
		for name := range m {
			if strings.HasPrefix(name, prefix) {
				delete(m, name)
			}
		}
		return v.save(m)
	})
}
