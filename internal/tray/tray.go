//go:build linux || (darwin && cgo)

// Package tray shows the menu bar item (macOS) or system tray icon (Linux).
package tray

import (
	"context"
	"log"
	"runtime"

	"fyne.io/systray"
	"github.com/madrazaldi/sluice/internal/app"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tailnet"
)

// Available reports whether this build has a tray.
const Available = true

type menu struct {
	app *app.App

	status, detail   *systray.MenuItem
	enabled          *systray.MenuItem
	include, exclude *systray.MenuItem

	icon look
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
	m.setIcon(look{})
	m.status = systray.AddMenuItem("Starting…", "")
	m.status.Disable()
	m.detail = systray.AddMenuItem("", "")
	m.detail.Disable()
	m.detail.Hide()
	systray.AddSeparator()
	m.enabled = systray.AddMenuItemCheckbox("Split tunneling on", "", false)
	onClick(m.enabled, func() { m.do(ipc.Command{Op: ipc.OpEnable, Enabled: !m.enabled.Checked()}) })
	systray.AddSeparator()
	m.include = systray.AddMenuItemCheckbox("Include: only listed use the exit node", "", false)
	onClick(m.include, func() { m.do(ipc.Command{Op: ipc.OpMode, Mode: rules.Include}) })
	m.exclude = systray.AddMenuItemCheckbox("Exclude: all but listed use the exit node", "", false)
	onClick(m.exclude, func() { m.do(ipc.Command{Op: ipc.OpMode, Mode: rules.Exclude}) })
	systray.AddSeparator()
	settings := systray.AddMenuItem("Edit apps and sites…", "")
	onClick(settings, func() { m.do(ipc.Command{Op: ipc.OpSettings}) })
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
	m.detail.SetTitle(detail)
	if detail != "" {
		m.detail.Show()
	} else {
		m.detail.Hide()
	}

	check(m.enabled, s.Enabled)
	check(m.include, s.Mode == rules.Include)
	check(m.exclude, s.Mode == rules.Exclude)

	m.setIcon(look{open: s.Splitting(), alert: !ok})
}

func (m *menu) setIcon(l look) {
	if runtime.GOOS == "darwin" {
		l.c = black
	} else {
		switch {
		case l.alert:
			l.c = amber
		case l.open:
			l.c = teal
		default:
			l.c = gray
		}
	}
	if l == m.icon {
		return
	}
	m.icon = l
	b := l.png(44)
	systray.SetTemplateIcon(b, b)
}
