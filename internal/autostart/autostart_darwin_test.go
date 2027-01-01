package autostart

import (
	"os"
	"os/exec"
	"testing"
)

func TestAgentIsValid(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Enable("/Applications/a & b.app/sluice"); err != nil || !Enabled() {
		t.Fatal(err)
	}
	if out, err := exec.Command("plutil", "-lint", files()[0]).CombinedOutput(); err != nil {
		b, _ := os.ReadFile(files()[0])
		t.Errorf("%s\n%s", out, b)
	}
	if err := Disable(); err != nil || Enabled() {
		t.Error("still enabled")
	}
}
