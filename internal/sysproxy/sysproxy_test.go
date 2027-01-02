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

const (
	marker = "/pac/secret/"
	prefix = "http://127.0.0.1:1" + marker
)

func newFake(t *testing.T) (*Manager, *fake) {
	f := &fake{s: map[string]settings{"a": {"url": ""}, "b": {"url": "http://corp/pac"}}}
	return &Manager{marker: marker, path: filepath.Join(t.TempDir(), "backup"), b: f}, f
}

func TestEngageRestore(t *testing.T) {
	m, f := newFake(t)
	for _, u := range []string{prefix + "1", prefix + "2"} { // a rule change must not overwrite the backup
		if _, err := m.Engage(u); err != nil {
			t.Fatal(err)
		}
		if f.s["a"]["url"] != u || f.s["b"]["url"] != u {
			t.Fatalf("not applied: %v", f.s)
		}
	}
	// A new process, after a crash.
	m = &Manager{marker: marker, path: m.path, b: f}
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
	report, err := m.Engage(prefix + "1")
	if err != nil {
		t.Errorf("one working target is enough: %v", err)
	}
	failed := map[string]bool{}
	for _, x := range report {
		failed[x.Name] = x.Error != ""
	}
	if len(report) != 2 || len(failed) != 2 || !failed["a"] || failed["b"] {
		t.Errorf("report: %+v", report)
	}
	f.fail["b"] = true
	f.s["b"] = settings{"url": ""}
	if _, err := m.Engage(prefix + "1"); err == nil {
		t.Error("want error when nothing could be set")
	}
}

// The port is part of the URL and may change after a crash.
func TestRecognizesOtherPort(t *testing.T) {
	m, f := newFake(t)
	m.Engage(prefix + "1")
	m = &Manager{marker: marker, path: m.path, b: f}
	if _, err := m.Engage("http://127.0.0.1:2" + marker + "1"); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(); err != nil || f.s["b"]["url"] != "http://corp/pac" {
		t.Errorf("not restored: %v, %v", f.s, err)
	}
}

func TestKeepsBackupOfMissingTarget(t *testing.T) {
	m, f := newFake(t)
	m.Engage(prefix + "1")
	hidden := f.s["b"]
	delete(f.s, "b")
	if err := m.Restore(); err != nil {
		t.Fatal(err)
	}
	if left, err := m.Left(); err != nil || len(left) != 1 || left[0] != "b" {
		t.Errorf("left: %v, %v", left, err)
	}
	f.s["b"] = hidden
	if err := m.Restore(); err != nil || f.s["b"]["url"] != "http://corp/pac" {
		t.Errorf("not restored once available: %v, %v", f.s, err)
	}
	if _, err := os.Stat(m.path); !os.IsNotExist(err) {
		t.Error("backup not removed")
	}
}

// halfway fails after the first of two steps, like macOS when it has set, and
// thereby enabled, a URL that should be inactive.
type halfway struct {
	*fake
	broken bool
}

func (h *halfway) restore(t string, s settings) error {
	if h.broken && s["saved"] != "" {
		h.s[t] = settings{"url": s["saved"], "saved": s["saved"], "enabled": "Yes"}
		return errors.New("interrupted")
	}
	return h.fake.restore(t, s)
}

func TestInterruptedRestore(t *testing.T) {
	original := settings{"url": "", "saved": "http://corp/pac", "enabled": "No"}
	for name, between := range map[string]func(*Manager){
		"retry":        func(*Manager) {},
		"engage again": func(m *Manager) { m.Engage(prefix + "2") },
	} {
		h := &halfway{&fake{s: map[string]settings{"a": maps.Clone(original)}}, true}
		m := &Manager{marker: marker, path: filepath.Join(t.TempDir(), "backup"), b: h}
		m.Engage(prefix + "1")
		if m.Restore() == nil {
			t.Fatalf("%s: want an error", name)
		}
		h.broken = false
		m = &Manager{marker: marker, path: m.path, b: h}
		between(m)
		if err := m.Restore(); err != nil || h.s["a"]["enabled"] != "No" || h.s["a"]["url"] != "" {
			t.Errorf("%s: got %v, %v; want %v", name, h.s["a"], err, original)
		}
	}
}

// stored fails after the first of two steps, like GNOME and KDE when our URL is
// stored, but not active yet.
type stored struct {
	*fake
	broken bool
}

func (h *stored) apply(t, url string) error {
	if h.broken {
		h.s[t]["script"] = url
		return errors.New("interrupted")
	}
	h.s[t] = settings{"url": url, "script": url, "type": "2"}
	return nil
}

func TestInterruptedEngage(t *testing.T) {
	original := settings{"url": "", "script": "http://corp/pac", "type": "0"}
	for name, between := range map[string]func(*Manager){
		"restore": func(*Manager) {},
		"retry":   func(m *Manager) { m.Engage(prefix + "2") },
	} {
		for _, fixed := range []bool{false, true} {
			h := &stored{&fake{s: map[string]settings{"a": maps.Clone(original)}}, true}
			m := &Manager{marker: marker, path: filepath.Join(t.TempDir(), "backup"), b: h}
			if _, err := m.Engage(prefix + "1"); err == nil {
				t.Fatal("want an error")
			}
			h.broken = !fixed
			between(m)
			if err := m.Restore(); err != nil || h.s["a"]["script"] != "http://corp/pac" || h.s["a"]["type"] != "0" {
				t.Errorf("%s (fixed: %v): got %v, %v; want %v", name, fixed, h.s["a"], err, original)
			}
		}
	}
}

// TestLive changes the real settings of the current session and puts them back.
// Run it only in a throwaway environment.
func TestLive(t *testing.T) {
	if os.Getenv("SLUICE_TEST_LIVE_SYSPROXY") == "" {
		t.Skip("set SLUICE_TEST_LIVE_SYSPROXY=1 to run")
	}
	m := New(filepath.Join(t.TempDir(), "backup"), marker)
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
	if _, err := m.Engage(prefix + "x.pac"); err != nil {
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
