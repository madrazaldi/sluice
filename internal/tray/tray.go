//go:build linux || (darwin && cgo)

// Package tray shows the menu bar item (macOS) or system tray icon (Linux).
package tray

import (
	"context"
	"log"
	"reflect"
	"runtime"

	"fyne.io/systray"
	"github.com/madrazaldi/sluice/internal/app"
	"github.com/madrazaldi/sluice/internal/browser"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tunnel"
)

// Available reports whether this build has a tray.
const Available = true

type menu struct {
	app *app.App

	status, detail, action *systray.MenuItem
	enabled                *systray.MenuItem
	include, exclude       *systray.MenuItem
	exit                   *systray.MenuItem
	exits                  map[config.Exit]*systray.MenuItem
	countries              []*systray.MenuItem // direct children of exit
	locations              []tunnel.Location

	actionURL string
	icon      look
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
	m.action = systray.AddMenuItem("", "")
	m.action.Hide()
	onClick(m.action, func() {
		if err := browser.Open(m.actionURL); err != nil {
			log.Print(err)
		}
	})
	systray.AddSeparator()
	m.enabled = systray.AddMenuItemCheckbox("Split tunneling on", "", false)
	onClick(m.enabled, func() { m.do(ipc.Command{Op: ipc.OpEnable, Enabled: !m.enabled.Checked()}) })
	systray.AddSeparator()
	m.include = systray.AddMenuItemCheckbox("Include: only listed use Mullvad", "", false)
	onClick(m.include, func() { m.do(ipc.Command{Op: ipc.OpMode, Mode: rules.Include}) })
	m.exclude = systray.AddMenuItemCheckbox("Exclude: all but listed use Mullvad", "", false)
	onClick(m.exclude, func() { m.do(ipc.Command{Op: ipc.OpMode, Mode: rules.Exclude}) })
	m.exit = systray.AddMenuItem("Exit location", "")
	m.addExit(m.exit, "Automatic (nearest)", config.Exit{})
	systray.AddSeparator()
	settings := systray.AddMenuItem("Edit apps and sites…", "")
	onClick(settings, func() { m.do(ipc.Command{Op: ipc.OpSettings}) })
	onClick(systray.AddMenuItem("Quit sluice", ""), quit)
}

func (m *menu) addExit(parent *systray.MenuItem, title string, e config.Exit) *systray.MenuItem {
	i := parent.AddSubMenuItemCheckbox(title, "", false)
	onClick(i, func() { m.do(ipc.Command{Op: ipc.OpExit, Exit: e}) })
	if m.exits == nil {
		m.exits = map[config.Exit]*systray.MenuItem{}
	}
	m.exits[e] = i
	return i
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

	if s.Enabled && s.Tunnel.ExitIP != "" {
		m.detail.SetTitle(s.Tunnel.Country + " · " + s.Tunnel.ExitIP)
		m.detail.Show()
	} else {
		m.detail.Hide()
	}

	switch s.Tunnel.Phase {
	case tunnel.NeedsLogin:
		m.setAction("Sign in to Tailscale…", s.Tunnel.AuthURL)
	case tunnel.NoMullvad:
		m.setAction("How to get Mullvad access…", ipc.MullvadHelpURL)
	case tunnel.NeedsApproval:
		m.setAction("Approve device…", ipc.MachinesURL)
	default:
		m.setAction("", "")
	}

	check(m.enabled, s.Enabled)
	check(m.include, s.Mode == rules.Include)
	check(m.exclude, s.Mode == rules.Exclude)

	// Servers come and go, but the set of locations rarely changes. An empty
	// list only means that we are not connected right now.
	if len(s.Locations) > 0 && !reflect.DeepEqual(s.Locations, m.locations) {
		m.rebuildExits(s.Locations)
	}
	for e, i := range m.exits {
		check(i, e == s.Exit)
	}
	m.setIcon(look{open: s.Enabled, alert: !ok})
}

func (m *menu) setAction(title, url string) {
	m.actionURL = url
	if url == "" {
		m.action.Hide()
		return
	}
	m.action.SetTitle(title)
	m.action.Show()
}

func (m *menu) rebuildExits(locations []tunnel.Location) {
	for _, i := range m.countries {
		i.Remove() // with its children
	}
	m.countries = nil
	m.exits = map[config.Exit]*systray.MenuItem{{}: m.exits[config.Exit{}]}
	for _, l := range locations {
		if len(l.Cities) == 1 {
			i := m.addExit(m.exit, l.Name+" · "+l.Cities[0].Name, config.Exit{Country: l.Code})
			m.countries = append(m.countries, i)
			continue
		}
		// Parents of submenus cannot be clicked on macOS, hence "Any city".
		parent := m.exit.AddSubMenuItem(l.Name, "")
		m.addExit(parent, "Any city", config.Exit{Country: l.Code})
		for _, c := range l.Cities {
			m.addExit(parent, c.Name, config.Exit{Country: l.Code, City: c.Code})
		}
		m.countries = append(m.countries, parent)
	}
	m.locations = locations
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
