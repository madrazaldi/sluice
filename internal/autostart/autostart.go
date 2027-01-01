// Package autostart starts sluice when the user logs in, and again after a
// crash, where the system can do that.
package autostart

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Enabled reports whether sluice is set up to start at login.
func Enabled() bool {
	for _, f := range files() {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

// Enable starts the program exe at every login from now on.
func Enable(exe string) error {
	if !filepath.IsAbs(exe) {
		return errors.New("need the absolute path of the program")
	}
	return enable(exe)
}

// Disable undoes Enable.
func Disable() error {
	before()
	var errs []error
	for _, f := range files() {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func write(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}
