// Package config stores the user's settings as a JSON file.
package config

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Config is the persisted state.
type Config struct {
	Enabled bool       `json:"enabled"`
	Mode    rules.Mode `json:"mode"`
	// Each mode keeps its own list, so switching modes never inverts a list.
	Include rules.List `json:"include"`
	Exclude rules.List `json:"exclude"`

	// ManageSystemProxy lets sluice point the OS proxy settings at its PAC file.
	ManageSystemProxy bool `json:"manage_system_proxy"`
	ProxyPort         int  `json:"proxy_port"`
}

// Default returns the settings of a fresh install, which change nothing until
// the user lists something: everything uses the exit node.
func Default() Config {
	return Config{
		Enabled:           true,
		Mode:              rules.Exclude,
		Include:           rules.List{Sites: []string{}, Apps: []string{}},
		Exclude:           rules.List{Sites: []string{}, Apps: []string{}},
		ManageSystemProxy: true,
		ProxyPort:         19840,
	}
}

// List returns the rule list of the given mode.
func (c *Config) List(m rules.Mode) *rules.List {
	if m == rules.Exclude {
		return &c.Exclude
	}
	return &c.Include
}

func (c *Config) clone() Config {
	d := *c
	for _, l := range []*rules.List{&d.Include, &d.Exclude} {
		// Append to non-nil slices so that empty lists marshal as [].
		l.Sites = append([]string{}, l.Sites...)
		l.Apps = append([]string{}, l.Apps...)
	}
	return d
}

func (c *Config) validate() error {
	for _, m := range []rules.Mode{rules.Include, rules.Exclude} {
		if _, err := rules.Compile(m, *c.List(m)); err != nil {
			return fmt.Errorf("%s list: %w", m, err)
		}
	}
	if !c.Mode.Valid() {
		return fmt.Errorf("unknown mode %q", c.Mode)
	}
	if c.ProxyPort < 1 || c.ProxyPort > 65535 {
		return fmt.Errorf("invalid proxy_port %d", c.ProxyPort)
	}
	return nil
}

// normalize rewrites the rules of a valid config to their canonical form, which
// may differ from what an earlier version or the user wrote to the file.
func (c *Config) normalize() {
	each := func(list []string, f func(string) (string, error)) []string {
		out := []string{}
		for _, r := range list {
			if n, err := f(r); err == nil && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
		return out
	}
	for _, l := range []*rules.List{&c.Include, &c.Exclude} {
		l.Sites = each(l.Sites, rules.NormalizeSite)
		l.Apps = each(l.Apps, rules.NormalizeApp)
	}
}

// Store guards the config and its directory.
type Store struct {
	dir string
	key []byte

	mu  sync.Mutex
	cfg Config
}

// DefaultDir is ~/.config/sluice on Linux and ~/Library/Application
// Support/sluice on macOS. SLUICE_DIR overrides it.
func DefaultDir() (string, error) {
	if d := os.Getenv("SLUICE_DIR"); d != "" {
		return filepath.Abs(d)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "sluice"), nil
}

// Open loads the config in dir, creating the directory if needed.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, cfg: Default()}
	if err := s.loadKey(); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.Path("config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", s.Path("config.json"), err)
	}
	if err := s.cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", s.Path("config.json"), err)
	}
	s.cfg.normalize()
	return s, nil
}

func (s *Store) loadKey() error {
	path := s.Path("local.key")
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		s.key = b
		return nil
	}
	s.key = make([]byte, 32)
	rand.Read(s.key)
	return WriteFile(path, s.key)
}

// Path returns the path of a file in the config directory dir.
func Path(dir, name string) string { return filepath.Join(dir, name) }

// Path returns the path of a file in the store's directory.
func (s *Store) Path(name string) string { return Path(s.dir, name) }

// Token derives a stable, unguessable token for the given purpose. Only
// processes that can read the config directory can compute it.
func (s *Store) Token(purpose string) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(purpose))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// Get returns a copy of the current config.
func (s *Store) Get() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.clone()
}

// Update applies fn to a copy, then validates, persists and installs it. On any
// error the previous config stays in effect.
func (s *Store) Update(fn func(*Config) error) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg.clone()
	if err := fn(&next); err != nil {
		return s.cfg.clone(), err
	}
	if err := next.validate(); err != nil {
		return s.cfg.clone(), err
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return s.cfg.clone(), err
	}
	if err := WriteFile(s.Path("config.json"), append(b, '\n')); err != nil {
		return s.cfg.clone(), err
	}
	s.cfg = next
	return next.clone(), nil
}

// WriteFile atomically replaces path with a file only the user can read.
func WriteFile(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
