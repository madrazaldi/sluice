//go:build linux || (darwin && cgo)

// Package tray shows the menu bar item (macOS) or system tray icon (Linux).
package tray

import (
	"context"
	"log"
	"runtime"

	"fyne.io/systray"
	"github.com/madrazaldi/sluice/internal/app"
	"github.com/madrazaldi/sluice/internal/icon"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tailnet"
)

// Available reports whether this build has a tray.
const Available = true

type menu struct {
	app *app.App

	status, detail   *systray.MenuItem
	newer            *systray.MenuItem
	enabled          *systray.MenuItem
	pause, resume    *systray.MenuItem
	include, exclude *systray.MenuItem
	profile          *systray.MenuItem
	profiles         []*systray.MenuItem // created as needed, then reused

	icon icon.Look
}

// Run shows the tray and blocks the main thread until ctx is done. It calls
// quit when the user chooses to quit.
func Run(ctx context.Context, a *app.App, quit func()) {
	systray.Run(func() {
		m := &menu{app: a}
		m.build(quit)
		go func() {
			var rev uint64
			for ctx.Err() == nil {
				s := a.State(ctx, rev)
				rev = s.Rev
				m.update(&s)
			}
		}()
		go func() {
			<-ctx.Done()
			systray.Quit()
		}()
	}, nil)
}

func onClick(i *systray.MenuItem, fn func()) {
	go func() {
		for range i.ClickedCh { // closed when the item is removed
			fn()
		}
	}()
}

func (m *menu) do(c ipc.Command) {
	if err := m.app.Do(c); err != nil {
		log.Printf("%s: %v", c.Op, err)
	}
}

func (m *menu) build(quit func()) {
	systray.SetTooltip("sluice")
	m.setIcon(icon.Look{})
	m.status = systray.AddMenuItem("Starting…", "")
	m.status.Disable()
	m.detail = systray.AddMenuItem("", "")
	m.detail.Disable()
	m.detail.Hide()
	systray.AddSeparator()
	m.enabled = systray.AddMenuItemCheckbox("Split tunneling on", "", false)
	onClick(m.enabled, func() { m.do(ipc.Command{Op: ipc.OpEnable, Enabled: !m.enabled.Checked()}) })
	m.pause = systray.AddMenuItem("Pause: use the exit node for everything", "")
	for _, p := range []struct {
		title   string
		minutes int
	}{{"For 5 minutes", 5}, {"For 15 minutes", 15}, {"For an hour", 60}} {
		onClick(m.pause.AddSubMenuItem(p.title, ""), func() { m.do(ipc.Command{Op: ipc.OpPause, Minutes: p.minutes}) })
	}
	m.resume = systray.AddMenuItem("Resume now", "")
	onClick(m.resume, func() { m.do(ipc.Command{Op: ipc.OpPause}) })
	m.resume.Hide()
	systray.AddSeparator()
	m.include = systray.AddMenuItemCheckbox("Include: only listed use the exit node", "", false)
	onClick(m.include, func() { m.do(ipc.Command{Op: ipc.OpMode, Mode: rules.Include}) })
	m.exclude = systray.AddMenuItemCheckbox("Exclude: all but listed use the exit node", "", false)
	onClick(m.exclude, func() { m.do(ipc.Command{Op: ipc.OpMode, Mode: rules.Exclude}) })
	m.profile = systray.AddMenuItem("Profile", "")
	m.profile.Hide()
	systray.AddSeparator()
	settings := systray.AddMenuItem("Open sluice…", "")
	onClick(settings, func() { m.do(ipc.Command{Op: ipc.OpSettings}) })
	m.newer = systray.AddMenuItem("", "")
	onClick(m.newer, func() { m.do(ipc.Command{Op: ipc.OpSettings}) })
	m.newer.Hide()
	onClick(systray.AddMenuItem("Quit sluice", ""), quit)
}

func check(i *systray.MenuItem, on bool) {
	switch {
	case on && !i.Checked():
		i.Check()
	case !on && i.Checked():
		i.Uncheck()
	}
}

func (m *menu) update(s *ipc.State) {
	text, ok := s.Summary()
	m.status.SetTitle(text)
	systray.SetTooltip("sluice: " + text)

	detail := s.Problem
	if detail == "" {
		detail = s.SystemProxy.Error
	}
	if s.Enabled && s.Tailscale.Phase == tailnet.NoExit {
		detail = "Choose one in Tailscale to split traffic"
		if s.Tailscale.OffersExit {
			detail = "This computer offers itself as an exit node"
		}
	}
	if detail == "" && len(s.Warnings) > 0 {
		detail = s.Warnings[0].Title
	}
	m.detail.SetTitle(detail)
	show(m.detail, detail != "")
	if s.Update != nil {
		m.newer.SetTitle("Version " + s.Update.Version + " is available…")
	}
	show(m.newer, s.Update != nil)

	check(m.enabled, s.Enabled)
	show(m.pause, s.Enabled && s.PausedUntil == nil)
	show(m.resume, s.Enabled && s.PausedUntil != nil)
	m.showProfiles(s)
	check(m.include, s.Mode == rules.Include)
	check(m.exclude, s.Mode == rules.Exclude)

	m.setIcon(icon.Look{Open: s.Splitting(), Alert: !ok})
}

func show(i *systray.MenuItem, on bool) {
	if on {
		i.Show()
	} else {
		i.Hide()
	}
}

func (m *menu) showProfiles(s *ipc.State) {
	names := s.ProfileNames()
	show(m.profile, len(names) > 1)
	m.profile.SetTitle("Profile: " + s.Title())
	for i, n := range names {
		if i == len(m.profiles) {
			item := m.profile.AddSubMenuItemCheckbox("", "", false)
			m.profiles = append(m.profiles, item)
			onClick(item, func() {
				now := m.app.State(context.Background(), 0)
				if names := now.ProfileNames(); i < len(names) {
					m.do(ipc.Command{Op: ipc.OpProfile, Name: names[i]})
				}
			})
		}
		m.profiles[i].SetTitle(n)
		check(m.profiles[i], n == s.Title())
	}
	for i, item := range m.profiles {
		show(item, i < len(names))
	}
}

func (m *menu) setIcon(l icon.Look) {
	if runtime.GOOS == "darwin" {
		l.Color = icon.Black
	} else {
		switch {
		case l.Alert:
			l.Color = icon.Amber
		case l.Open:
			l.Color = icon.Teal
		default:
			l.Color = icon.Gray
		}
	}
	if l == m.icon {
		return
	}
	m.icon = l
	b := l.PNG(44)
	systray.SetTemplateIcon(b, b)
}
