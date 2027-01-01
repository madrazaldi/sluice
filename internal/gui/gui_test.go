package gui

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tailnet"

	shirei "go.hasen.dev/shirei"
)

type fakeBackend struct{}

func (fakeBackend) State(context.Context, uint64) (ipc.State, error) {
	return ipc.State{}, errors.New("unused")
}
func (fakeBackend) Do(ipc.Command) (ipc.State, error)      { return ipc.State{}, errors.New("unused") }
func (fakeBackend) Apps(context.Context) ([]string, error) { return nil, errors.New("unused") }

func sample() ipc.State {
	return ipc.State{
		Rev: 1, Enabled: true, Mode: rules.Include,
		Include: rules.List{
			Sites: []string{"example.com", "*.example.org", "=www.example.net", "203.0.113.0/24"},
			Apps:  []string{"/Applications/Firefox.app", "/usr/lib/chromium/chromium", "transmission-gtk"},
		},
		Tailscale: tailnet.Status{
			Phase: tailnet.Active, Exit: "ch-zrh-wg-001", Country: "Switzerland", City: "Zurich",
		},
		SystemProxy: ipc.SystemProxy{Managed: true, Active: true},
		ProxyAddr:   "127.0.0.1:19840",
	}
}

// TestRender draws the window headlessly in its main states. Set
// SLUICE_GUI_PNG to a directory to keep the images.
func TestRender(t *testing.T) {
	dir := os.Getenv("SLUICE_GUI_PNG")
	if dir == "" {
		dir = t.TempDir()
	}
	start := time.Now()
	if !shirei.WaitForSystemFontScan() {
		t.Log("system fonts are still loading; text may be missing")
	}
	t.Logf("font scan took %v", time.Since(start))
	idle := sample()
	idle.Mode = rules.Exclude
	idle.SystemProxy.Active = false
	idle.Tailscale = tailnet.Status{Phase: tailnet.NoExit}
	offers := idle
	offers.Tailscale.OffersExit = true
	missing := idle
	missing.Tailscale = tailnet.Status{Phase: tailnet.Unavailable, Error: "x"}
	problem := sample()
	problem.Mode = rules.Exclude
	problem.Problem = "strict reverse path filtering blocks direct connections; run: sudo sysctl net.ipv4.conf.wlan0.rp_filter=2"
	for name, c := range map[string]struct {
		s    ipc.State
		dark bool
		w    int
		mod  func(*view)
	}{
		"active":      {s: sample()},
		"active-dark": {s: sample(), dark: true},
		"idle":        {s: idle},
		"offers":      {s: offers, w: 480},
		"missing":     {s: missing, dark: true},
		"problem":     {s: problem},
		"switching":   {s: sample(), mod: func(v *view) { v.switching, v.mode = true, rules.Exclude }},
		"error": {s: sample(), mod: func(v *view) {
			v.site, v.siteErr = "not a domain", `"not a domain" is not a valid domain`
		}},
	} {
		v := &view{be: fakeBackend{}, dark: func() bool { return c.dark }, apps: []string{"/usr/bin/foo"}}
		v.set(c.s)
		if c.mod != nil {
			c.mod(v)
		}
		path := filepath.Join(dir, name+".png")
		if err := shirei.RenderToPNG(path, cmp.Or(c.w, width), height, v.frame); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st, err := os.Stat(path); err != nil || st.Size() < 10_000 {
			t.Errorf("%s: suspiciously empty image (%v)", name, err)
		}
	}
}
