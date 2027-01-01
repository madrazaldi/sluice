package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/madrazaldi/sluice/internal/rules"
)

func TestRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sluice")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Get(); got.Mode != rules.Exclude || !got.Enabled {
		t.Errorf("unexpected defaults: %+v", got)
	}
	if _, err := s.Update(func(c *Config) error {
		c.Include = append(c.Include, rules.Rule{Site: "example.com"})
		c.Mode = rules.Include
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Get(); len(got.Include) != 1 || got.Mode != rules.Include {
		t.Errorf("not persisted: %+v", got)
	}
	if s.Token("ui") != again.Token("ui") || s.Token("ui") == s.Token("pac") {
		t.Error("tokens must be stable across restarts and differ by purpose")
	}
	for _, f := range []string{"config.json", "local.key"} {
		if st, err := os.Stat(s.Path(f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, err %v; want 0600", f, st.Mode(), err)
		}
	}
}

func TestInvalidUpdateIsRejected(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, fn := range map[string]func(*Config) error{
		"rule": func(c *Config) error { c.Include = rules.List{{Site: "not a domain"}}; return nil },
		"mode": func(c *Config) error { c.Mode = "x"; return nil },
		"port": func(c *Config) error { c.ProxyPort = 0; return nil },
	} {
		if _, err := s.Update(fn); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if got := s.Get(); len(got.Include) != 0 || got.Mode != rules.Exclude {
		t.Errorf("rejected update was installed: %+v", got)
	}
}

func TestCorruptConfigIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte("{oops"), 0o600)
	if _, err := Open(dir); err == nil {
		t.Fatal("want error")
	}
	if b, _ := os.ReadFile(path); string(b) != "{oops" {
		t.Error("file changed")
	}
}

func TestOpenNormalizesRules(t *testing.T) {
	dir := t.TempDir()
	saved := `{"mode":"exclude","exclude":{"sites":["www.example.com","example.com","=www.example.org"]}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.Get().Exclude, (rules.List{{Site: "example.com"}, {Site: "=www.example.org"}}); !slices.Equal(got, want) {
		t.Errorf("sites = %q, want %q", got, want)
	}
	if got := s.Get(); !got.DNSFallback || !got.History || got.ProxyPort != 19840 {
		t.Errorf("new settings have no defaults: %+v", got.Settings)
	}
}

func TestProfiles(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	do := func(fn func(c *Config) error) {
		t.Helper()
		if _, err := s.Update(fn); err != nil {
			t.Fatal(err)
		}
	}
	do(func(c *Config) error { c.Exclude = rules.List{{Site: "home.com"}}; return c.AddProfile("Travel") })
	do(func(c *Config) error {
		c.Exclude = nil
		c.Networks = []Network{{ID: "x", Name: "Cafe", Profile: "Travel"}}
		return c.RenameProfile("Away")
	})
	do(func(c *Config) error { return c.Use(DefaultProfile) })
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	if c.Title() != DefaultProfile || len(c.Exclude) != 1 || len(c.Profiles) != 1 || c.Networks[0].Profile != "Away" {
		t.Errorf("after switching back: %+v", c)
	}
	if got := c.ProfileNames(); !slices.Equal(got, []string{"Away", "Default"}) {
		t.Errorf("names: %q", got)
	}
	for name, fn := range map[string]func(*Config) error{
		"duplicate":     func(c *Config) error { return c.AddProfile("Away") },
		"unknown":       func(c *Config) error { return c.Use("x") },
		"remove active": func(c *Config) error { return c.RemoveProfile(DefaultProfile) },
		"bad name":      func(c *Config) error { return c.AddProfile(" ") },
		"dns":           func(c *Config) error { c.DNSServers = []string{"dns.example"}; return nil },
	} {
		if _, err := s.Update(fn); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	do(func(c *Config) error { return c.RemoveProfile("Away") })
	if c := s.Get(); len(c.Profiles) != 0 || c.Networks[0].Profile != "" {
		t.Errorf("after removing: %+v", c)
	}
}
