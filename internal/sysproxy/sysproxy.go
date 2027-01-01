// Package sysproxy points the operating system's proxy settings at sluice's PAC
// file and puts the previous settings back afterwards.
//
// The previous settings are written to disk before anything is changed, so that
// they can be restored after a crash.
package sysproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/madrazaldi/sluice/internal/config"
)

// settings is a backend-specific snapshot. The key "url" always holds the
// active PAC URL, or "" if none is active.
type settings map[string]string

// backend reads and writes one kind of proxy settings. A target is a place that
// has its own: a network service on macOS, a desktop on Linux.
type backend interface {
	targets() ([]string, error)
	read(target string) (settings, error)
	apply(target, url string) error
	restore(target string, s settings) error
}

// Manager applies and restores settings. It is safe for concurrent use.
type Manager struct {
	prefix string // identifies PAC URLs as ours
	path   string // backup file
	b      backend

	mu sync.Mutex
}

// New returns a Manager that keeps its backup at path and considers every PAC
// URL starting with prefix its own.
func New(path, prefix string) *Manager {
	return &Manager{prefix: prefix, path: path, b: platformBackend()}
}

func (m *Manager) load() (map[string]settings, error) {
	b, err := os.ReadFile(m.path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]settings{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]settings{}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", m.path, err)
	}
	return out, nil
}

func (m *Manager) save(b map[string]settings) error {
	if len(b) == 0 {
		err := os.Remove(m.path)
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return err
	}
	j, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFile(m.path, j)
}

// Engage makes url the system's PAC file on every target that does not use it
// yet. It succeeds if at least one target uses it afterwards.
func (m *Manager) Engage(url string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	backup, err := m.load()
	if err != nil {
		return err
	}
	targets, err := m.b.targets()
	if err != nil {
		return err
	}
	ok := false
	var errs []error
	for _, t := range targets {
		cur, err := m.b.read(t)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if cur["url"] == url {
			ok = true
			continue
		}
		if !strings.HasPrefix(cur["url"], m.prefix) {
			backup[t] = cur
			if err := m.save(backup); err != nil {
				return err
			}
		}
		if err := m.b.apply(t, url); err != nil {
			errs = append(errs, err)
			continue
		}
		ok = true
	}
	if ok {
		return nil
	}
	if len(targets) == 0 {
		return errors.New("no supported system proxy settings found")
	}
	return errors.Join(errs...)
}

// Restore puts back the settings saved by Engage, in this process or an earlier
// one. Targets that someone else changed in the meantime are left alone.
func (m *Manager) Restore() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	backup, err := m.load()
	if err != nil {
		return err
	}
	targets, err := m.b.targets()
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range targets {
		cur, err := m.b.read(t)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if strings.HasPrefix(cur["url"], m.prefix) {
			if err := m.b.restore(t, backup[t]); err != nil { // nil: turn off
				errs = append(errs, err)
				continue
			}
		}
		delete(backup, t)
	}
	if len(errs) > 0 {
		errs = append(errs, m.save(backup))
		return errors.Join(errs...)
	}
	return m.save(nil)
}

// run executes a command; tests replace it.
var run = func(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("%s: %w: %s", name, err, s)
	}
	return s, nil
}
