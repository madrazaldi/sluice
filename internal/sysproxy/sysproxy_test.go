package sysproxy

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

type fake struct {
	s    map[string]settings
	fail map[string]bool
}

func (f *fake) targets() (t []string, _ error) {
	for k := range f.s {
		t = append(t, k)
	}
	return t, nil
}
func (f *fake) read(t string) (settings, error) { return maps.Clone(f.s[t]), nil }
func (f *fake) apply(t, url string) error {
	if f.fail[t] {
		return errors.New("denied")
	}
	f.s[t] = settings{"url": url}
	return nil
}
func (f *fake) restore(t string, s settings) error {
	if s == nil {
		s = settings{"url": ""}
	}
	f.s[t] = maps.Clone(s)
	return nil
}

const prefix = "http://127.0.0.1:1/pac/"

func newFake(t *testing.T) (*Manager, *fake) {
	f := &fake{s: map[string]settings{"a": {"url": ""}, "b": {"url": "http://corp/pac"}}}
	return &Manager{prefix: prefix, path: filepath.Join(t.TempDir(), "backup"), b: f}, f
}

func TestEngageRestore(t *testing.T) {
	m, f := newFake(t)
	for _, u := range []string{prefix + "1", prefix + "2"} { // a rule change must not overwrite the backup
		if err := m.Engage(u); err != nil {
			t.Fatal(err)
		}
		if f.s["a"]["url"] != u || f.s["b"]["url"] != u {
			t.Fatalf("not applied: %v", f.s)
		}
	}
	// A new process, after a crash.
	m = &Manager{prefix: prefix, path: m.path, b: f}
	if err := m.Restore(); err != nil {
		t.Fatal(err)
	}
	if f.s["a"]["url"] != "" || f.s["b"]["url"] != "http://corp/pac" {
		t.Errorf("not restored: %v", f.s)
	}
	if _, err := os.Stat(m.path); !os.IsNotExist(err) {
		t.Error("backup not removed")
	}
}

func TestRestoreKeepsForeignChanges(t *testing.T) {
	m, f := newFake(t)
	m.Engage(prefix + "1")
	f.s["a"] = settings{"url": "http://other/pac"}
	if err := m.Restore(); err != nil {
		t.Fatal(err)
	}
	if f.s["a"]["url"] != "http://other/pac" {
		t.Errorf("overwrote a foreign change: %v", f.s)
	}
}

func TestPartialFailure(t *testing.T) {
	m, f := newFake(t)
	f.fail = map[string]bool{"a": true}
	if err := m.Engage(prefix + "1"); err != nil {
		t.Errorf("one working target is enough: %v", err)
	}
	f.fail["b"] = true
	f.s["b"] = settings{"url": ""}
	if err := m.Engage(prefix + "1"); err == nil {
		t.Error("want error when nothing could be set")
	}
}

// TestLive changes the real settings of the current session and puts them back.
// Run it only in a throwaway environment.
func TestLive(t *testing.T) {
	if os.Getenv("SLUICE_TEST_LIVE_SYSPROXY") == "" {
		t.Skip("set SLUICE_TEST_LIVE_SYSPROXY=1 to run")
	}
	m := New(filepath.Join(t.TempDir(), "backup"), prefix)
	targets, err := m.b.targets()
	if err != nil || len(targets) == 0 {
		t.Fatalf("targets: %v, %v", targets, err)
	}
	before := map[string]settings{}
	for _, x := range targets {
		if before[x], err = m.b.read(x); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Engage(prefix + "x.pac"); err != nil {
		t.Fatal(err)
	}
	for _, x := range targets {
		if s, err := m.b.read(x); err != nil || s["url"] != prefix+"x.pac" {
			t.Errorf("%s after Engage: %v, %v", x, s, err)
		}
	}
	if err := m.Restore(); err != nil {
		t.Fatal(err)
	}
	for _, x := range targets {
		s, err := m.b.read(x)
		if err != nil || s["url"] != before[x]["url"] {
			t.Errorf("%s after Restore: %v, %v; was %v", x, s, err, before[x])
		}
		t.Logf("%s: before %v, after %v", x, before[x], s)
	}
}
