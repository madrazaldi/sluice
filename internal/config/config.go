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
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Config is the persisted state.
type Config struct {
	Enabled bool `json:"enabled"`

	// The active profile. Its name is "" until the user has named it.
	Profile
	// Profiles are the others.
	Profiles []Profile `json:"profiles,omitempty"`

	Settings
}

// Profile is a complete set of rules.
type Profile struct {
	Name string     `json:"profile,omitempty"`
	Mode rules.Mode `json:"mode"`
	// Each mode keeps its own list, so switching modes never inverts a list.
	Include rules.List `json:"include"`
	Exclude rules.List `json:"exclude"`
}

// DefaultProfile is what the first profile is called while it has no name.
const DefaultProfile = "Default"

// Title returns the profile's name.
func (p *Profile) Title() string {
	if p.Name == "" {
		return DefaultProfile
	}
	return p.Name
}

// Settings are the options that do not belong to a profile.
type Settings struct {
	// ManageSystemProxy lets sluice point the OS proxy settings at its PAC file.
	ManageSystemProxy bool `json:"manage_system_proxy"`
	ProxyPort         int  `json:"proxy_port"` // used from the next start

	// DNSServers are asked about sites that go around the exit node, instead of
	// the network's own: IP addresses, or "tls://" and one for DNS over TLS.
	DNSServers []string `json:"dns_servers,omitempty"`
	// DNSFallback asks the system's resolver, and so the exit node, if the DNS
	// servers of the network do not answer.
	DNSFallback bool `json:"dns_fallback"`

	// History keeps the latest connections, in memory only.
	History bool `json:"history"`
	// CheckUpdates asks GitHub for new releases once a day.
	CheckUpdates bool `json:"check_updates"`
	// UseHelper lets the root helper, if installed, catch the traffic of apps
	// that ignore the proxy settings.
	UseHelper bool `json:"use_helper"`

	// TrustedOnly leaves everything to the exit node on networks that are not
	// marked as trusted.
	TrustedOnly bool      `json:"trusted_only"`
	Networks    []Network `json:"networks,omitempty"`

	// Welcomed is set once the user has dismissed the introduction.
	Welcomed bool `json:"welcomed"`
}

// Network is what the user decided about a network they used.
type Network struct {
	// ID is derived from the router, because anyone can copy the name of a
	// Wi-Fi network.
	ID      string `json:"id"`
	Name    string `json:"name"`
	Trusted bool   `json:"trusted,omitempty"`
	Profile string `json:"profile,omitempty"` // activated on joining the network
}

// Default returns the settings of a fresh install, which change nothing until
// the user lists something: everything uses the exit node.
func Default() Config {
	return Config{
		Enabled: true,
		Profile: Profile{Mode: rules.Exclude, Include: rules.List{}, Exclude: rules.List{}},
		Settings: Settings{
			ManageSystemProxy: true,
			ProxyPort:         19840,
			DNSFallback:       true,
			History:           true,
			CheckUpdates:      true,
			UseHelper:         true,
		},
	}
}

// List returns the rule list of the given mode.
func (p *Profile) List(m rules.Mode) *rules.List {
	if m == rules.Exclude {
		return &p.Exclude
	}
	return &p.Include
}

func (p Profile) clone() Profile {
	// Append to non-nil slices so that empty lists marshal as [].
	p.Include = append(rules.List{}, p.Include...)
	p.Exclude = append(rules.List{}, p.Exclude...)
	return p
}

// Network returns the entry for id, or nil.
func (s *Settings) Network(id string) *Network {
	if i := slices.IndexFunc(s.Networks, func(n Network) bool { return n.ID == id }); i >= 0 {
		return &s.Networks[i]
	}
	return nil
}

// ProfileNames returns the names of all profiles, sorted.
func (c *Config) ProfileNames() []string {
	out := []string{c.Title()}
	for i := range c.Profiles {
		out = append(out, c.Profiles[i].Title())
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return out
}

func (c *Config) profile(name string) int {
	return slices.IndexFunc(c.Profiles, func(p Profile) bool { return p.Title() == name })
}

// Use activates a profile.
func (c *Config) Use(name string) error {
	if name == c.Title() {
		return nil
	}
	i := c.profile(name)
	if i < 0 {
		return fmt.Errorf("there is no profile %q", name)
	}
	c.Profile, c.Profiles[i] = c.Profiles[i], c.Profile
	return nil
}

func checkProfileName(name string) error {
	if name == "" || name != strings.TrimSpace(name) || len(name) > 60 || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%q is not a valid profile name", name)
	}
	return nil
}

// AddProfile copies the active profile under a new name and activates it.
func (c *Config) AddProfile(name string) error {
	if err := checkProfileName(name); err != nil {
		return err
	}
	if name == c.Title() || c.profile(name) >= 0 {
		return fmt.Errorf("there already is a profile %q", name)
	}
	p := c.Profile.clone()
	p.Name = name
	c.Profile, c.Profiles = p, append(c.Profiles, c.Profile)
	return nil
}

// RenameProfile gives the active profile another name.
func (c *Config) RenameProfile(name string) error {
	if err := checkProfileName(name); err != nil {
		return err
	}
	old := c.Title()
	if name != old && c.profile(name) >= 0 {
		return fmt.Errorf("there already is a profile %q", name)
	}
	c.Name = name
	for i := range c.Networks {
		if c.Networks[i].Profile == old {
			c.Networks[i].Profile = name
		}
	}
	return nil
}

// RemoveProfile deletes a profile that is not active.
func (c *Config) RemoveProfile(name string) error {
	i := c.profile(name)
	if name == c.Title() {
		return errors.New("the active profile cannot be removed; switch to another one first")
	}
	if i < 0 {
		return fmt.Errorf("there is no profile %q", name)
	}
	c.Profiles = slices.Delete(c.Profiles, i, i+1)
	for i := range c.Networks {
		if c.Networks[i].Profile == name {
			c.Networks[i].Profile = ""
		}
	}
	return nil
}

func (c *Config) clone() Config {
	d := *c
	d.Profile = c.Profile.clone()
	d.Profiles = nil
	for _, p := range c.Profiles {
		d.Profiles = append(d.Profiles, p.clone())
	}
	d.DNSServers = slices.Clone(c.DNSServers)
	d.Networks = slices.Clone(c.Networks)
	return d
}

// Clone returns a copy that shares nothing with c.
func (c *Config) Clone() Config { return c.clone() }

func (c *Config) validate() error {
	seen := map[string]bool{}
	for _, p := range append([]Profile{c.Profile}, c.Profiles...) {
		if seen[p.Title()] {
			return fmt.Errorf("two profiles are called %q", p.Title())
		}
		seen[p.Title()] = true
		for _, m := range []rules.Mode{rules.Include, rules.Exclude} {
			if _, err := rules.Compile(m, *p.List(m)); err != nil {
				return fmt.Errorf("%s list: %w", m, err)
			}
		}
		if !p.Mode.Valid() {
			return fmt.Errorf("unknown mode %q", p.Mode)
		}
	}
	for _, n := range c.Networks {
		if n.ID == "" || (n.Profile != "" && !seen[n.Profile]) {
			return fmt.Errorf("network %q: unknown profile or no id", n.Name)
		}
	}
	if c.ProxyPort < 1 || c.ProxyPort > 65535 {
		return fmt.Errorf("invalid proxy_port %d", c.ProxyPort)
	}
	for _, a := range c.DNSServers {
		if ip, err := netip.ParseAddr(strings.TrimPrefix(a, "tls://")); err != nil || ip.IsLoopback() || ip.IsUnspecified() || tailscale.Contains(ip) {
			return fmt.Errorf("%q is not a DNS server; use an IP address, or tls:// and one", a)
		}
	}
	return nil
}

// tailscale's own resolver cannot be asked around the exit node.
var tailscale = netip.MustParsePrefix("100.64.0.0/10")

// normalize rewrites the rules of a valid config to their canonical form, which
// may differ from what an earlier version or the user wrote to the file.
func (c *Config) normalize() {
	each := func(p *Profile) {
		for _, l := range []*rules.List{&p.Include, &p.Exclude} {
			if n, err := l.Normalize(); err == nil {
				*l = n
			}
		}
	}
	each(&c.Profile)
	for i := range c.Profiles {
		each(&c.Profiles[i])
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
	next.normalize()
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
