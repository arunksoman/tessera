// Package store keeps config and profiles in TOML, and history and audit in SQLite.
package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/arunksoman/tessera/internal/statefile"
	_ "modernc.org/sqlite"
)

const (
	configFile = "config.toml"
	stateFile  = "state.db"
)

// Dir returns TESSERA_CONFIG_DIR, or the platform config directory.
func Dir() (string, error) {
	if d := os.Getenv("TESSERA_CONFIG_DIR"); d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "tessera"), nil
}

// Profile is a saved connection. Secrets live in the vault, never here.
type Profile struct {
	Name string `toml:"-"`
	Tile string `toml:"tile"`
	Env  string `toml:"env,omitempty"` // "production" raises confirmations
	// Color is the web app's marker for this connection, a palette name such as "green".
	// It is only a reminder chosen by the user; safety rules read Env, never Color.
	Color    string `toml:"color,omitempty"`
	ReadOnly bool   `toml:"read_only,omitempty"`
	// NoHistory stops recording statements for this profile. Audit still records writes.
	NoHistory bool              `toml:"no_history,omitempty"`
	Values    map[string]string `toml:"values,omitempty"`
}

type config struct {
	Settings
	Plugins  PluginSettings     `toml:"plugins,omitempty"`
	Profiles map[string]Profile `toml:"profiles"`
}

// PluginSettings control where third-party plugins come from and whom to trust.
type PluginSettings struct {
	// TrustedKeys maps a publisher name to a base64 Ed25519 public key. A signed plugin
	// installs only if one of these keys signed it.
	TrustedKeys map[string]string `toml:"trusted_keys,omitempty"`
	// Sources maps a plugin name to where it comes from, such as "github:owner/repo",
	// an https URL of a plugin descriptor, or a local path.
	Sources map[string]string `toml:"sources,omitempty"`
	// Indexes are https URLs of JSON indexes that map plugin names to sources, tried in order
	// for names not in Sources.
	Indexes []string `toml:"indexes,omitempty"`
	// AllowInServer loads plugins in tess serve, which refuses them by default.
	AllowInServer bool `toml:"allow_in_server,omitempty"`
}

// PluginSettings returns the plugin configuration.
func (s *Store) PluginSettings() (PluginSettings, error) {
	c, err := s.loadConfig()
	return c.Plugins, err
}

func (s *Store) SavePluginSettings(v PluginSettings) error {
	return s.updateConfig(func(c *config) error {
		c.Plugins = v
		return nil
	})
}

// Settings are app-wide preferences.
type Settings struct {
	Theme       string `toml:"theme,omitempty"`        // light, dark, or empty to follow the system
	HistoryKeep int    `toml:"history_keep,omitempty"` // newest entries kept, 0 for the default
}

// DefaultHistoryKeep applies when no retention setting is saved.
const DefaultHistoryKeep = 10000

// Settings returns the saved preferences with defaults filled in.
func (s *Store) Settings() (Settings, error) {
	c, err := s.loadConfig()
	if err != nil {
		return Settings{}, err
	}
	if c.HistoryKeep == 0 {
		c.HistoryKeep = DefaultHistoryKeep
	}
	return c.Settings, nil
}

func (s *Store) SaveSettings(v Settings) error {
	return s.updateConfig(func(c *config) error {
		c.Settings = v
		return nil
	})
}

type Store struct {
	dir string
	db  *sql.DB
}

// lockWrites takes the lock on state.db that every tess process holds while it writes there.
// SQLite's own busy wait retries by sleeping, so under load a writer can lose every retry to
// another process and fail; the file lock makes writers wait their turn instead.
func (s *Store) lockWrites() (unlock func() error, err error) {
	return statefile.Lock(filepath.Join(s.dir, stateFile))
}

var migrations = []string{
	`CREATE TABLE history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		at INTEGER NOT NULL,
		profile TEXT NOT NULL,
		statement TEXT NOT NULL,
		elapsed_ms INTEGER NOT NULL,
		rows INTEGER NOT NULL,
		error TEXT NOT NULL
	);
	CREATE INDEX history_profile ON history (profile, id);
	CREATE TABLE audit (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		at INTEGER NOT NULL,
		actor TEXT NOT NULL,
		profile TEXT NOT NULL,
		statement TEXT NOT NULL,
		rows INTEGER NOT NULL,
		error TEXT NOT NULL,
		prev TEXT NOT NULL,
		hash TEXT NOT NULL
	);`,
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, stateFile)
	// Every transaction takes the write lock when it begins: a deferred one that reads and then
	// writes, as AddAudit does, fails at once when another writer got there in between.
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=busy_timeout(10000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	// One connection: writers in this process queue for it in turn; see lockWrites for others.
	db.SetMaxOpenConns(1)
	s := &Store{dir: dir, db: db}
	if err := s.setUp(path); err != nil {
		db.Close()
		return nil, err
	}
	// shortcut: on Windows this is a no-op and privacy relies on the user profile's ACLs.
	os.Chmod(path, 0o600)
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Dir returns the directory holding this store's files.
func (s *Store) Dir() string { return s.dir }

// setUp switches the file to WAL and migrates it, under a lock other tess processes respect.
// SQLite answers a concurrent switch to WAL with "database is locked" at once, without waiting
// for the busy timeout, so two processes started together would otherwise fail.
func (s *Store) setUp(path string) error {
	unlock, err := statefile.Lock(path)
	if err != nil {
		return err
	}
	defer unlock()
	// The mode is kept in the file, so later connections need not set it.
	if _, err := s.db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		return err
	}
	return s.migrate()
}

// migrate reads the version inside each write transaction, so that even without the lock, a
// process that migrated first is not migrated over again.
func (s *Store) migrate() error {
	for {
		done, err := s.migrateOne()
		if done || err != nil {
			return err
		}
	}
}

func (s *Store) migrateOne() (done bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return false, err
	}
	if version >= len(migrations) {
		return true, nil
	}
	if _, err := tx.Exec(migrations[version]); err != nil {
		return false, fmt.Errorf("migration %d: %w", version+1, err)
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version+1)); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// loadConfig reads config.toml under the lock, because on Windows a reader holding the file
// open makes a writer's rename fail.
func (s *Store) loadConfig() (config, error) {
	unlock, err := statefile.Lock(s.configPath())
	if err != nil {
		return config{}, err
	}
	defer unlock()
	c, _, err := s.readConfig()
	return c, err
}

func (s *Store) configPath() string { return filepath.Join(s.dir, configFile) }

// readConfig also returns the keys this version does not know.
func (s *Store) readConfig() (config, []string, error) {
	c := config{Profiles: map[string]Profile{}}
	raw, err := os.ReadFile(s.configPath())
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil, nil
	}
	if err != nil {
		return c, nil, err
	}
	md, err := toml.Decode(string(raw), &c)
	if err != nil {
		return c, nil, fmt.Errorf("%s: %w", configFile, err)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]Profile{}
	}
	var unknown []string
	for _, k := range md.Undecoded() {
		unknown = append(unknown, k.String())
	}
	return c, unknown, nil
}

// updateConfig reads config.toml, changes it, and writes it back while holding a lock that
// other tess processes respect, so two processes never lose each other's changes. Each change
// reads the file again, so edits made by hand while tess runs are kept.
func (s *Store) updateConfig(change func(*config) error) error {
	unlock, err := statefile.Lock(s.configPath())
	if err != nil {
		return err
	}
	defer unlock()
	c, unknown, err := s.readConfig()
	if err != nil {
		return err
	}
	// Writing the file again would drop keys this version cannot decode.
	if len(unknown) > 0 {
		return fmt.Errorf("%s has settings this version of tess does not know (%s), which saving would drop: remove them, or use the tess that wrote them",
			configFile, strings.Join(unknown, ", "))
	}
	if err := change(&c); err != nil {
		return err
	}
	var b strings.Builder
	if err := toml.NewEncoder(&b).Encode(c); err != nil {
		return err
	}
	return statefile.Write(s.configPath(), []byte(b.String()))
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// secretKey matches names of credentials. Plain "key" is not one: sslkey and tlskey are paths to key files.
var secretKey = regexp.MustCompile(`(?i)pass|pwd|secret|token|api[_-]?key|credential`)

// ErrProfileExists refuses a new or renamed profile whose name another profile has.
var ErrProfileExists = errors.New("a connection with this name already exists")

// SaveOptions say which profile a save changes.
type SaveOptions struct {
	// From names the profile being edited: empty for a new one. A different name renames it,
	// in the same write.
	From string
	// Replace lets a new or renamed profile take the name of another, which it replaces.
	Replace bool
}

// SaveProfile saves p. A profile of the same name is replaced only when it is the one being
// edited or Replace is set, so no front-end can overwrite another connection by accident.
// Secrets are the caller's to move or remove; see engine.Engine.SaveProfile.
func (s *Store) SaveProfile(p Profile, opt SaveOptions) error {
	if !validName.MatchString(p.Name) || strings.Contains(p.Name, "..") {
		return fmt.Errorf("invalid profile name %q: use letters, digits, '_', '.', and '-'", p.Name)
	}
	for k := range p.Values {
		if secretKey.MatchString(k) {
			return fmt.Errorf("%q looks like a secret and cannot be stored in %s", k, configFile)
		}
	}
	return s.updateConfig(func(c *config) error {
		if opt.From != "" {
			if _, ok := c.Profiles[opt.From]; !ok {
				return fmt.Errorf("no profile named %q", opt.From)
			}
		}
		if _, taken := c.Profiles[p.Name]; taken && opt.From != p.Name && !opt.Replace {
			return fmt.Errorf("%w: %q", ErrProfileExists, p.Name)
		}
		if opt.From != "" {
			delete(c.Profiles, opt.From)
		}
		c.Profiles[p.Name] = p
		return nil
	})
}

func (s *Store) Profile(name string) (Profile, error) {
	c, err := s.loadConfig()
	if err != nil {
		return Profile{}, err
	}
	p, ok := c.Profiles[name]
	if !ok {
		return Profile{}, fmt.Errorf("no profile named %q", name)
	}
	p.Name = name
	return p, nil
}

// Profiles returns all profiles sorted by name.
func (s *Store) Profiles() ([]Profile, error) {
	c, err := s.loadConfig()
	if err != nil {
		return nil, err
	}
	out := make([]Profile, 0, len(c.Profiles))
	for name, p := range c.Profiles {
		p.Name = name
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Profile) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (s *Store) DeleteProfile(name string) error {
	return s.updateConfig(func(c *config) error {
		if _, ok := c.Profiles[name]; !ok {
			return fmt.Errorf("no profile named %q", name)
		}
		delete(c.Profiles, name)
		return nil
	})
}

type HistoryEntry struct {
	At        time.Time
	Profile   string
	Statement string // already redacted by the caller
	ElapsedMS int64
	Rows      int64
	Error     string
}

func (s *Store) AddHistory(e HistoryEntry) error {
	unlock, err := s.lockWrites()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = s.db.Exec(`INSERT INTO history (at, profile, statement, elapsed_ms, rows, error) VALUES (?, ?, ?, ?, ?, ?)`,
		time.Now().UnixMilli(), e.Profile, e.Statement, e.ElapsedMS, e.Rows, e.Error)
	return err
}

// History returns a profile's newest entries first.
func (s *Store) History(profile string, limit int) ([]HistoryEntry, error) {
	rows, err := s.db.Query(`SELECT at, profile, statement, elapsed_ms, rows, error FROM history
		WHERE profile = ? ORDER BY id DESC LIMIT ?`, profile, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryEntry
	for rows.Next() {
		var e HistoryEntry
		var at int64
		if err := rows.Scan(&at, &e.Profile, &e.Statement, &e.ElapsedMS, &e.Rows, &e.Error); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneHistory keeps only the newest keep entries across all profiles.
func (s *Store) PruneHistory(keep int) error {
	unlock, err := s.lockWrites()
	if err != nil {
		return err
	}
	defer unlock()
	_, err = s.db.Exec(`DELETE FROM history WHERE id NOT IN (SELECT id FROM history ORDER BY id DESC LIMIT ?)`, keep)
	return err
}

type AuditEntry struct {
	Actor     string
	Profile   string
	Statement string // already redacted by the caller
	Rows      int64
	Error     string
}

func auditHash(prev string, at int64, e AuditEntry) string {
	h := sha256.New()
	// Lengths keep fields from running together, so moved text cannot give the same hash.
	fmt.Fprintf(h, "%s|%d|%d:%s|%d:%s|%d:%s|%d|%d:%s", prev, at,
		len(e.Actor), e.Actor, len(e.Profile), e.Profile, len(e.Statement), e.Statement, e.Rows, len(e.Error), e.Error)
	return hex.EncodeToString(h.Sum(nil))
}

// AddAudit appends to a hash chain. The chain shows tampering; it cannot prevent it against
// someone with file access, so forward to syslog when that matters.
func (s *Store) AddAudit(e AuditEntry) error {
	unlock, err := s.lockWrites()
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prev string
	err = tx.QueryRow(`SELECT hash FROM audit ORDER BY id DESC LIMIT 1`).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	at := time.Now().UnixMilli()
	if _, err := tx.Exec(`INSERT INTO audit (at, actor, profile, statement, rows, error, prev, hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		at, e.Actor, e.Profile, e.Statement, e.Rows, e.Error, prev, auditHash(prev, at, e)); err != nil {
		return err
	}
	return tx.Commit()
}

// VerifyAudit walks the chain and returns the number of valid entries.
func (s *Store) VerifyAudit() (int, error) {
	rows, err := s.db.Query(`SELECT at, actor, profile, statement, rows, error, prev, hash FROM audit ORDER BY id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	want := ""
	for rows.Next() {
		var at int64
		var e AuditEntry
		var prev, hash string
		if err := rows.Scan(&at, &e.Actor, &e.Profile, &e.Statement, &e.Rows, &e.Error, &prev, &hash); err != nil {
			return n, err
		}
		n++
		if n == 1 && clearMarker(e, prev) {
			want = prev // a cleared log restarts the chain from the hash its marker names
		}
		if prev != want || hash != auditHash(prev, at, e) {
			return n, fmt.Errorf("audit log broken at entry %d", n)
		}
		want = hash
	}
	return n, rows.Err()
}

// clearedPrefix starts the statement of the entry that ClearAudit leaves. Its profile is
// empty, which no profile name can be.
const clearedPrefix = "-- audit log cleared:"

func clearMarker(e AuditEntry, prev string) bool {
	return e.Profile == "" && strings.HasPrefix(e.Statement, clearedPrefix) && prev != "" && strings.HasSuffix(e.Statement, " "+prev)
}

// ClearAudit deletes the audit log, for example to remove text that older versions failed to
// redact, and returns how many entries went. The new chain starts with an entry naming who
// cleared it, how many entries went, and the hash of the last, so verify reports the gap.
func (s *Store) ClearAudit(actor string) (int64, error) {
	unlock, err := s.lockWrites()
	if err != nil {
		return 0, err
	}
	defer unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var prev string
	if err := tx.QueryRow(`SELECT hash FROM audit ORDER BY id DESC LIMIT 1`).Scan(&prev); errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM audit`)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	e := AuditEntry{Actor: actor, Rows: n,
		Statement: fmt.Sprintf("%s %d entries removed, the last with hash %s", clearedPrefix, n, prev)}
	at := time.Now().UnixMilli()
	if _, err := tx.Exec(`INSERT INTO audit (at, actor, profile, statement, rows, error, prev, hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		at, e.Actor, e.Profile, e.Statement, e.Rows, e.Error, prev, auditHash(prev, at, e)); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// AuditCleared describes when and by whom the audit log was last cleared, or is empty.
func (s *Store) AuditCleared() (string, error) {
	var at, n int64
	var e AuditEntry
	var prev string
	err := s.db.QueryRow(`SELECT at, actor, profile, statement, rows, prev FROM audit ORDER BY id LIMIT 1`).
		Scan(&at, &e.Actor, &e.Profile, &e.Statement, &n, &prev)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !clearMarker(e, prev) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("cleared by %s at %s, %d entries removed", e.Actor, time.UnixMilli(at).Format(time.DateTime), n), nil
}

// ClearHistory deletes a profile's history, or all of it when profile is empty, and returns
// how many entries went.
func (s *Store) ClearHistory(profile string) (int64, error) {
	unlock, err := s.lockWrites()
	if err != nil {
		return 0, err
	}
	defer unlock()
	res, err := s.db.Exec(`DELETE FROM history WHERE ? = '' OR profile = ?`, profile, profile)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
