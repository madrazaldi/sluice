package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/madrazaldi/sluice/internal/rules"
)

func TestRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sluice")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Get(); got.Mode != rules.Include || got.Enabled {
		t.Errorf("unexpected defaults: %+v", got)
	}
	if _, err := s.Update(func(c *Config) error {
		c.Include.Sites = append(c.Include.Sites, "example.com")
		c.Exit = Exit{"CH", "ZRH"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Get(); len(got.Include.Sites) != 1 || got.Exit.City != "ZRH" {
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
		"rule": func(c *Config) error { c.Include.Sites = []string{"not a domain"}; return nil },
		"mode": func(c *Config) error { c.Mode = "x"; return nil },
		"port": func(c *Config) error { c.ProxyPort = 0; return nil },
	} {
		if _, err := s.Update(fn); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if got := s.Get(); len(got.Include.Sites) != 0 || got.Mode != rules.Include {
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
