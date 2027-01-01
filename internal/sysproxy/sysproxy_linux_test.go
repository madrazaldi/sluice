package sysproxy

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Whichever write fails while restoring, a retry must end with the original mode.
func TestGNOMEInterruptedRestore(t *testing.T) {
	old := run
	defer func() { run = old }()
	for _, mode := range []string{"'manual'", "'auto'"} {
		for _, broken := range []string{"mode", "autoconfig-url"} {
			values := map[string]string{"mode": mode, "autoconfig-url": "'http://corp/pac'"}
			fail := ""
			run = func(name string, args ...string) (string, error) {
				if name != "gsettings" {
					return "", errors.New("not installed")
				}
				key := args[2]
				if args[0] == "get" {
					return values[key], nil
				}
				if key == fail {
					return "", errors.New("failed")
				}
				values[key] = args[3]
				return "", nil
			}
			t.Setenv("XDG_CURRENT_DESKTOP", "GNOME")
			m := New(filepath.Join(t.TempDir(), "backup"), marker)
			if err := m.Engage(prefix + "1"); err != nil {
				t.Fatal(err)
			}
			fail = broken
			if m.Restore() == nil {
				t.Errorf("%s, %s: want an error", mode, broken)
			}
			fail = ""
			if err := m.Restore(); err != nil {
				t.Error(err)
			}
			active := values["mode"] == "'auto'" && strings.Contains(values["autoconfig-url"], marker)
			if values["mode"] != mode || active {
				t.Errorf("%s, %s failed: left %v", mode, broken, values)
			}
		}
	}
}
