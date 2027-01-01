package gui

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tunnel"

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
		Exit: config.Exit{Country: "CH", City: "ZRH"},
		Locations: []tunnel.Location{
			{Code: "SE", Name: "Sweden", Cities: []tunnel.City{{Code: "STO", Name: "Stockholm"}}},
			{Code: "CH", Name: "Switzerland", Cities: []tunnel.City{{Code: "ZRH", Name: "Zurich"}}},
		},
		Tunnel: tunnel.Status{
			Phase: tunnel.Connected, Server: "ch-zrh-wg-001", Country: "Switzerland", City: "Zurich", ExitIP: "203.0.113.9",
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
	login := sample()
	login.Enabled, login.Include = false, rules.List{}
	login.Exit, login.Locations = config.Exit{}, nil
	login.SystemProxy.Active = false
	login.Tunnel = tunnel.Status{Phase: tunnel.NeedsLogin, AuthURL: "https://login.tailscale.com/a/example"}
	noMullvad := login
	noMullvad.Mode = rules.Exclude
	noMullvad.Tunnel = tunnel.Status{Phase: tunnel.NoMullvad, Node: "sluice-example"}
	for name, c := range map[string]struct {
		s    ipc.State
		dark bool
		w    int
		mod  func(*view)
	}{
		"connected":      {s: sample()},
		"connected-dark": {s: sample(), dark: true},
		"login":          {s: login},
		"narrow":         {s: noMullvad, w: 480},
		"no-mullvad":     {s: noMullvad, dark: true},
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
