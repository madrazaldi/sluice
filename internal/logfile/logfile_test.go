package logfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotation(t *testing.T) {
	p := filepath.Join(t.TempDir(), Name)
	l, err := Open(p, 100)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 39) + "\n"
	for range 3 {
		l.Write([]byte(line))
	}
	l.Close()
	if l, err = Open(p, 100); err != nil { // appends
		t.Fatal(err)
	}
	l.Write([]byte("last\n"))
	l.Close()
	now, _ := os.ReadFile(p)
	old, _ := os.ReadFile(p + ".old")
	if string(now) != line+"last\n" || string(old) != line+line {
		t.Errorf("now %q, old %q", now, old)
	}
}
