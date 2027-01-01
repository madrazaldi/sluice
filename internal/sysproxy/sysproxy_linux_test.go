package sysproxy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Whichever write fails while restoring, a retry must finish it, unless the user
// has chosen another mode in the meantime.
func TestGNOMEInterruptedRestore(t *testing.T) {
	old := run
	defer func() { run = old }()
	for _, mode := range []string{"'manual'", "'auto'", "'none'"} {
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
			want := mode
			if mode == "'none'" && broken == "autoconfig-url" {
				want = "'manual'" // chosen by the user
				values["mode"] = want
			}
			if err := m.Restore(); err != nil {
				t.Error(err)
			}
			if values["mode"] != want || (want == mode && values["autoconfig-url"] != "'http://corp/pac'") {
				t.Errorf("%s, %s failed: left %v", mode, broken, values)
			}
			if _, err := os.Stat(m.path); !os.IsNotExist(err) {
				t.Errorf("%s, %s: backup not removed", mode, broken)
			}
		}
	}
}
