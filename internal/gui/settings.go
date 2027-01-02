package gui

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"

	"fyne.io/fyne/v2"
)

type settingsPage struct {
	*view
	tabs *segments
	tab  string
	body *fyne.Container

	dns, port   *field
	profileName *field
	startPort   int // the port in use
	checks      []ipc.Check
	checking    bool
}

func (p *settingsPage) build() fyne.CanvasObject {
	p.tab = "general"
	p.tabs = newSegments("tab", p.pick,
		"general", "General", "networks", "Networks", "profiles", "Profiles", "connection", "Connection", "diagnosis", "Diagnosis")
	p.body = col(24)
	p.dns, p.port = newField("dns", "Your network's servers"), newField("port", "19840")
	p.dns.in.OnSubmitted = func(string) { p.saveDNS() }
	p.port.in.OnSubmitted = func(string) { p.savePort() }
	p.profileName = newField("profile-name", "Name")
	return scrolling(col(20, title("Settings"), row(0, p.tabs.Container, grow(caption(""))), p.body))
}

// load fills the text fields.
func (p *settingsPage) load() {
	p.dns.in.SetText(strings.Join(p.s.DNSServers, ", "))
	p.port.in.SetText(strconv.Itoa(p.s.ProxyPort))
	p.startPort = p.s.ProxyPort
}

// pick opens a tab.
func (p *settingsPage) pick(tab string) {
	p.tab = tab
	p.tabs.set(tab)
	p.view.render()
}

// render builds the tab anew. Only the text fields stay, with what is typed.
func (p *settingsPage) render() {
	var parts []fyne.CanvasObject
	switch p.tab {
	case "general":
		parts = p.general()
	case "networks":
		parts = p.networks()
	case "profiles":
		parts = p.profiles()
	case "connection":
		parts = p.connection()
	case "diagnosis":
		parts = p.diagnosis()
	}
	p.body.Objects = parts
}

// toggle is a setting with a switch. Until the main process has confirmed a
// change, the state that render shows is the old one.
func (p *settingsPage) toggle(name, head, hint string, on bool, change func(bool)) fyne.CanvasObject {
	t := newToggle(name, head, change)
	t.jump(on)
	return setting(head, hint, t)
}

// option is a toggle for a part of the settings.
func (p *settingsPage) option(name, head, hint string, get func(*config.Settings) *bool) fyne.CanvasObject {
	return p.toggle(name, head, hint, *get(&p.s.Settings), func(on bool) {
		p.configure(func(c *config.Settings) { *get(c) = on })
	})
}

func (p *settingsPage) general() []fyne.CanvasObject {
	return []fyne.CanvasObject{
		rowsCard(
			p.toggle("autostart", "Start at login", "Also starts sluice again if it crashes.", p.s.Autostart,
				func(on bool) { p.run(ipc.Command{Op: ipc.OpAutostart, Enabled: on}) }),
			p.option("updates", "Look for new versions", "Asks GitHub once a day. Nothing is installed.",
				func(c *config.Settings) *bool { return &c.CheckUpdates }),
			p.option("history", "Remember the latest connections", "In memory only, for the Activity page.",
				func(c *config.Settings) *bool { return &c.History }),
		),
		caption("sluice " + p.s.Version),
	}
}

// network returns the entry for the current network, which may be new.
func network(c *config.Settings, now config.Network) *config.Network {
	if n := c.Network(now.ID); n != nil {
		n.Name = cmp.Or(now.Name, n.Name)
		return n
	}
	c.Networks = append(c.Networks, now)
	return &c.Networks[len(c.Networks)-1]
}

func (p *settingsPage) here() config.Network {
	return config.Network{ID: p.s.Network.ID, Name: cmp.Or(p.s.Network.Name, "Unnamed network")}
}

func (p *settingsPage) trust(on bool) {
	here := p.here()
	p.configure(func(c *config.Settings) { network(c, here).Trusted = on })
}

func (p *settingsPage) networks() []fyne.CanvasObject {
	s := &p.s
	list := slices.Clone(s.Networks)
	here := p.here()
	if here.ID != "" && s.Settings.Network(here.ID) == nil {
		list = append(list, here)
	}
	rows := []fyne.CanvasObject{}
	for _, n := range list {
		rows = append(rows, p.networkRow(n, n.ID == here.ID))
	}
	parts := []fyne.CanvasObject{rowsCard(p.option("trusted-only", "Split only on trusted networks", "On all others, everything uses the exit node.",
		func(c *config.Settings) *bool { return &c.TrustedOnly }))}
	if len(rows) > 0 {
		parts = append(parts, section("Networks", "Networks are recognized by their router, not by their name.", rowsCard(rows...)))
	}
	return parts
}

func (p *settingsPage) networkRow(n config.Network, current bool) fyne.CanvasObject {
	hint := ""
	if current {
		hint = "You are here"
	}
	controls := []fyne.CanvasObject{}
	if names := p.s.ProfileNames(); len(names) > 1 {
		b := small(selectButton("profile-"+n.ID, "", cmp.Or(n.Profile, "Keep the profile"), nil))
		b.tap = func() {
			items := []*fyne.MenuItem{}
			for _, name := range append([]string{""}, names...) {
				label := "Keep the profile"
				if name != "" {
					label = "Use " + name
				}
				i := fyne.NewMenuItem(label, func() {
					p.configure(func(c *config.Settings) { network(c, n).Profile = name })
				})
				i.Checked = name == n.Profile
				items = append(items, i)
			}
			p.menu(b, items...)
		}
		controls = append(controls, fixed(150, 0, b))
	}
	trusted := newToggle("trusted-"+n.ID, "Trust "+n.Name, func(on bool) {
		p.configure(func(c *config.Settings) { network(c, n).Trusted = on })
	})
	trusted.jump(n.Trusted)
	controls = append(controls, row(8, newText("Trusted", 13, colMuted, regular, oneLine), trusted))
	if p.s.Settings.Network(n.ID) != nil {
		controls = append(controls, iconButton("forget-"+n.ID, "trash-2", "Forget "+n.Name, ghostDanger, func() {
			p.configure(func(c *config.Settings) {
				c.Networks = slices.DeleteFunc(c.Networks, func(x config.Network) bool { return x.ID == n.ID })
			})
		}))
	} else {
		controls = append(controls, fixed(smallButton, 0, caption("")))
	}
	return setting(n.Name, hint, controls...)
}

func (p *settingsPage) profiles() []fyne.CanvasObject {
	rows := []fyne.CanvasObject{}
	for _, n := range p.s.ProfileNames() {
		if n == p.s.Title() {
			rows = append(rows, setting(n, "", newPill("In use", around).Container))
			continue
		}
		rows = append(rows, setting(n, "",
			small(newButton("use-"+n, "", "Use", secondary, func() { p.run(ipc.Command{Op: ipc.OpProfile, Name: n}) })),
			iconButton("remove-"+n, "trash-2", "Remove "+n, ghostDanger, func() {
				p.confirm("Remove the profile "+n+"?", "Its rules are deleted.", "Remove", solidDanger,
					func() { p.run(ipc.Command{Op: ipc.OpRemoveProfile, Name: n}) })
			})))
	}
	submit := func(op string) func() {
		return func() {
			p.do(ipc.Command{Op: op, Name: p.profileName.value()}, func(err string) {
				if err == "" {
					p.profileName.in.SetText("")
				}
				p.profileName.fail(err)
				p.view.render()
			})
		}
	}
	add := newButton("profile-add", "copy", "Copy to a new one", primary, submit(ipc.OpAddProfile))
	rename := newButton("profile-rename", "pencil", "Rename", secondary, submit(ipc.OpRenameProfile))
	check := func(string) {
		add.setOff(p.profileName.value() == "")
		rename.setOff(add.off)
	}
	check("")
	p.profileName.in.OnChanged = check
	line := row(8, grow(p.profileName.Container), add, rename)
	line.Layout = rowLayout{gap: 8, top: true}
	return []fyne.CanvasObject{
		section("Profiles", "Each profile has its own mode and rules, for example for work and travel.", rowsCard(rows...)),
		section("Copy or rename "+p.s.Title(), "Enter a name for the copy, or a new one for the profile in use.", card(16, 16, line)),
	}
}

func (p *settingsPage) connection() []fyne.CanvasObject {
	s := &p.s
	parts := []fyne.CanvasObject{}

	choose := newButton("dns-preset", "", "Choose", secondary, nil)
	choose.tap = func() {
		items := []*fyne.MenuItem{}
		for _, o := range []struct{ label, servers string }{
			{"Your network's servers", ""},
			{"Cloudflare, encrypted", "tls://1.1.1.1, tls://1.0.0.1"},
			{"Quad9, encrypted", "tls://9.9.9.9, tls://149.112.112.112"},
			{"Google, encrypted", "tls://8.8.8.8, tls://8.8.4.4"},
		} {
			items = append(items, fyne.NewMenuItem(o.label, func() { p.dns.in.SetText(o.servers); p.saveDNS() }))
		}
		p.menu(choose, items...)
	}
	saveDNS := newButton("dns-save", "", "Save", primary, p.saveDNS)
	p.dns.in.OnChanged = func(v string) { saveDNS.setOff(v == strings.Join(p.s.DNSServers, ", ")) }
	p.dns.in.OnChanged(p.dns.in.Text)
	line := row(8, grow(p.dns.Container), choose, saveDNS)
	line.Layout = rowLayout{gap: 8, top: true}
	parts = append(parts, section("DNS for the normal connection",
		"Who looks up the names of sites that go around the exit node. All others are looked up through Tailscale.",
		rowsCard(inset(16, 14, col(7, line, caption("IP addresses. tls:// in front encrypts the queries."))),
			p.option("dns-fallback", "Use the exit node if they do not answer",
				"Otherwise such sites fail to load. The exit node then learns their names, and may choose servers that are far away.",
				func(c *config.Settings) *bool { return &c.DNSFallback }))))

	rows := []fyne.CanvasObject{p.option("manage-proxy", "Change the system proxy settings",
		"Needed for browsers and most other apps. They are restored when sluice has nothing to do.",
		func(c *config.Settings) *bool { return &c.ManageSystemProxy })}
	for _, t := range s.SystemProxy.Targets {
		if t.Error != "" {
			rows = append(rows, setting(t.Name, t.Error, newPill("Failed", danger).Container))
		} else {
			rows = append(rows, setting(t.Name, "", newPill("Set", around).Container))
		}
	}
	savePort := newButton("port-save", "", "Save", primary, p.savePort)
	p.port.in.OnChanged = func(v string) { savePort.setOff(v == strconv.Itoa(p.s.ProxyPort)) }
	p.port.in.OnChanged(p.port.in.Text)
	note := "Apps with a proxy setting of their own can use " + s.ProxyAddr + ", HTTP or SOCKS5."
	if s.ProxyPort != p.startPort {
		note = "Used from the next start of sluice."
	}
	rows = append(rows, setting("Port", note, fixed(110, 0, p.port.Container), savePort))
	parts = append(parts, section("Proxy", "", rowsCard(rows...)))
	if s.Helper.Supported {
		parts = append(parts, p.helper())
	}
	return parts
}

func (p *settingsPage) saveDNS() {
	servers := strings.FieldsFunc(p.dns.in.Text, func(r rune) bool { return r == ',' || r == ' ' || r == ';' })
	p.configureThen(func(c *config.Settings) { c.DNSServers = servers }, func(err string) {
		if err == "" {
			p.dns.in.SetText(strings.Join(p.s.DNSServers, ", "))
		}
		p.dns.fail(err)
		p.view.render()
	})
}

func (p *settingsPage) savePort() {
	n, err := strconv.Atoi(p.port.value())
	if err != nil {
		p.port.fail("Not a number")
		p.view.render()
		return
	}
	p.configureThen(func(c *config.Settings) { c.ProxyPort = n }, func(err string) {
		p.port.fail(err)
		p.view.render()
	})
}

func (p *settingsPage) helper() fyne.CanvasObject {
	const hint = "Some apps ignore the system proxy settings. The helper, which runs as root, lets app and IP rules cover all of their traffic, " +
		"if no rule needs the name of a site to keep traffic on the exit node."
	h := p.s.Helper
	if !h.Running {
		const command = "sudo sluice helper install"
		return section("Helper", hint, rowsCard(setting("Not installed", command,
			small(newButton("copy-helper", "copy", "Copy command", secondary, func() {
				fyne.CurrentApp().Clipboard().SetContent(command)
				p.toast("Copied the command", nil)
			})))))
	}
	state := "Not needed right now"
	if h.Error != "" {
		state = h.Error
	} else if h.Active {
		state = "In use"
	}
	return section("Helper", hint, rowsCard(p.option("use-helper", "Use the helper", state,
		func(c *config.Settings) *bool { return &c.UseHelper })))
}

func (p *settingsPage) diagnosis() []fyne.CanvasObject {
	start := small(newButton("doctor", "", "Start", primary, p.diagnose))
	if p.checking {
		start.set("", "Checking…")
		start.setOff(true)
	}
	rows := []fyne.CanvasObject{}
	for _, c := range p.checks {
		pic, color := "info", colMuted
		switch c.Level {
		case ipc.Good:
			pic, color = "circle-check", colAround
		case ipc.Warn:
			pic, color = "triangle-alert", colWarn
		case ipc.Bad:
			pic, color = "circle-alert", colDanger
		}
		words := col(2, newText(c.Detail, 13, colText, regular, wrapped))
		if c.Fix != "" {
			words.Add(caption(c.Fix))
		}
		l := row(12, newIcon(pic, 18, color), fixed(130, 0, newText(c.Name, 13, colText, medium, wrapped)), grow(words))
		l.Layout = rowLayout{gap: 12, top: true}
		rows = append(rows, inset(16, 11, l))
	}
	parts := []fyne.CanvasObject{rowsCard(setting("Look for problems", "Also connects to 1.1.1.1 both ways. In a terminal: sluice doctor", start))}
	if len(rows) > 0 {
		parts = append(parts, rowsCard(rows...))
	}
	return parts
}

func (p *settingsPage) diagnose() {
	p.checking = true
	p.view.render()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		list, err := p.be.Doctor(ctx)
		p.post(func() {
			p.checking, p.checks = false, list
			if err != nil {
				p.setErr(err.Error())
			}
			p.view.render()
		})
	}()
}
