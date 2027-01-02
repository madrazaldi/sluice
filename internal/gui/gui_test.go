package gui

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/madrazaldi/sluice/internal/bypass"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/presets"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sysproxy"
	"github.com/madrazaldi/sluice/internal/tailnet"
	"github.com/madrazaldi/sluice/internal/update"

	shirei "go.hasen.dev/shirei"
)

// fakeBackend remembers the commands.
type fakeBackend struct {
	mu   sync.Mutex
	done []ipc.Command
	// state, if set, makes commands succeed and settings change.
	state *ipc.State
}

var errFake = errors.New("unused")

func (*fakeBackend) State(context.Context, uint64) (ipc.State, error) { return ipc.State{}, errFake }
func (f *fakeBackend) Do(c ipc.Command) (ipc.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done = append(f.done, c)
	if f.state != nil {
		f.state.Rev++
		if c.Settings != nil {
			f.state.Settings = *c.Settings
		}
		return *f.state, nil
	}
	return ipc.State{}, errFake
}
func (*fakeBackend) Apps(context.Context) (ipc.Apps, error)          { return ipc.Apps{}, errFake }
func (*fakeBackend) Activity(context.Context) ([]proxy.Entry, error) { return nil, errFake }
func (*fakeBackend) Test(context.Context, string, string, bool) (ipc.Route, error) {
	return ipc.Route{}, errFake
}
func (*fakeBackend) Doctor(context.Context) ([]ipc.Check, error) { return nil, errFake }

func sample() ipc.State {
	s := ipc.State{
		Rev: 1, Version: "1.2.3",
		Config: config.Default(),
		Tailscale: tailnet.Status{
			Phase: tailnet.Active, Exit: "ch-zrh-wg-001", Country: "Switzerland", City: "Zurich",
		},
		Network:     bypass.Network{ID: "a", Name: "Home Wi-Fi"},
		SystemProxy: ipc.SystemProxy{Managed: true, Active: true, Targets: []sysproxy.Target{{Name: "GNOME"}, {Name: "KDE Plasma"}}},
		Helper:      ipc.Helper{Supported: true},
		ProxyAddr:   "127.0.0.1:19840",
		Verified: &ipc.Verification{
			Time: time.Date(2027, 1, 1, 9, 41, 0, 0, time.Local),
			Exit: ipc.Address{IP: "203.0.113.7", Country: "CH"}, Direct: ipc.Address{IP: "198.51.100.23", Country: "ID"},
		},
	}
	s.Welcomed = true
	s.Networks = []config.Network{{ID: "a", Name: "Home Wi-Fi", Trusted: true}, {ID: "b", Name: "Office", Profile: "Work"}}
	s.Profiles = []config.Profile{{Name: "Work", Mode: rules.Include}}
	s.Exclude = rules.List{
		{Site: "example.com"}, {Site: "*.example.org", Note: "video calls are slow otherwise"}, {Site: "=www.example.net", Off: true},
		{Site: "203.0.113.0/24"}, {App: "/Applications/Firefox.app"}, {App: "transmission-gtk"},
		{Site: "bank.example", App: "/usr/lib/chromium/chromium"}, {Site: "mail.example.com", Except: true}, {Site: "old.example.com"},
	}
	p, _ := presets.Find("Spotify")
	s.Exclude = append(s.Exclude, p.Rules()...)
	return s
}

func entries() (out []proxy.Entry) {
	at := time.Date(2027, 1, 1, 9, 41, 0, 0, time.Local)
	for i, e := range []proxy.Entry{
		{Host: "www.example.com", Port: "443", App: "/Applications/Firefox.app", Decision: rules.Decision{Bypass: true, Reason: "site example.com is listed"}, Down: 48_213_551, Up: 91_233, Open: true},
		{Host: "mail.example.com", Port: "993", App: "thunderbird", Decision: rules.Decision{Reason: "site mail.example.com is an exception"}, Down: 9121, Up: 801},
		{Host: "a-very-long-name-that-goes-on-and-on.cdn.region-7.video.example.org", Port: "443", Decision: rules.Decision{Bypass: true, Reason: "site *.example.org is listed"}, Error: "connection refused"},
		{Host: "2001:db8::7", Port: "8443", App: "/usr/bin/curl", Decision: rules.Decision{Reason: "not listed"}, Down: 120},
	} {
		e.ID, e.Time = uint64(i+1), at.Add(-time.Duration(i)*time.Minute)
		out = append(out, e)
	}
	return out
}

// TestRender draws the window headlessly in its main states. Set
// SLUICE_GUI_PNG to a directory to keep the images.
func TestRender(t *testing.T) {
	dir := os.Getenv("SLUICE_GUI_PNG")
	if dir == "" {
		dir = t.TempDir()
	}
	if !shirei.WaitForSystemFontScan() {
		t.Log("system fonts are still loading; text may be missing")
	}
	idle := sample()
	idle.Idle, idle.Exclude, idle.Verified, idle.Welcomed = true, rules.List{}, nil, false
	offers := sample()
	offers.Tailscale = tailnet.Status{Phase: tailnet.NoExit, OffersExit: true}
	missing := offers
	missing.Tailscale = tailnet.Status{Phase: tailnet.Unavailable, Error: "x"}
	problem := sample()
	problem.Problem = "strict reverse path filtering blocks direct connections; run: sudo sysctl net.ipv4.conf.wlan0.rp_filter=2"
	problem.Warnings = []ipc.Warning{{Title: "transmission-gtk seems to ignore the proxy settings", Text: "Its connections still use the exit node. Start it with \"sluice run\", or install the helper, to go around it."}}
	problem.Update = &update.Release{Version: "9.9.9"}
	problem.Verified.Direct = ipc.Address{Error: "no answer"}
	helper := sample()
	helper.Helper = ipc.Helper{Supported: true, Running: true, Active: true}
	for name, c := range map[string]struct {
		s    ipc.State
		dark bool
		w, h int
		mod  func(*view)
	}{
		"overview": {s: sample(), mod: func(v *view) {
			v.target = "https://www.example.com"
			v.route = &ipc.Route{Host: "www.example.com", Decision: rules.Decision{Bypass: true, Reason: "site example.com is listed"}, DNS: "192.0.2.53", Tried: true, Address: "192.0.2.1:443", Millis: 23}
		}},
		"overview-dark": {s: sample(), dark: true},
		"idle":          {s: idle},
		"offers":        {s: offers, w: 640},
		"missing":       {s: missing, dark: true},
		"problem":       {s: problem, h: 900},
		"rules":         {s: sample(), h: 1000, mod: func(v *view) { v.page = ruleList }},
		"rules-dark":    {s: sample(), dark: true, mod: func(v *view) { v.page = ruleList }},
		"rules-empty":   {s: idle, mod: func(v *view) { v.page = ruleList }},
		"rules-edit": {s: sample(), w: 640, mod: func(v *view) {
			v.page = ruleList
			v.editing = &v.s.Exclude[1]
			v.edited = v.s.Exclude[1]
			v.entry, v.entryErr = "not a domain", `"not a domain" is not a valid domain`
		}},
		"rules-paste":   {s: sample(), mod: func(v *view) { v.page, v.pasting, v.pasteErr = ruleList, true, `"x y" is not valid` }},
		"rules-confirm": {s: sample(), mod: func(v *view) { v.page, v.confirmMode = ruleList, true }},
		"activity":      {s: sample(), mod: func(v *view) { v.page, v.entries = activity, entries() }},
		"activity-dark": {s: sample(), dark: true, w: 640, mod: func(v *view) { v.page, v.entries = activity, entries() }},
		"settings": {s: sample(), h: 1900, mod: func(v *view) {
			v.page = settings
			v.checks = []ipc.Check{{Name: "Tailscale", Level: ipc.Good, Detail: "running"}, {Name: "Local network", Level: ipc.Warn, Detail: "cut off by the exit node", Fix: "tailscale set --exit-node-allow-lan-access"}}
		}},
		"settings-small": {s: helper, dark: true, w: 640, h: 1700, mod: func(v *view) { v.page = settings }},
	} {
		v := newView(&fakeBackend{}, func() bool { return c.dark })
		v.set(c.s)
		v.setApps(ipc.Apps{Running: []string{"/usr/bin/foo"}})
		if c.mod != nil {
			c.mod(v)
		}
		path := filepath.Join(dir, name+".png")
		if err := shirei.RenderToPNG(path, cmp.Or(c.w, width), cmp.Or(c.h, height), v.frame); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st, err := os.Stat(path); err != nil || st.Size() < 10_000 {
			t.Errorf("%s: suspiciously empty image (%v)", name, err)
		}
	}
}

// user clicks and types like a person would.
type user struct {
	t  *testing.T
	v  *view
	be *fakeBackend
	at shirei.Vec2
}

func (u *user) frame(action shirei.MouseAction, text string) {
	shirei.GetHost().WindowSize = shirei.Vec2{width, 1600}
	shirei.GetHost().WindowFocused = true
	in, fi := shirei.GetInputState(), shirei.GetFrameInput()
	fi.Motion = shirei.Vec2Sub(u.at, in.MousePoint)
	in.MousePoint, in.MouseButton = u.at, shirei.MousePrimary
	fi.Mouse, fi.Text = action, text
	shirei.RunFrameFn(func() {
		shirei.ModAttrs(shirei.NoAnimate)
		u.v.frame()
	})
}

func (u *user) click(name string) {
	u.t.Helper()
	u.frame(0, "")
	u.frame(0, "")
	n, ok := shirei.QueryContainer(name)
	if !ok {
		u.t.Fatalf("no control %q", name)
	}
	u.at = shirei.Vec2{n.Rect.Origin[0] + n.Rect.Size[0]/2, n.Rect.Origin[1] + n.Rect.Size[1]/2}
	u.frame(0, "")
	u.frame(shirei.MouseClick, "")
	u.frame(shirei.MouseRelease, "")
	u.frame(0, "")
}

// command returns the command that the last action caused.
func (u *user) command() ipc.Command {
	u.t.Helper()
	for range 200 {
		u.be.mu.Lock()
		done := u.be.done
		u.be.done = nil
		u.be.mu.Unlock()
		if len(done) > 1 {
			u.t.Fatalf("more than one command: %+v", done)
		}
		if len(done) == 1 {
			return done[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	u.t.Fatal("no command")
	return ipc.Command{}
}

func TestInteraction(t *testing.T) {
	shirei.InitFontSubsystem()
	shirei.ResetInputSession()
	defer shirei.ResetInputSession()
	be := &fakeBackend{}
	u := &user{t: t, v: newView(be, func() bool { return false }), be: be}
	s := sample()
	s.Update = nil
	u.v.set(s)
	first := s.Exclude[0]

	u.click("enabled")
	if c := u.command(); c.Op != ipc.OpEnable || c.Enabled {
		t.Errorf("switching off: %+v", c)
	}
	u.click("verify")
	if c := u.command(); c.Op != ipc.OpVerify {
		t.Errorf("verifying: %+v", c)
	}

	u.click("nav-rules")
	u.click("entry")
	u.frame(0, "new.example @firefox")
	u.click("add")
	if c := u.command(); c.Op != ipc.OpAdd || len(c.Rules) != 1 || c.Rules[0].Site != "new.example" || c.Rules[0].App != "firefox" {
		t.Errorf("adding: %+v", c)
	}
	u.click("use-" + first.String())
	if c := u.command(); c.Op != ipc.OpEdit || !c.Rules[0].Off || c.Old.Site != first.Site {
		t.Errorf("switching a rule off: %+v", c)
	}
	u.click("remove-" + first.String())
	if c := u.command(); c.Op != ipc.OpRemove || !c.Rules[0].Same(first) {
		t.Errorf("removing: %+v", c)
	}
	u.click("group-spotify")
	if c := u.command(); c.Op != ipc.OpGroup || c.Enabled || c.Name != "Spotify" {
		t.Errorf("switching a group off: %+v", c)
	}
	u.click("edit-" + first.String())
	u.click("edit-except")
	u.click("edit-save")
	if c := u.command(); c.Op != ipc.OpEdit || !c.Rules[0].Except || c.Old.Except {
		t.Errorf("editing: %+v", c)
	}
	// What is being edited must not end up in another profile.
	u.v.editing = &first
	u.v.set(s)
	if u.v.editing == nil {
		t.Error("an unrelated change ended the editing")
	}
	other := s
	other.Config.Profile.Name = "Other"
	u.v.set(other)
	if u.v.editing != nil {
		t.Error("still editing a rule of the previous profile")
	}
	u.v.set(s)

	u.click("nav-settings")
	u.click("trusted-only")
	if c := u.command(); c.Op != ipc.OpConfigure || !c.Settings.TrustedOnly || len(c.Settings.Networks) != 2 {
		t.Errorf("configuring: %+v", c)
	}
	if u.v.s.TrustedOnly {
		t.Error("the shown state changed before the main process confirmed it")
	}

	u.click("nav-activity")
	u.click("inspect")
	if c := u.command(); c.Op != ipc.OpInspect || !c.Enabled {
		t.Errorf("inspecting: %+v", c)
	}
}

func TestQuickChanges(t *testing.T) {
	shirei.InitFontSubsystem()
	shirei.ResetInputSession()
	defer shirei.ResetInputSession()
	s := sample()
	ack := sample()
	be := &fakeBackend{state: &ack}
	u := &user{t: t, v: newView(be, func() bool { return false }), be: be}
	u.v.set(s)
	wait := func(n int) []ipc.Command {
		t.Helper()
		for range 200 {
			u.frame(0, "")
			be.mu.Lock()
			done := slices.Clone(be.done)
			be.mu.Unlock()
			if len(done) >= n && !u.v.changing {
				return done
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("no command")
		return nil
	}

	// The second change must not undo the first.
	on, hist := !s.TrustedOnly, !s.History
	u.v.configure(func(c *config.Settings) { c.TrustedOnly = on })
	u.v.configure(func(c *config.Settings) { c.History = hist })
	wait(2)
	if u.v.s.TrustedOnly != on || u.v.s.History != hist {
		t.Errorf("after two changes: %+v", u.v.s.Settings)
	}
	u.v.set(s) // an old reply
	if u.v.s.TrustedOnly != on {
		t.Error("an old reply replaced a newer state")
	}

	// Removing a group removes, and brings back, all of it, whatever is shown.
	u.click("nav-rules")
	var group rules.List
	for _, r := range s.Exclude {
		if r.Group == "Spotify" {
			group = append(group, r)
		}
	}
	if len(group) < 2 {
		t.Fatal("the sample needs a larger group")
	}
	u.v.search = group[0].String()
	u.click("remove-group-spotify")
	wait(3)
	u.click("undo")
	if done := wait(4); done[3].Op != ipc.OpAdd || len(done[3].Rules) != len(group) {
		t.Errorf("undo: %+v", done[3])
	}
}
