package gui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
)

// fakeBackend remembers the commands.
type fakeBackend struct {
	mu   sync.Mutex
	done []ipc.Command
	// tests are whether each test of a route was to connect.
	tests []bool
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
func (f *fakeBackend) Test(_ context.Context, _, _ string, try bool) (ipc.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tests = append(f.tests, try)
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

// user looks at a window and uses it like a person would. Results of commands
// arrive when it waits, so that the window only ever runs on the test's thread.
type user struct {
	t     *testing.T
	v     *view
	be    *fakeBackend
	w     fyne.Window
	queue chan func()
}

func open(t *testing.T, be *fakeBackend, dark bool, w, h float32) *user {
	t.Helper()
	variant := theme.VariantLight
	if dark {
		variant = theme.VariantDark
	}
	test.NewTempApp(t).Settings().SetTheme(look{force: &variant})
	u := &user{t: t, be: be, w: test.NewTempWindow(t, nil), queue: make(chan func(), 100)}
	if os.Getenv("SLUICE_GUI_PNG") != "" {
		u.w.Canvas().(interface{ SetScale(float32) }).SetScale(2)
	}
	u.v = newView(be, u.w, func(fn func()) { u.queue <- fn })
	u.w.Resize(fyne.NewSize(w, h))
	return u
}

// wait handles results until ok.
func (u *user) wait(what string, ok func() bool) {
	u.t.Helper()
	timeout := time.After(5 * time.Second)
	for !ok() {
		select {
		case fn := <-u.queue:
			fn()
		case <-time.After(5 * time.Millisecond):
		case <-timeout:
			u.t.Fatalf("waited in vain: %s", what)
		}
	}
}

func (u *user) capture(path string) {
	u.t.Helper()
	img := u.w.Canvas().Capture()
	b := img.Bounds()
	if b.Dx() < 100 || flat(img) {
		u.t.Errorf("%s: suspiciously empty image", path)
	}
	f, err := os.Create(path)
	if err != nil {
		u.t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		u.t.Fatal(err)
	}
}

func flat(img image.Image) bool {
	b, colors := img.Bounds(), map[[3]uint32]bool{}
	for y := b.Min.Y; y < b.Max.Y; y += 3 {
		for x := b.Min.X; x < b.Max.X; x += 3 {
			r, g, b, _ := img.At(x, y).RGBA()
			colors[[3]uint32{r, g, b}] = true
		}
	}
	return len(colors) < 20
}

// objects calls fn for everything visible, with its position in the window.
func objects(o fyne.CanvasObject, at fyne.Position, fn func(fyne.CanvasObject, fyne.Position)) {
	if o == nil || !o.Visible() {
		return
	}
	at = at.Add(o.Position())
	fn(o, at)
	var children []fyne.CanvasObject
	switch o := o.(type) {
	case *fyne.Container:
		children = o.Objects
	case fyne.Widget:
		children = test.WidgetRenderer(o).Objects()
	}
	for _, c := range children {
		objects(c, at, fn)
	}
}

func (u *user) top() fyne.CanvasObject {
	if o := u.w.Canvas().Overlays().Top(); o != nil {
		return o
	}
	return u.w.Content()
}

// find returns the control with a name, and where its middle is.
func (u *user) find(name string) (found fyne.CanvasObject, at fyne.Position) {
	objects(u.top(), fyne.Position{}, func(o fyne.CanvasObject, pos fyne.Position) {
		if t, ok := o.(interface{ tag() string }); ok && t.tag() == name {
			found, at = o, pos.AddXY(o.Size().Width/2, o.Size().Height/2)
		}
	})
	return found, at
}

func (u *user) click(name string) {
	u.t.Helper()
	o, at := u.find(name)
	if o == nil {
		u.t.Fatalf("no control %q", name)
	}
	test.TapCanvas(u.w.Canvas(), at)
}

func (u *user) enter(name, text string) {
	u.t.Helper()
	o, _ := u.find(name)
	e, ok := o.(*entry)
	if !ok {
		u.t.Fatalf("no text field %q", name)
	}
	u.w.Canvas().Focus(e)
	e.SetText("")
	test.Type(e, text)
}

// command returns the command that the last action caused.
func (u *user) command() (c ipc.Command) {
	u.t.Helper()
	u.wait("a command", func() bool {
		u.be.mu.Lock()
		defer u.be.mu.Unlock()
		if len(u.be.done) > 1 {
			u.t.Fatalf("more than one command: %+v", u.be.done)
		}
		if len(u.be.done) == 0 {
			return false
		}
		c, u.be.done = u.be.done[0], nil
		return true
	})
	return c
}

// TestRender draws the window without a screen, in its main states. Set
// SLUICE_GUI_PNG to a directory to keep the images.
func TestRender(t *testing.T) {
	dir := os.Getenv("SLUICE_GUI_PNG")
	if dir == "" {
		dir = t.TempDir()
	}
	idle := sample()
	idle.Idle, idle.Exclude, idle.Verified, idle.Welcomed = true, rules.List{}, nil, false
	offers := sample()
	offers.Tailscale = tailnet.Status{Phase: tailnet.NoExit, OffersExit: true}
	manual := sample()
	manual.SystemProxy = ipc.SystemProxy{}
	disconnected := offers
	disconnected.Tailscale = tailnet.Status{Phase: tailnet.Disconnected}
	missing := offers
	missing.Tailscale = tailnet.Status{Phase: tailnet.Unavailable, Error: "x"}
	problem := sample()
	problem.Problem = "strict reverse path filtering blocks direct connections; run: sudo sysctl net.ipv4.conf.wlan0.rp_filter=2"
	problem.Warnings = []ipc.Warning{{Title: "transmission-gtk seems to ignore the proxy settings", Text: "Its connections still use the exit node. Start it with \"sluice run\", or install the helper, to go around it."}}
	problem.Update = &update.Release{Version: "9.9.9"}
	problem.Verified.Direct = ipc.Address{Error: "no answer"}
	proxyError := sample()
	proxyError.SystemProxy.Error = "gsettings: exit status 1: no schemas installed"
	offline := sample()
	offline.Tailscale.Offline = true
	untrusted := sample()
	untrusted.Untrusted = true
	helper := sample()
	helper.Helper = ipc.Helper{Supported: true, Running: true, Active: true}
	include := sample()
	include.Mode, include.Include = rules.Include, rules.List{{Site: "example.com"}}
	v6 := include
	v6.Verified = &ipc.Verification{Exit: ipc.Address{IP: "2001:db8:1234:5678:9abc:def0:1234:5678", Country: "CH"}, Direct: ipc.Address{IP: "2001:db8:ffff:5678:9abc:def0:1234:5678", Country: "ID"}}
	tab := func(name string) func(*user) {
		return func(u *user) { u.click("nav-settings"); u.click("tab-" + name) }
	}
	explained := func(u *user) {
		u.v.overview.site.in.SetText("https://www.example.com")
		u.v.overview.showRoute(&ipc.Route{Host: "www.example.com", Decision: rules.Decision{Bypass: true, Reason: "site example.com is listed"}, Proxied: true, DNS: "192.0.2.53", Tried: true, Address: "192.0.2.1:443", Millis: 23})
		u.v.render()
	}
	rulesPage := func(u *user) { u.click("nav-rules") }
	activityPage := func(u *user) { u.v.activity.entries = entries(); u.click("nav-activity") }
	for name, c := range map[string]struct {
		s    ipc.State
		dark bool
		w, h float32
		do   func(*user)
	}{
		"overview":       {s: sample(), h: 900, do: explained},
		"overview-dark":  {s: sample(), dark: true, h: 900, do: explained},
		"overview-small": {s: v6, w: minWidth, h: minHeight},
		"idle":           {s: idle, h: 900},
		"offers":         {s: offers, w: minWidth},
		"missing":        {s: missing, dark: true},
		"problem":        {s: problem, h: 1100},
		"lost":           {s: sample(), do: func(u *user) { u.v.lost = "sluice is not running"; u.v.err = "it went wrong"; u.v.render() }},
		"proxy-error":    {s: proxyError, w: minWidth, h: minHeight},
		"offline":        {s: offline, dark: true},
		"untrusted":      {s: untrusted, w: minWidth, h: minHeight},
		"rules-include":  {s: include, do: rulesPage},
		"edit-small": {s: sample(), w: minWidth, h: minHeight, do: func(u *user) {
			rulesPage(u)
			u.click("edit-" + u.v.s.Exclude[0].String())
		}},
		"no-apps": {s: sample(), w: minWidth, h: minHeight, do: func(u *user) { rulesPage(u); u.v.apps = ipc.Apps{}; u.v.pickApp("Add an app", false, nil, nil) }},
		"toast": {s: sample(), w: minWidth, h: minHeight, do: func(u *user) {
			u.v.toast("Removed "+entries()[2].Host+entries()[2].Host, func() {})
		}},
		"manual":       {s: manual, w: minWidth, h: minHeight},
		"disconnected": {s: disconnected},
		"rules-error": {s: sample(), w: minWidth, h: minHeight, do: func(u *user) {
			u.v.rules.paste()
			u.enter("paste", strings.Repeat("x", 1500)+"/")
			u.click("paste-add")
		}},
		"rules":      {s: sample(), h: 1000, do: rulesPage},
		"rules-dark": {s: sample(), dark: true, do: rulesPage},
		"rules-small": {s: sample(), w: minWidth, h: minHeight, do: func(u *user) {
			rulesPage(u)
			u.enter("entry", "not a domain")
			u.click("add")
		}},
		"rules-empty": {s: idle, do: rulesPage},
		"rules-edit": {s: sample(), do: func(u *user) {
			rulesPage(u)
			u.click("edit-" + u.v.s.Exclude[1].String())
		}},
		"rules-paste":      {s: sample(), dark: true, do: func(u *user) { rulesPage(u); u.v.rules.paste() }},
		"rules-confirm":    {s: sample(), do: func(u *user) { rulesPage(u); u.click("mode-include") }},
		"rules-service":    {s: sample(), do: func(u *user) { rulesPage(u); u.click("presets") }},
		"activity":         {s: sample(), do: activityPage},
		"activity-small":   {s: sample(), dark: true, w: minWidth, do: activityPage},
		"settings":         {s: sample(), do: tab("general")},
		"networks":         {s: sample(), do: tab("networks")},
		"networks-small":   {s: sample(), dark: true, w: minWidth, do: tab("networks")},
		"profiles":         {s: sample(), do: tab("profiles")},
		"connection":       {s: sample(), h: 1000, do: tab("connection")},
		"connection-small": {s: helper, dark: true, w: minWidth, h: 1100, do: tab("connection")},
		"diagnosis": {s: sample(), do: func(u *user) {
			u.v.settings.checks = []ipc.Check{{Name: "Tailscale", Level: ipc.Good, Detail: "running"}, {Name: "Local network", Level: ipc.Warn, Detail: "cut off by the exit node", Fix: "tailscale set --exit-node-allow-lan-access"}}
			tab("diagnosis")(u)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			u := open(t, &fakeBackend{}, c.dark, cmp.Or(c.w, width), cmp.Or(c.h, height))
			u.v.set(c.s)
			u.v.setApps(ipc.Apps{Running: []string{"/usr/bin/foo"}})
			if c.do != nil {
				c.do(u)
			}
			u.capture(filepath.Join(dir, name+".png"))
		})
	}
}

// TestFits checks that no text runs out of the window or over its neighbor at
// the smallest size.
func TestFits(t *testing.T) {
	u := open(t, &fakeBackend{}, false, minWidth, minHeight)
	u.v.set(sample())
	u.v.activity.entries = entries()
	for _, place := range []string{"nav-overview", "nav-rules", "nav-activity", "nav-settings", "tab-networks", "tab-profiles", "tab-connection", "tab-diagnosis"} {
		u.click(place)
		objects(u.w.Content(), fyne.Position{}, func(o fyne.CanvasObject, at fyne.Position) {
			if s, ok := o.(*text); ok && s.flow == oneLine && s.Size().Width > 0 && s.measure(s.s) > s.Size().Width+1 {
				t.Errorf("%s: %q needs %.0f, but has %.0f", place, s.s, s.measure(s.s), s.Size().Width)
			}
			if c, ok := o.(*canvas.Text); ok && c.Text != "" && at.X+c.MinSize().Width > minWidth {
				t.Errorf("%s: %q runs out of the window", place, c.Text)
			}
			if c, ok := o.(*canvas.Text); ok && c.Text != "" && at.X < railWidth {
				t.Errorf("%s: %q is in the narrow navigation", place, c.Text)
			}
		})
	}
}

func TestText(t *testing.T) {
	test.NewTempApp(t).Settings().SetTheme(look{})
	s := newText("one two three averyveryverylongwordwithoutanyspace", 14, colText, regular, wrapped)
	lines := s.layoutLines(80)
	if len(lines) < 4 || s.heightFor(80) != float32(len(lines))*s.lineHeight() {
		t.Errorf("lines: %q", lines)
	}
	for _, l := range lines {
		if s.measure(l) > 81 {
			t.Errorf("%q is too long", l)
		}
	}
	s = newText("one two three", 14, colText, regular, ellipsis)
	if l := s.layoutLines(50); len(l) != 1 || s.measure(l[0]) > 51 || l[0] == s.s {
		t.Errorf("cut off: %q", l)
	}
	if h := heightOf(container.New(rowLayout{stack: 100}, body("a"), body("b")), 50); h != 2*body("a").lineHeight() {
		t.Errorf("a narrow row does not stack: %v", h)
	}
}

func TestInteraction(t *testing.T) {
	be := &fakeBackend{}
	u := open(t, be, false, width, 1400)
	s := sample()
	s.Update = nil
	u.v.set(s)
	first := s.Exclude[0]

	u.click("enabled")
	if c := u.command(); c.Op != ipc.OpEnable || c.Enabled {
		t.Errorf("switching off: %+v", c)
	}
	// The command failed, so the switch goes back and the error is shown.
	u.wait("the error", func() bool { return u.v.err != "" })
	if o, _ := u.find("enabled"); !o.(*toggle).on {
		t.Error("the switch does not show the actual state")
	}
	u.click("dismiss")
	u.click("verify")
	if c := u.command(); c.Op != ipc.OpVerify {
		t.Errorf("verifying: %+v", c)
	}

	u.click("nav-rules")
	u.enter("entry", "new.example @firefox")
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
	u.v.set(s)
	if o, _ := u.find("edit-save"); o == nil {
		t.Error("an unrelated change ended the editing")
	}
	other := s
	other.Config.Profile.Name = "Other"
	u.v.set(other)
	if o, _ := u.find("edit-save"); o != nil {
		t.Error("still editing a rule of the previous profile")
	}
	u.v.set(s)

	// Switching to an empty list needs a confirmation.
	u.click("mode-include")
	u.click("cancel")
	u.click("mode-include")
	u.click("confirm")
	if c := u.command(); c.Op != ipc.OpMode || c.Mode != rules.Include {
		t.Errorf("switching the mode: %+v", c)
	}

	u.wait("the mode", func() bool { return !u.v.rules.switching })
	u.click("presets")
	u.enter("pick-search", "netfl")
	u.w.Canvas().Focused().TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
	if c := u.command(); c.Op != ipc.OpPreset || c.Name != "Netflix" || c.Mode != rules.Exclude {
		t.Errorf("adding a service: %+v", c)
	}

	u.click("nav-settings")
	u.click("tab-networks")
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
	s, ack := sample(), sample()
	be := &fakeBackend{state: &ack}
	u := open(t, be, false, width, 1400)
	u.v.set(s)
	commands := func(n int) []ipc.Command {
		t.Helper()
		var done []ipc.Command
		u.wait("commands", func() bool {
			be.mu.Lock()
			done = slices.Clone(be.done)
			be.mu.Unlock()
			return len(done) >= n && !u.v.changing
		})
		return done
	}

	// The second change must not undo the first.
	on, hist := !s.TrustedOnly, !s.History
	u.v.configure(func(c *config.Settings) { c.TrustedOnly = on })
	u.v.configure(func(c *config.Settings) { c.History = hist })
	commands(2)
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
	u.enter("search", group[0].String())
	u.click("remove-group-spotify")
	commands(3)
	u.wait("the message", func() bool { o, _ := u.find("undo"); return o != nil })
	u.click("undo")
	if done := commands(4); done[3].Op != ipc.OpAdd || len(done[3].Rules) != len(group) {
		t.Errorf("undo: %+v", done[3])
	}
}

// gone reports whether a control is not on screen.
func (u *user) gone(name string) bool { o, _ := u.find(name); return o == nil }

func (u *user) key(k fyne.KeyName) {
	if f := u.w.Canvas().Focused(); f != nil {
		f.TypedKey(&fyne.KeyEvent{Name: k})
	} else {
		u.w.Canvas().OnTypedKey()(&fyne.KeyEvent{Name: k})
	}
}

// TestOtherList checks that nothing chosen for one list ends up in another.
func TestOtherList(t *testing.T) {
	u := open(t, &fakeBackend{}, false, width, height)
	s := sample()
	other := s
	other.Mode = rules.Include
	u.v.set(s)
	u.click("nav-rules")
	for name, do := range map[string]func(){
		"app":            func() { u.click("apps") },
		"service":        func() { u.click("presets") },
		"paste":          func() { u.v.rules.paste() },
		"editor and app": func() { u.click("edit-" + s.Exclude[0].String()); u.click("edit-app-pick") },
		"import":         func() { u.v.rules.paste(); u.v.rules.confirmImport([]config.Profile{{Name: "x"}}, nil) },
	} {
		do()
		if len(u.v.dialogs) == 0 {
			t.Fatalf("%s: no dialog", name)
		}
		u.v.set(s)
		if len(u.v.dialogs) == 0 {
			t.Errorf("%s: closed without a reason", name)
		}
		u.v.set(other)
		if len(u.v.dialogs) > 0 || u.w.Canvas().Overlays().Top() != nil {
			t.Errorf("%s: still open for another list", name)
		}
		u.v.set(s)
	}
}

func TestLostConnection(t *testing.T) {
	u := open(t, &fakeBackend{}, false, width, height)
	u.v.set(sample())
	u.v.overview.site.in.SetText("example.com")
	u.v.lost = "sluice is not running"
	u.v.render()
	if !u.gone("enabled") || u.v.status.text.s != "Not connected" {
		t.Error("the window still shows a state")
	}
	// What was being typed is kept, out of reach.
	u.v.lost = ""
	u.v.set(sample())
	u.click("nav-rules")
	u.enter("entry", "hidden.example")
	u.v.lost = "sluice is not running"
	u.v.render()
	if f := u.w.Canvas().Focused(); f != nil {
		t.Errorf("a hidden %T has the focus", f)
	}
	u.v.lost = ""
	u.v.render()
	u.v.rules.edit(sample().Exclude[0])
	u.enter("edit-note", "a draft")
	u.v.lost = "sluice is not running"
	u.v.render()
	if u.w.Canvas().Overlays().Top() != nil {
		t.Error("a dialog can be used without a connection")
	}
	u.key(fyne.KeyEscape)
	u.v.lost = ""
	u.v.set(sample())
	if o, _ := u.find("edit-note"); o == nil || o.(*entry).Text != "a draft" {
		t.Error("the draft is gone")
	}
	u.v.closeDialog()
	u.click("nav-overview")
	if u.gone("enabled") || u.v.overview.site.value() != "example.com" {
		t.Error("the page did not come back as it was")
	}
}

// TestTypedMeanwhile checks that a reply does not replace what was typed since.
func TestTypedMeanwhile(t *testing.T) {
	ack := sample()
	be := &fakeBackend{state: &ack}
	u := open(t, be, false, width, height)
	u.v.set(sample())
	u.click("nav-rules")
	u.enter("entry", "one.example")
	u.click("add")
	u.enter("entry", "two.exam")
	rev := u.v.s.Rev
	u.wait("the reply", func() bool { return u.v.s.Rev > rev })
	if got := u.v.rules.entry.in.Text; got != "two.exam" {
		t.Errorf("the field has %q", got)
	}
	u.click("add")
	u.wait("an empty field", func() bool { return u.v.rules.entry.in.Text == "" })

	u.click("nav-settings")
	u.click("tab-connection")
	u.enter("dns", "192.0.2.1,192.0.2.2")
	u.click("dns-save")
	u.wait("the normalized text", func() bool { return u.v.settings.dns.in.Text == "192.0.2.1, 192.0.2.2" })
}

func TestForgetsHistory(t *testing.T) {
	u := open(t, &fakeBackend{}, false, width, height)
	s := sample()
	u.v.set(s)
	u.v.activity.entries, u.v.activity.frozen = entries(), true
	s.History = false
	u.v.set(s)
	s.History = true
	u.v.set(s)
	u.click("nav-activity")
	if p := u.v.activity; len(p.entries)+len(p.shown) > 0 || p.frozen {
		t.Errorf("still knows %d connections", len(p.entries))
	}
}

func TestKeyboard(t *testing.T) {
	ack := sample()
	u := open(t, &fakeBackend{state: &ack}, false, width, 1000)
	u.v.set(sample())

	// Changing a setting keeps the focus on it.
	u.click("nav-settings")
	u.click("tab-networks")
	o, _ := u.find("trusted-only")
	u.w.Canvas().Focus(o.(fyne.Focusable))
	u.key(fyne.KeySpace)
	u.wait("the change", func() bool { return u.v.s.TrustedOnly })
	if now, _ := u.find("trusted-only"); u.w.Canvas().Focused() != now.(fyne.Focusable) || !now.(*toggle).on {
		t.Error("the focus was lost")
	}

	// Escape closes one dialog after the other, whatever has the focus.
	u.click("nav-rules")
	u.click("edit-" + u.v.s.Exclude[0].String())
	if e, ok := u.w.Canvas().Focused().(*entry); !ok || e.name != "edit-site" {
		t.Error("the editor does not start at its first field")
	}
	u.click("edit-app-pick")
	u.key(fyne.KeyEscape)
	if len(u.v.dialogs) != 1 {
		t.Fatalf("%d dialogs", len(u.v.dialogs))
	}
	o, _ = u.find("edit-except")
	u.w.Canvas().Focus(o.(fyne.Focusable))
	u.key(fyne.KeyEscape)
	if len(u.v.dialogs) != 0 {
		t.Error("Escape on a switch does not close the dialog")
	}

	// Controls that are off are left out.
	u.click("nav-overview")
	for range 40 {
		u.w.Canvas().(interface{ FocusNext() }).FocusNext()
		if b, ok := u.w.Canvas().Focused().(*button); ok && b.off {
			t.Fatalf("%q is off, but got the focus", b.name)
		}
	}
}

// TestLongContent checks that buttons stay reachable in the smallest window.
func TestLongContent(t *testing.T) {
	u := open(t, &fakeBackend{}, false, minWidth, minHeight)
	s := sample()
	long := strings.Repeat("long name ", 30)
	s.Exclude = rules.List{{Site: "example.com", Group: long}, {Site: "example.org", Group: long}}
	u.v.set(s)
	inside := func(what, name string) {
		t.Helper()
		o, at := u.find(name)
		if o == nil {
			t.Fatalf("%s: no %q", what, name)
		}
		half := o.Size()
		if at.X+half.Width/2 > minWidth || at.Y+half.Height/2 > minHeight || half.Width < 20 {
			t.Errorf("%s: %q is at %v with %v", what, name, at, half)
		}
	}
	u.click("nav-rules")
	inside("a group", "remove-group-"+strings.ToLower(long))
	u.v.toast("Removed "+long, func() {})
	inside("a message", "undo")

	profiles := []config.Profile{}
	for range 65 {
		profiles = append(profiles, config.Profile{Name: "A profile with a name"})
	}
	u.v.rules.confirmImport(profiles, nil)
	inside("an import", "confirm")
	inside("an import", "close")
	u.v.closeDialog()
	u.click("edit-" + s.Exclude[0].String())
	u.click("edit-save")
	inside("the editor", "edit-save")
}

func TestAppsArriveLate(t *testing.T) {
	u := open(t, &fakeBackend{}, false, width, height)
	u.v.set(sample())
	u.click("nav-rules")
	u.click("apps")
	u.v.setApps(ipc.Apps{Running: []string{"/usr/bin/foo"}})
	u.key(fyne.KeyReturn)
	if c := u.command(); c.Op != ipc.OpAdd || c.Rules[0].App != "/usr/bin/foo" {
		t.Errorf("choosing: %+v", c)
	}
}

func TestOutdatedRoute(t *testing.T) {
	u := open(t, &fakeBackend{}, false, width, height)
	s := sample()
	u.v.set(s)
	p := u.v.overview
	shown := func() bool { return p.result.Visible() }
	p.site.in.SetText("example.com")
	p.showRoute(&ipc.Route{Host: "example.com"})
	s.Rev++
	s.Warnings = []ipc.Warning{{Title: "unrelated"}}
	u.v.set(s)
	if !shown() {
		t.Error("an unrelated change dropped the result")
	}
	s.Exclude = slices.Clone(s.Exclude)
	s.Exclude[0].Off = true
	u.v.set(s)
	if shown() {
		t.Error("the result is shown although the rules changed")
	}
	p.showRoute(&ipc.Route{Host: "example.com"})
	p.site.in.SetText("example.org")
	if shown() {
		t.Error("the result is shown for another site")
	}
	// The same goes for a reply on its way.
	p.test(false)
	p.site.in.SetText("example.net")
	u.wait("the reply", func() bool { return !p.testing })
	if p.site.err.Visible() {
		t.Error("the error is about the previous site")
	}
}

// TestSaving checks that nothing can be changed, or sent twice, while the
// content of a dialog is being saved.
func TestSaving(t *testing.T) {
	be := &fakeBackend{}
	u := open(t, be, false, minWidth, minHeight)
	u.v.set(sample())
	u.v.rules.edit(sample().Exclude[0])
	note, _ := u.find("edit-note")
	u.click("edit-save")
	u.click("edit-save")
	if !note.(*entry).Disabled() {
		t.Error("the note can be changed while it is saved")
	}
	d := u.v.dialogs[0]
	u.wait("the error", func() bool { return d.err.Visible() })
	u.command()
	if note.(*entry).Disabled() {
		t.Error("the note cannot be changed after the error")
	}
	u.v.closeDialog()

	// A long error is cut, and above what it is about.
	u.v.rules.paste()
	u.enter("paste", strings.Repeat("x", 1500)+"/")
	u.click("paste-add")
	d = u.v.dialogs[0]
	if n := len([]rune(d.err.s)); n == 0 || n > 240 {
		t.Errorf("an error of %d letters", n)
	}
}

func TestImport(t *testing.T) {
	s := sample()
	after := s
	after.Mode = rules.Include
	u := open(t, &fakeBackend{state: &after}, false, width, height)
	u.v.set(s)
	u.click("nav-rules")
	u.v.rules.paste()
	in, _ := u.find("paste")
	in.(*entry).SetText(string(s.Export()))
	u.click("paste-add")
	u.click("confirm")
	u.wait("the import", func() bool { return u.v.s.Mode == rules.Include && len(u.v.dialogs) == 0 })
	said := ""
	objects(u.v.toastBox, fyne.Position{}, func(o fyne.CanvasObject, _ fyne.Position) {
		if x, ok := o.(*text); ok && said == "" {
			said = x.s
		}
	})
	if said != "Imported 2 profiles" {
		t.Errorf("it says %q", said)
	}
}

// TestManualProxy checks that the window does not claim to split what nobody
// sends to sluice.
func TestManualProxy(t *testing.T) {
	u := open(t, &fakeBackend{}, false, width, height)
	for _, mode := range []rules.Mode{rules.Exclude, rules.Include} {
		s := sample()
		s.Mode, s.Include = mode, rules.List{{Site: "example.com"}}
		u.v.set(s)
		if got := u.v.overview.headline.s; got != "Split tunneling is on" {
			t.Errorf("%s: %q", mode, got)
		}
		s.SystemProxy = ipc.SystemProxy{}
		u.v.set(s)
		if got := u.v.overview; got.headline.s == "Split tunneling is on" || !strings.Contains(got.sub.s, s.ProxyAddr) {
			t.Errorf("%s, by hand: %q, %q", mode, got.headline.s, got.sub.s)
		}
		if got := u.v.overview.diagram.direct.label.text.s; got != "By proxy only" {
			t.Errorf("%s, by hand: the diagram says %q", mode, got)
		}
		s.Warnings = []ipc.Warning{{Title: "x"}}
		u.v.set(s)
		if got := u.v.overview; got.headline.s != "Split tunneling works in part" || !strings.Contains(got.sub.s, s.ProxyAddr) {
			t.Errorf("%s, by hand with a warning: %q, %q", mode, got.headline.s, got.sub.s)
		}
		s.Warnings, s.Helper.Active = nil, true
		u.v.set(s)
		if got := u.v.overview.headline.s; got != "Split tunneling is on" {
			t.Errorf("%s, with the helper: %q", mode, got)
		}
		if got := u.v.overview.sub.s; strings.Contains(got, "Listed sites only count") != (mode == rules.Exclude) {
			t.Errorf("%s, with the helper: %q", mode, got)
		}
	}
	s := sample()
	s.Tailscale = tailnet.Status{Phase: tailnet.NoExit}
	u.v.set(s)
	if u.gone("pause") {
		t.Error("cannot pause before the exit node is on")
	}
}

func TestPasteIntoLockedField(t *testing.T) {
	test.NewTempApp(t)
	e := newEntry("x", "")
	e.SetText("before")
	c := test.NewClipboard()
	c.SetContent("more")
	e.Disable()
	e.TypedShortcut(&fyne.ShortcutPaste{Clipboard: c})
	if e.Text != "before" {
		t.Errorf("the text is %q", e.Text)
	}
}

// TestNoSecondConnection checks that only the user connects to a site again.
func TestNoSecondConnection(t *testing.T) {
	for _, try := range []bool{true, false} {
		be := &fakeBackend{}
		u := open(t, be, false, width, height)
		s := sample()
		u.v.set(s)
		p := u.v.overview
		p.site.in.SetText("example.com")
		p.test(try)
		s.Enabled = false
		u.v.set(s)
		u.wait("the reply", func() bool { return !p.testing })
		want := 2
		if try {
			want = 1
		}
		if be.mu.Lock(); len(be.tests) != want {
			t.Errorf("connecting %v: %d requests", try, len(be.tests))
		}
		be.mu.Unlock()
	}
}

// TestOutdatedRow checks that a switch that had the focus when the list changed
// does nothing to the new one.
func TestOutdatedRow(t *testing.T) {
	be := &fakeBackend{}
	u := open(t, be, false, width, height)
	s := sample()
	s.Include = rules.List{{Site: "example.com", Note: "another"}}
	s.Exclude = rules.List{{Site: "first.example"}, {Site: "example.com", Except: true}}
	u.v.set(s)
	u.click("nav-rules")
	quiet := func(what string) {
		t.Helper()
		time.Sleep(20 * time.Millisecond) // commands are sent in the background
		for len(u.queue) > 0 {
			(<-u.queue)()
		}
		be.mu.Lock()
		defer be.mu.Unlock()
		if len(be.done) > 0 {
			t.Errorf("%s: %+v", what, be.done)
		}
	}
	o, _ := u.find("use-!example.com")
	on := o.(*toggle)
	u.w.Canvas().Focus(on)
	other := s
	other.Mode = rules.Include
	u.v.set(other)
	if u.w.Canvas().Focused() != nil {
		t.Error("a switch that is gone has the focus")
	}
	on.Tapped(nil)
	quiet("after the mode changed")

	// Not even if the same rule is in the other list.
	group := func(sites ...string) (out rules.List) {
		for _, s := range sites {
			out = append(out, rules.Rule{Site: s, Group: "G"})
		}
		return out
	}
	// The new list is shorter, so that the rows are not used again.
	s.Exclude = nil
	for i := range 6 {
		s.Exclude = append(s.Exclude, rules.Rule{Site: fmt.Sprintf("%d.example", i)})
	}
	s.Exclude = append(s.Exclude, rules.Rule{Site: "first.example"})
	s.Exclude, s.Include = append(s.Exclude, group("a.example", "b.example")...), append(rules.List{{Site: "first.example"}}, group("a.example", "b.example", "c.example")...)
	for _, name := range []string{"remove-first.example", "remove-group-g"} {
		u.v.set(s)
		o, _ := u.find(name)
		b := o.(*button)
		u.w.Canvas().Focus(b)
		other = s
		other.Mode = rules.Include
		u.v.set(other)
		if u.w.Canvas().Focused() != nil {
			t.Errorf("%s still has the focus", name)
		}
		b.Tapped(nil)
		quiet(name)
	}

	// Nor if taller rows push it off the screen only in the end.
	s.Include = nil
	for i := range 6 {
		s.Include = append(s.Include, rules.Rule{Site: fmt.Sprintf("%d.example", i), Except: true})
	}
	s.Exclude = append(s.Exclude[:6:6], group("a.example", "b.example")...)
	s.Include = append(s.Include, group("a.example", "b.example", "c.example")...)
	u.w.Resize(fyne.NewSize(width, 720))
	u.v.set(s)
	o, _ = u.find("remove-group-g")
	last := o.(*button)
	u.w.Canvas().Focus(last)
	other = s
	other.Mode = rules.Include
	u.v.set(other)
	if now, _ := u.find("remove-group-g"); now != nil {
		t.Fatal("the group is still on screen")
	}
	last.Tapped(nil)
	quiet("after it was pushed off the screen")

	// Nor does one while the mode is changing.
	u.v.set(s)
	o, _ = u.find("use-0.example")
	u.v.rules.switchMode(rules.Include)
	if !o.(*toggle).off {
		t.Error("the rules can be switched while the mode changes")
	}
	if c := u.command(); c.Op != ipc.OpMode {
		t.Errorf("switching: %+v", c)
	}
}

func TestManyRules(t *testing.T) {
	u := open(t, &fakeBackend{}, false, width, height)
	s := sample()
	s.Exclude = nil
	for i := range 2000 {
		s.Exclude = append(s.Exclude, rules.Rule{Site: fmt.Sprintf("site%d.example", i), Off: true})
	}
	u.v.set(s)
	start := time.Now()
	u.click("nav-rules")
	if d := time.Since(start); d > time.Second {
		t.Errorf("showing the rules took %v", d)
	}
}
