// Package gui is the settings window, built with Fyne. It runs in its own
// process and talks to the main one through [ipc.Client].
package gui

import (
	"context"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	appicon "github.com/madrazaldi/sluice/internal/icon"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/proxy"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
)

// id is the name of sluice.desktop, by which desktops find the window's icon.
const id = "sluice"

var logo = fyne.NewStaticResource("sluice.png", appicon.App(256))

const (
	width, height       = 980, 760
	minWidth, minHeight = 640, 520
)

// backend is the part of ipc.Client the window uses.
type backend interface {
	State(ctx context.Context, rev uint64) (ipc.State, error)
	Do(ipc.Command) (ipc.State, error)
	Apps(context.Context) (ipc.Apps, error)
	Activity(context.Context) ([]proxy.Entry, error)
	Test(ctx context.Context, target, app string, try bool) (ipc.Route, error)
	Doctor(context.Context) ([]ipc.Check, error)
}

// page is one of the window's pages. All are built at the start; render makes
// one show the current state, and runs whenever that changes while it is open.
type page interface {
	build() fyne.CanvasObject
	render()
}

// view holds the window's state. Except for the backend, it belongs to the UI
// thread; other goroutines change it through post.
type view struct {
	be   backend
	win  fyne.Window
	post func(func())

	loaded bool
	s      ipc.State
	lost   string // why the main process is unreachable
	err    string // a failed command

	// Settings are sent as a whole, so each change waits for the previous one.
	changes  []settingsChange
	changing bool

	*shell
	programs
	overview *overviewPage
	rules    *rulesPage
	activity *activityPage
	settings *settingsPage
}

type settingsChange struct {
	apply func(*config.Settings)
	done  func(err string)
}

// Run shows the window until the user closes it.
func Run(c *ipc.Client) {
	a := app.NewWithID(id)
	a.Settings().SetTheme(look{})
	a.SetIcon(logo)
	w := a.NewWindow("sluice")
	v := newView(c, w, fyne.Do)
	w.Resize(fyne.NewSize(width, height))
	a.Lifecycle().SetOnStarted(func() {
		go v.watch()
		go v.tick()
	})
	w.ShowAndRun()
}

func (v *view) watch() {
	var rev uint64
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		s, err := v.be.State(ctx, rev)
		cancel()
		if err != nil {
			rev = 0
			v.post(func() {
				v.s.Rev = 0 // it may be another process next
				if v.lost != err.Error() {
					v.lost = err.Error()
					v.render()
				}
			})
			time.Sleep(time.Second)
			continue
		}
		if s.Rev == rev {
			continue // nothing changed for a while
		}
		rev = s.Rev
		v.post(func() { v.lost = ""; v.set(s) })
	}
}

// tick keeps what is on screen current.
func (v *view) tick() {
	for n := 0; ; n++ {
		v.post(func() {
			if v.loaded && n%15 == 0 {
				v.refreshApps()
			}
			if v.open == v.activity {
				v.activity.refresh()
			}
		})
		time.Sleep(time.Second)
	}
}

func newView(be backend, w fyne.Window, post func(func())) *view {
	v := &view{be: be, win: w, post: post}
	v.overview, v.rules = &overviewPage{view: v}, &rulesPage{view: v}
	v.activity, v.settings = &activityPage{view: v}, &settingsPage{view: v}
	v.shell = newShell(v)
	w.SetPadded(false)
	w.SetContent(container.New(windowLayout{}, v.shell.root))
	w.SetOnDropped(v.rules.dropped)
	w.Canvas().SetOnTypedKey(func(k *fyne.KeyEvent) {
		if k.Name == fyne.KeyEscape {
			v.closeDialog()
		}
	})
	v.show(v.overview)
	return v
}

// windowLayout sets the smallest size of the window.
type windowLayout struct{}

func (windowLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.NewSize(minWidth, minHeight) }
func (windowLayout) Layout(objs []fyne.CanvasObject, s fyne.Size) {
	objs[0].Resize(s)
}

func (v *view) set(s ipc.State) {
	first := !v.loaded
	v.loaded = true
	if s.Rev >= v.s.Rev { // otherwise a late reply
		if s.Mode != v.s.Mode || s.Title() != v.s.Title() {
			v.listChanged()
		}
		rerouted := routing(&s) != routing(&v.s)
		v.s = s
		if rerouted {
			v.overview.outdated()
		}
		if !s.History {
			v.activity.forget()
		}
	}
	if first {
		v.settings.load()
		v.refreshApps()
	}
	v.render()
}

// do runs a command without blocking the UI. done gets the error text, or "".
func (v *view) do(c ipc.Command, done func(err string)) {
	if v.lost != "" {
		done(v.lost)
		return
	}
	go func() {
		s, err := v.be.Do(c)
		v.post(func() {
			if err != nil {
				done(err.Error())
				v.render() // revert the controls
				return
			}
			v.set(s)
			done("")
		})
	}()
}

func (v *view) setErr(s string) {
	if v.err != s {
		v.err = s
		v.render()
	}
}

// run is do for commands whose failure is shown at the top.
func (v *view) run(c ipc.Command) { v.do(c, v.setErr) }

// configure changes the settings.
func (v *view) configure(change func(*config.Settings)) { v.configureThen(change, v.setErr) }

// configureThen is configure with its own handling of the error text, or "".
func (v *view) configureThen(change func(*config.Settings), done func(err string)) {
	v.changes = append(v.changes, settingsChange{change, done})
	if !v.changing {
		v.nextChange()
	}
}

func (v *view) nextChange() {
	if v.changing = len(v.changes) > 0; !v.changing {
		return
	}
	c := v.changes[0]
	v.changes = v.changes[1:]
	cfg := v.s.Config.Clone()
	c.apply(&cfg.Settings)
	v.do(ipc.Command{Op: ipc.OpConfigure, Settings: &cfg.Settings}, func(err string) {
		c.done(err)
		v.nextChange()
	})
}
