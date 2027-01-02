package gui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/tailnet"

	"fyne.io/fyne/v2"
)

type overviewPage struct {
	*view

	notices *fyne.Container

	mark      *tile
	headline  *text
	sub       *text
	hint      *button // what to do next, if anything
	hintRow   *fyne.Container
	pause     *button
	enabled   *toggle
	diagram   *diagram
	note      *text
	verify    *button
	verifying bool

	site, app *field
	explain   *button
	connect   *button
	result    *fyne.Container
	testing   bool
	tests     int // counts what makes earlier results outdated
}

func (p *overviewPage) build() fyne.CanvasObject {
	p.notices = col(10)

	p.mark = newTile("shield", 44, neutral)
	p.headline = newText("", 20, colText, semibold, wrapped)
	p.sub = newText("", 13, colMuted, regular, wrapped)
	p.hint = small(newButton("hint", "", "", primary, nil))
	p.hintRow = inset(0, 6, row(0, p.hint, grow(caption(""))))
	p.pause = small(newButton("pause", "pause", "Pause", secondary, p.pauseOrResume))
	p.enabled = newToggle("enabled", "Split tunneling", func(on bool) { p.run(ipc.Command{Op: ipc.OpEnable, Enabled: on}) })
	p.diagram = newDiagram()
	p.note = caption("")
	p.verify = small(newButton("verify", "refresh-cw", "Check now", secondary, p.check))
	top := row(14, p.mark.Container, grow(col(2, p.headline, p.sub, p.hintRow)), fixed(0, 44, row(14, p.pause, p.enabled)))
	top.Layout = rowLayout{gap: 14, top: true}
	hero := card(0, 0, col(0,
		inset(20, 18, top),
		inset(20, 0, p.diagram.Container),
		inset(0, 11, fixed(0, 0.5, caption(""))),
		divider(),
		inset(20, 11, row(12, grow(p.note), p.verify)),
	))

	p.site, p.app = newField("test-site", "example.com"), newField("test-app", "Any app")
	p.site.in.OnSubmitted = func(string) { p.test(false) }
	p.app.in.OnSubmitted = p.site.in.OnSubmitted
	p.site.changed = p.outdated
	p.app.changed = p.outdated
	p.explain = newButton("test", "search", "Explain", primary, func() { p.test(false) })
	p.connect = newButton("connect", "", "Try connecting", secondary, func() { p.test(true) })
	p.testButtons()
	p.result = col(0)
	p.result.Hide()
	choose := iconButton("test-app-pick", "app-window", "Choose an app", secondary, func() {
		p.pickApp("Choose an app", true, nil, p.app.in.SetText)
	})
	choose.height = buttonHeight
	form := row(8, grow(p.site.Container), grow(row(6, grow(p.app.Container), choose)))
	form.Layout = rowLayout{gap: 8, top: true}
	line := row(8, grow(form), row(8, p.explain, p.connect))
	line.Layout = rowLayout{gap: 8, top: true, stack: 640}
	tester := section("Where does it go?", "Enter a site, and an app if your rules name any, to see which way the connection takes.",
		card(16, 16, col(12, line, p.result)))

	content := col(22, p.notices, hero, tester)
	if sandbox.Supported {
		content.Add(p.launcher())
	}
	return scrolling(content)
}

// launcher starts an installed app around the exit node.
func (p *overviewPage) launcher() fyne.CanvasObject {
	return card(16, 14, row(14, newTile("rocket", 38, around).Container,
		grow(col(2, body("Start an app around the exit node"),
			caption("All of its traffic uses your normal connection, whatever the rules. Close the app first if it is running."))),
		small(newButton("launch", "", "Choose an app…", secondary, func() {
			p.pickApp("Start around the exit node", false, nil, func(rule string) {
				p.do(ipc.Command{Op: ipc.OpLaunch, Name: rule}, func(err string) {
					if p.setErr(err); err == "" {
						name, _ := p.appTitle(rule)
						p.toast("Starting "+name, nil)
					}
				})
			})
		}))))
}

func (p *overviewPage) render() {
	s := &p.s
	head, sub, pic, t := p.headlines()
	p.mark.set(pic, t)
	p.headline.set(head)
	p.sub.set(sub)
	p.hintRow.Hide()
	p.renderNotices()

	// Pausing ahead is fine, but not while nothing would change even with an exit node.
	p.pause.Hidden = !s.Enabled || s.PausedUntil == nil && (s.Untrusted || s.Idle || s.Tailscale.Phase == tailnet.Unavailable)
	if s.PausedUntil != nil {
		p.pause.set("play", "Resume")
	} else {
		p.pause.set("pause", "Pause")
	}
	p.enabled.set(s.Enabled)
	p.diagram.set(s)

	note, c := "Asks 1.1.1.1 what your public address is, both ways.", colMuted
	if v := s.Verified; v != nil && s.Tailscale.Phase == tailnet.Active {
		at := v.Time.Local().Format("15:04")
		note = "Both ways work and have different addresses. Checked at " + at + "."
		switch {
		case !v.OK():
			note, c = "The traffic is not split: one way does not work, or both have the same address.", colWarn
		case len(p.faults()) > 0:
			note = "Both ways worked when they were last checked, at " + at + "."
		}
	}
	p.note.paint(c)
	p.note.set(note)
	p.verify.setOff(p.verifying || s.Tailscale.Phase != tailnet.Active)
	if p.verifying {
		p.verify.set("refresh-cw", "Checking…")
	} else {
		p.verify.set("refresh-cw", "Check now")
	}
}

// fault is something that keeps sluice from working.
type fault struct{ title, text string }

// faults returns what is wrong, the worst first.
func (p *overviewPage) faults() (out []fault) {
	s := &p.s
	if s.Problem != "" {
		out = append(out, fault{"Connections cannot go around the exit node", s.Problem})
	}
	if s.Enabled && s.SystemProxy.Error != "" {
		out = append(out, fault{"The system proxy settings could not be changed", s.SystemProxy.Error})
	}
	if s.Enabled && s.Tailscale.Phase == tailnet.Active && s.Tailscale.Offline {
		out = append(out, fault{"The exit node is not responding", "Choose another one in Tailscale. Connections around the exit node still work."})
	}
	return out
}

// headlines describe the state, and the icon that stands for it.
func (p *overviewPage) headlines() (head, sub, pic string, t tone) {
	s := &p.s
	head, ok := s.Summary()
	pic, t = "shield", neutral
	rest := "Everything uses the exit node."
	switch ph := s.Tailscale.Phase; {
	case ph == tailnet.Unavailable:
		return head, "sluice works together with the Tailscale app. Install or start it, and connect.", "circle-alert", warning
	case !s.Enabled && ph == tailnet.Active:
		return "Split tunneling is off", rest, pic, t
	case !s.Enabled:
		return "Split tunneling is off", "Nothing uses an exit node at the moment either.", pic, t
	case ph == tailnet.NoExit && s.Tailscale.OffersExit:
		return head, "This computer offers itself as an exit node, so Tailscale does not let it use another one. Stop offering it first.", pic, t
	case ph == tailnet.Disconnected:
		return head, "Connect in Tailscale and choose an exit node. Your rules apply as soon as it is on.", pic, t
	case ph != tailnet.Active:
		return head, "Choose an exit node in Tailscale, such as a Mullvad location. Your rules apply as soon as it is on.", pic, t
	case s.PausedUntil != nil:
		return head, rest, "pause", t
	case s.Untrusted:
		return head, "You have not marked this network as trusted, so everything uses the exit node here.", pic, t
	case s.Idle:
		return "Nothing listed yet", "Everything uses the exit node. List a site or an app to send it over your normal connection.", pic, t
	}
	if f := p.faults(); len(f) > 0 {
		return f[0].title, f[0].text, "circle-alert", danger
	}
	sub = "Everything uses the exit node, except what you list."
	if s.Mode == rules.Include {
		sub = includes(s)
	}
	if !s.SystemProxy.Managed && s.Mode == rules.Exclude { // the helper does not know sites
		sub = "Everything uses the exit node, except the apps and IP addresses you list. Listed sites only count in apps that you point at " + s.ProxyAddr + "."
	}
	if byHand(s) {
		sub = "sluice leaves the system proxy settings alone. Everything uses the exit node, except apps that you point at " + s.ProxyAddr + ", which follow your rules."
	}
	if !ok {
		return "Split tunneling works in part", sub, "triangle-alert", warning
	}
	if byHand(s) {
		return "Only apps that use the proxy are split", sub, "route", neutral
	}
	return "Split tunneling is on", sub, "route", around
}

// byHand reports whether only programs that the user points at sluice reach it.
func byHand(s *ipc.State) bool { return !s.SystemProxy.Managed && !s.Helper.Active }

// includes says what uses the exit node in Include mode.
func includes(s *ipc.State) string {
	if s.Helper.Active {
		return "Only what you list uses the exit node."
	}
	return "What you list uses the exit node, and so do apps that ignore the system proxy settings."
}

func (p *overviewPage) addRule() { p.show(p.view.rules) }

func (p *overviewPage) renderNotices() {
	s := &p.s
	p.notices.Objects = nil
	if !s.Welcomed {
		p.notices.Add(p.welcome())
	}
	splitting := s.Enabled && s.PausedUntil == nil && s.Tailscale.Phase == tailnet.Active
	switch {
	case splitting && s.Untrusted && s.Network.ID != "":
		p.hint.set("", "Trust this network")
		p.hint.tap = func() { p.view.settings.trust(true) }
		p.hintRow.Show()
	case splitting && !s.Untrusted && s.Idle && s.Welcomed:
		p.hint.set("plus", "Add a rule")
		p.hint.tap = p.addRule
		p.hintRow.Show()
	}
	for i, f := range p.faults() {
		if i > 0 || !s.Splitting() { // otherwise it is the headline
			p.notices.Add(banner(danger, "circle-alert", f.title, f.text))
		}
	}
	for _, w := range s.Warnings {
		p.notices.Add(banner(warning, "triangle-alert", w.Title, w.Text))
	}
	if u := s.Update; u != nil {
		p.notices.Add(banner(through, "download", "Version "+u.Version+" is available", "", action{"update", "See what is new", func() {
			if link, err := url.Parse(u.URL); err == nil {
				fyne.CurrentApp().OpenURL(link)
			}
		}}))
	}
	p.notices.Hidden = len(p.notices.Objects) == 0
}

func (p *overviewPage) welcome() fyne.CanvasObject {
	done := func() { p.configure(func(s *config.Settings) { s.Welcomed = true }) }
	step := func(n, head, detail string) fyne.CanvasObject {
		l := row(12, fixed(26, 26, onTop(newBox(colAroundBg, colNone, 13), center(newText(n, 13, colAround, semibold, oneLine)))),
			grow(col(1, body(head), caption(detail))))
		l.Layout = rowLayout{gap: 12, top: true}
		return l
	}
	return card(20, 18, col(14,
		newText("Welcome to sluice", 17, colText, semibold, wrapped),
		step("1", "Turn on an exit node in Tailscale", "sluice follows along, and does nothing while none is on."),
		step("2", "List sites and apps", "They use your normal connection. Or switch to Include mode, to list what uses the exit node instead."),
		step("3", "Check that both ways work", "Below, with \"Check now\"."),
		row(8, newButton("welcome-rules", "plus", "Add rules", primary, func() { done(); p.addRule() }),
			newButton("welcome-done", "", "Got it", secondary, done)),
	))
}

func (p *overviewPage) pauseOrResume() {
	if p.s.PausedUntil != nil {
		p.run(ipc.Command{Op: ipc.OpPause})
		return
	}
	items := []*fyne.MenuItem{}
	for _, d := range []struct {
		label   string
		minutes int
	}{{"For 5 minutes", 5}, {"For 15 minutes", 15}, {"For an hour", 60}, {"For 8 hours", 480}} {
		items = append(items, fyne.NewMenuItem(d.label, func() { p.run(ipc.Command{Op: ipc.OpPause, Minutes: d.minutes}) }))
	}
	p.menu(p.pause, items...)
}

func (p *overviewPage) check() {
	p.verifying = true
	p.view.render()
	p.do(ipc.Command{Op: ipc.OpVerify}, func(err string) {
		p.verifying = false
		p.setErr(err)
		p.view.render()
	})
}

// routing is what decides where connections go.
func routing(s *ipc.State) string {
	b, _ := json.Marshal([]any{s.Config, s.Tailscale, s.Network, s.SystemProxy, s.Helper, s.PausedUntil, s.Untrusted, s.Idle, s.Problem, s.Inspect})
	return string(b)
}

// outdated drops the result of the last test, and the one to come.
func (p *overviewPage) outdated() {
	p.tests++
	p.result.Hide()
	p.testButtons()
}

func (p *overviewPage) testButtons() {
	off := p.testing || p.site.value() == ""
	p.explain.setOff(off)
	p.connect.setOff(off)
}

func (p *overviewPage) test(try bool) {
	target, app := p.site.value(), p.app.value()
	if p.testing || target == "" {
		return
	}
	p.site.fail("")
	p.testing = true
	p.testButtons()
	test := p.tests
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		r, err := p.be.Test(ctx, target, app, try)
		p.post(func() {
			p.testing = false
			p.testButtons()
			if test != p.tests {
				if target == p.site.value() && app == p.app.value() {
					// Only the routing changed. To connect again, maybe another
					// way now, is up to the user.
					if try {
						p.toastWith("info", "The routing changed. Try connecting again.", nil)
					} else {
						p.test(false)
					}
				}
				p.view.render()
				return
			}
			if err != nil {
				p.result.Hide()
				p.site.fail(err.Error())
			} else {
				p.showRoute(&r)
			}
			p.view.render()
		})
	}()
}

// showRoute explains where a connection goes.
func (p *overviewPage) showRoute(r *ipc.Route) {
	t, pic, head := neutral, "shield", r.Host+" takes the system's way, as usual"
	switch {
	case r.Bypass && !r.Proxied:
		t, pic, head = around, "wifi", r.Host+" uses your normal connection, if the app connects through sluice"
	case r.Bypass:
		t, pic, head = around, "wifi", r.Host+" uses your normal connection"
	case p.s.Tailscale.Phase == tailnet.Active:
		t, head = through, r.Host+" uses the exit node"
	}
	facts := col(3)
	fact := func(name, value string, c fyne.ThemeColorName) {
		l := row(10, fixed(66, 0, newText(name, 12, colMuted, regular, oneLine)), grow(newText(value, 12, c, regular, wrapped)))
		l.Layout = rowLayout{gap: 10, top: true}
		facts.Add(l)
	}
	fact("Because", r.Reason, colText)
	if r.Bypass && !r.Proxied {
		fact("", "Apps that follow the system proxy settings do not connect through sluice at the moment.", colText)
	}
	if r.DependsOnApp {
		fact("", "This depends on the app. Enter one to see.", colWarn)
	}
	fact("DNS", r.DNS, colText)
	switch {
	case r.Error != "":
		fact("Result", "Connecting failed: "+r.Error, colDanger)
	case r.Tried:
		fact("Result", fmt.Sprintf("Connected to %s in %d ms", r.Address, r.Millis), colText)
	}
	l := row(12, newIcon(pic, 20, t.fg), grow(col(6, newText(head, 14, t.fg, semibold, wrapped), facts)))
	l.Layout = rowLayout{gap: 12, top: true}
	p.result.Objects = []fyne.CanvasObject{onTop(newBox(t.bg, colNone, 10), inset(14, 12, l))}
	p.result.Show()
}

// exitPlace returns where the exit node is, and its name.
func exitPlace(t tailnet.Status) string {
	parts := slices.DeleteFunc([]string{t.City, t.Country}, func(s string) bool { return s == "" })
	return strings.Trim(strings.Join(parts, ", ")+" · "+t.Exit, " ·")
}
