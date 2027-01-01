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
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/madrazaldi/sluice/internal/config"
)

// settings is a backend-specific snapshot. The key "url" always holds the
// active PAC URL, or "" if none is active.
type settings map[string]string

const (
	// savedURL is the key of a PAC URL that is configured, active or not. Only
	// backends that cannot restore an inactive one without briefly activating
	// it use this key.
	savedURL = "saved"
	// restoring is set in a backup once its restoration has begun.
	restoring = "restoring"
	// engaging is set in a backup before our URL is written. It stays, because
	// it only matters while the URL is stored but not active.
	engaging = "engaging"
)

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
	marker string // identifies PAC URLs as ours
	path   string // backup file
	b      backend

	mu sync.Mutex
}

// New returns a Manager that keeps its backup at path and considers every PAC
// URL that contains marker its own. The marker must stay the same between runs,
// also if the port changes, to recognize what a crashed process left behind.
func New(path, marker string) *Manager {
	return &Manager{marker: marker, path: path, b: platformBackend()}
}

func (m *Manager) owns(s settings) bool { return strings.Contains(s["url"], m.marker) }

// interrupted reports whether cur is what Engage, or a restoration of backup,
// leaves behind if it fails halfway, rather than a change made by someone else.
func (m *Manager) interrupted(cur, backup settings) bool {
	if backup[restoring] == "" && backup[engaging] == "" {
		return false
	}
	if backup[restoring] != "" && backup[savedURL] != "" && cur["url"] == backup[savedURL] {
		return true // active, but not switched off again
	}
	// Everything is back, except that our URL is still stored somewhere.
	left := false
	for k, v := range cur {
		if strings.Contains(v, m.marker) {
			left = true
		} else if v != backup[k] {
			return false
		}
	}
	return left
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

// Target is a place with its own proxy settings, like a network service, and why
// they could not be changed, if so.
type Target struct {
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
}

// Engage makes url the system's PAC file on every target that does not use it
// yet. It succeeds if at least one target uses it afterwards; the others are
// reported in the result.
func (m *Manager) Engage(url string) ([]Target, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	backup, err := m.load()
	if err != nil {
		return nil, err
	}
	targets, err := m.b.targets()
	if err != nil {
		return nil, err
	}
	ok := false
	var errs []error
	var report []Target
	failed := func(t string, err error) {
		errs = append(errs, err)
		report = append(report, Target{t, err.Error()})
	}
	for _, t := range targets {
		cur, err := m.b.read(t)
		if err != nil {
			failed(t, err)
			continue
		}
		if cur["url"] == url {
			ok = true
			report = append(report, Target{Name: t})
			continue
		}
		if !m.owns(cur) {
			if m.interrupted(cur, backup[t]) {
				delete(backup[t], restoring)
			} else {
				backup[t] = cur
			}
			backup[t][engaging] = "yes"
			if err := m.save(backup); err != nil {
				return nil, err
			}
		}
		if err := m.b.apply(t, url); err != nil {
			failed(t, err)
			continue
		}
		ok = true
		report = append(report, Target{Name: t})
	}
	if ok {
		return report, nil
	}
	if len(targets) == 0 {
		return nil, errors.New("no supported system proxy settings found")
	}
	return report, errors.Join(errs...)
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
		if m.owns(cur) || m.interrupted(cur, backup[t]) {
			if b := backup[t]; b != nil && b[restoring] == "" {
				b[restoring] = "yes"
				if err := m.save(backup); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			if err := m.b.restore(t, backup[t]); err != nil { // nil: turn off
				errs = append(errs, err)
				continue
			}
		}
		delete(backup, t)
	}
	// What is left failed, or belongs to a target that is not available now,
	// such as a disabled network service.
	return errors.Join(append(errs, m.save(backup))...)
}

// Left returns the targets that still wait for Restore, because they were not
// available.
func (m *Manager) Left() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.load()
	return slices.Sorted(maps.Keys(b)), err
}

// Supported returns the names of the settings that can be changed here.
func Supported() []string {
	t, _ := platformBackend().targets()
	return t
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
