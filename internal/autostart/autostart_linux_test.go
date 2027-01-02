package autostart

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestEnableDisable(t *testing.T) {
	old := systemctl
	defer func() { systemctl = old }()
	for _, works := range []bool{true, false} {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		var calls []string
		systemctl = func(args ...string) error {
			calls = append(calls, strings.Join(args, " "))
			if !works {
				return errors.New("no systemd")
			}
			return nil
		}
		if Enabled() {
			t.Fatal("enabled on a fresh system")
		}
		if err := Enable("/opt/my apps/sluice"); err != nil || !Enabled() {
			t.Fatalf("enable: %v", err)
		}
		b, _ := os.ReadFile(files()[map[bool]int{true: 0, false: 1}[works]])
		if !strings.Contains(string(b), `"/opt/my apps/sluice"`) {
			t.Errorf("systemd %v: %s", works, b)
		}
		if works && !strings.Contains(strings.Join(calls, ","), "enable sluice.service") {
			t.Errorf("calls: %q", calls)
		}
		if err := Disable(); err != nil || Enabled() {
			t.Errorf("disable: %v", err)
		}
	}
	if Enable("sluice") == nil {
		t.Error("accepted a relative path")
	}
}

func TestUnitIsValid(t *testing.T) {
	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		t.Skip("needs systemd-analyze")
	}
	p := t.TempDir() + "/" + unitName
	os.WriteFile(p, []byte(unit("/bin/true")), 0o644)
	if out, err := exec.Command("systemd-analyze", "--user", "verify", p).CombinedOutput(); err != nil || strings.Contains(string(out), unitName) {
		t.Errorf("%v: %s", err, out)
	}
}

func TestEntryEscapes(t *testing.T) {
	if got, want := entry(`/o p\a$b"c%d`), `Exec="/o p\\\\a\\$b\\"c%%d"`+"\n"; !strings.Contains(got, want) {
		t.Errorf("%s; want %s", got, want)
	}
}
