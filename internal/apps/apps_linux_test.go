package apps

import (
	"slices"
	"testing"
)

func TestParseDesktop(t *testing.T) {
	entry := "[Desktop Entry]\nType=Application\nName=Shell\nName[de]=Muschel\nExec=sh -c \"echo \\\"a b\\\"\" %U\nIcon=shell\n[Desktop Action x]\nName=Other\nExec=false\n"
	a, ok := parseDesktop("org.x.Shell", entry)
	if !ok || a.Name != "Shell" || a.Rule == "" || !slices.Equal(a.Exec, []string{"sh", "-c", `echo "a b"`}) {
		t.Errorf("%+v", a)
	}
	if got := splitExec("app --marker %% 100%% %U @@u"); !slices.Equal(got, []string{"app", "--marker", "%", "100%"}) {
		t.Errorf("percent signs: %q", got)
	}
	for name, want := range map[string]bool{"python3.13": true, "bash": true, "java": true, "firefox": false, "pythonista": false} {
		if runtimes.MatchString(name) != want {
			t.Errorf("runtime %s: want %v", name, want)
		}
	}
	if _, ok := parseDesktop("x", entry+"[Desktop Entry]\nNoDisplay=true\n"); ok {
		t.Error("hidden entry is listed")
	}
	if a, _ := parseDesktop("x", entry+"[Desktop Entry]\nX-Flatpak=org.x.Flat\n"); a.Rule != "org.x.Flat" {
		t.Errorf("flatpak: %+v", a)
	}
}
