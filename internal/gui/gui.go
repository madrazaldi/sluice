// Package gui is the settings window, built with Shirei. It runs in its own
// process and talks to the main one through [ipc.Client].
package gui

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/apps"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/proxy"

	shirei "go.hasen.dev/shirei"
	"go.hasen.dev/shirei/app"
	"go.hasen.dev/shirei/ext/darkmode"
	"go.hasen.dev/shirei/ext/window"

	. "go.hasen.dev/shirei"
	. "go.hasen.dev/shirei/widgets"
)

const (
	width, height = 860, 720
	navWidth      = 168
	margin        = 20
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

type page int

const (
	overview page = iota
	ruleList
	activity
	settings
)

// view holds the window's state. Except for the backend, it belongs to the UI
// thread; other goroutines change it through shirei.Post.
type view struct {
	be   backend
	dark func() bool

	loaded bool
	s      ipc.State
	lost   string // why the main process is unreachable
	err    string // a failed command
	page   page
	wide   float32 // the width of the page's content

	enabled bool // bound to the switch

	// Settings are sent as a whole, so each change waits for the previous one.
	changes  []settingsChange
	changing bool

	overviewPage
	rulesPage
	activityPage
	settingsPage
}

type settingsChange struct {
	apply func(*config.Settings)
	done  func(err string)
}

// Run shows the window until the user closes it.
func Run(c *ipc.Client, icon []byte) {
	v := newView(c, darkmode.OSDarkMode)
	go v.watch()
	preloadFonts()
	app.SetupWindow("sluice", width, height)
	app.SetupIconBytes(icon)
	window.SetMinSize(640, 520)
	app.SetupDrive()
	app.Run(v.frame)
}

// preloadFonts loads the default UI font up front. Shirei finds fonts by scanning
// the system in the background, which leaves the window without text for about a
// second on Linux distributions whose font paths it does not know.
func preloadFonts() {
	if runtime.GOOS != "linux" {
		return
	}
	var files []string
	for _, weight := range []string{"regular", "semibold"} {
		if out, err := exec.Command("fc-match", "-f", "%{file}", "sans:"+weight).Output(); err == nil && len(out) > 0 {
			files = append(files, string(out))
		}
	}
	UseFontFiles(files...)
}

func (v *view) watch() {
	var rev uint64
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		s, err := v.be.State(ctx, rev)
		cancel()
		if err != nil {
			rev = 0
			shirei.Post(func() { v.lost, v.s.Rev = err.Error(), 0 }) // it may be another process next
			time.Sleep(time.Second)
			continue
		}
		rev = s.Rev
		shirei.Post(func() { v.lost = ""; v.set(s) })
	}
}

func newView(be backend, dark func() bool) *view {
	v := &view{be: be, dark: dark}
	v.icons = map[string]ImageId{}
	v.known = map[string]apps.App{}
	return v
}

func (v *view) set(s ipc.State) {
	if !v.loaded {
		v.loaded = true
		v.loadSettings(&s)
	}
	if s.Rev >= v.s.Rev { // otherwise a late reply
		if s.Mode != v.s.Mode || s.Config.Profile.Name != v.s.Config.Profile.Name {
			v.editing = nil // it belongs to another list
		}
		v.s = s
		v.hints = nil
	}
	v.enabled = v.s.Enabled
	if !v.switching {
		v.mode = v.s.Mode
	}
}

// do runs a command without blocking the UI. done gets the error text, or "".
func (v *view) do(c ipc.Command, done func(err string)) {
	go func() {
		s, err := v.be.Do(c)
		shirei.Post(func() {
			if err != nil {
				v.set(v.s) // revert the controls
				done(err.Error())
				return
			}
			v.set(s)
			done("")
		})
	}()
}

func (v *view) setErr(s string) { v.err = s }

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

func (v *view) frame() {
	SetDarkMode(v.dark())
	ModAttrs(UseSurface(SurfaceCanvas), Row)
	v.wide = min(GetHost().WindowSize[0]-navWidth-2*margin, 760)
	if !v.loaded {
		Container(Attrs(Pad(margin), MaxWidth(GetHost().WindowSize[0])), func() {
			if v.lost != "" {
				v.notice(ToneDanger, IcoCircleAlert, "Cannot reach sluice", v.lost, nil)
			} else {
				Label("Connecting to sluice…", MutedText)
			}
		})
		return
	}
	v.nav()
	title, show := "", v.overview
	switch v.page {
	case ruleList:
		title, show = "Rules", v.rules
	case activity:
		title, show = "Activity", v.activity
	case settings:
		title, show = "Settings", v.settings
	}
	// The activity list scrolls by itself.
	scroll := v.page != activity
	ContainerWithKey(v.page, Attrs(Viewport, Grow(1), Expand, Pad(margin), Gap(16)), func() {
		if scroll {
			ScrollOnInput()
			ScrollBars()
		}
		if title != "" {
			Label(title, FontSize(20), FontWeight(WeightSemibold))
		}
		if v.lost != "" {
			v.notice(ToneDanger, IcoCircleAlert, "Cannot reach sluice", v.lost, nil)
		}
		if v.err != "" {
			v.notice(ToneDanger, IcoCircleAlert, "That did not work", v.err, func() {
				if action("dismiss", "Dismiss") {
					v.err = ""
				}
			})
		}
		show()
	})
}

func (v *view) nav() {
	NavListExt(NavListAttrs{Width: navWidth, Footer: v.profilePicker}, func() {
		for _, n := range []struct {
			page page
			icon IconGlyph
			name string
		}{{overview, IcoShieldCheck, "Overview"}, {ruleList, IcoList, "Rules"}, {activity, IcoActivity, "Activity"}, {settings, IcoSettings, "Settings"}} {
			NextAccessName("nav-" + strings.ToLower(n.name))
			if NavItem(n.page, n.icon, n.name, v.page == n.page) && v.page != n.page {
				v.page, v.err = n.page, ""
			}
		}
	})
}

// profilePicker switches between profiles, once there is more than one.
func (v *view) profilePicker() {
	names := v.s.ProfileNames()
	if len(names) < 2 {
		return
	}
	Container(Attrs(Pad(10), Gap(4), Expand), func() {
		Label("Profile", FontSize(11), MutedText)
		options := []SelectOption[string]{}
		for _, n := range names {
			options = append(options, SelectOption[string]{Value: n, Label: n})
		}
		name := v.s.Title()
		NextAccessName("profile")
		if SelectExt(&name, options, SelectAttrs{Width: navWidth - 44}) && name != v.s.Title() {
			v.run(ipc.Command{Op: ipc.OpProfile, Name: name})
		}
	})
}

// The building blocks of all pages follow. Shirei wraps text only at an
// explicit maximum width.

func (v *view) notice(tone ToneRole, icon IconGlyph, title, text string, extra func()) {
	Container(Attrs(UseTone(tone), Expand, MaxWidth(v.wide), Row, Gap(10), Pad(12), Corners(8), BorderWidth(1)), func() {
		Icon(icon, FontSize(16))
		Container(Attrs(Gap(6), Grow(1), MaxWidth(v.wide-60)), func() {
			Label(title, FontWeight(WeightSemibold))
			if text != "" {
				Label(text, FontSize(12))
			}
			if extra != nil {
				Container(Attrs(Row, Gap(8)), extra)
			}
		})
	})
}

// section is a titled card. Without rows it is just the title.
func (v *view) section(title, hint string, body func()) {
	Container(Attrs(Gap(8), Expand, MaxWidth(v.wide)), func() {
		Container(Attrs(Gap(2), Expand), func() {
			Label(title, FontWeight(WeightSemibold))
			if hint != "" {
				Label(hint, FontSize(12), MutedText)
			}
		})
		if body != nil {
			v.card(body)
		}
	})
}

func (v *view) card(body func()) {
	Container(Attrs(UseSurface(SurfacePanel), Expand, MaxWidth(v.wide), Corners(8), BorderWidth(1)), body)
}

// field is a row in a card: text on the left, a control on the right.
func (v *view) field(title, hint string, control func()) { v.fieldWith(240, title, hint, control) }

// fieldWith is field for a control that needs the given width.
func (v *view) fieldWith(room float32, title, hint string, control func()) {
	Container(Attrs(Row, Expand, CrossMid, Gap(12), Pad2(10, 12)), func() {
		Container(Attrs(Grow(1), Gap(2), MaxWidth(v.wide-room)), func() {
			Label(title)
			if hint != "" {
				Label(hint, FontSize(11), MutedText)
			}
		})
		if control != nil {
			control()
		}
	})
}

// toggle is a field with a switch.
func (v *view) toggle(name, title, hint string, on bool, change func(bool)) {
	v.fieldWith(90, title, hint, func() {
		now := on
		NextAccessName(name)
		NextAccessLabel(title)
		ToggleSwitch(&now)
		if now != on {
			change(now)
		}
	})
}

func action(name, label string) bool {
	NextAccessName(name)
	return CtrlButton(NoIcon, label, true)
}

func iconAction(name, label string, icon IconGlyph) bool {
	NextAccessName(name)
	NextAccessLabel(label)
	NextButtonType(ButtonGhost)
	clicked := CtrlButton(icon, "", true)
	return clicked
}

// split lays out two parts next to each other, or below each other in a narrow
// window.
func (v *view) split(first, second func()) {
	if v.wide < 560 {
		Container(Attrs(Row, Expand, Gap(8)), first)
		Container(Attrs(Row, Expand, Gap(8)), second)
		return
	}
	Container(Attrs(Row, Expand, Gap(8)), func() { first(); second() })
}

func input(name, placeholder, errText string, buf *string) (enter bool) {
	attrs := DefaultTextInputAttrs()
	attrs.Placeholder, attrs.Error, attrs.NoAutoFocus, attrs.MinWidth = placeholder, errText, true, 90
	Container(Attrs(Grow(1)), func() {
		NextAccessName(name)
		TextInputExt(buf, attrs)
		enter = HasFocusWithin() && GetFrameInput().Key == KeyEnter
	})
	return enter
}

// confirm asks before something happens, and reports the answer once.
func confirm(open *bool, title, text, label string) bool {
	return ConfirmDialogExt(open, title, "", DialogAttrs{Tone: ToneWarning, ConfirmLabel: label, Content: func() {
		Container(Attrs(MaxWidth(300)), func() { Label(text, FontSize(12), MutedText) })
	}})
}

// every asks for another frame after d and reports whether d has passed since
// *last, which it then updates.
func every(d time.Duration, last *time.Time) bool {
	RequestNextFrameAfter(d)
	if time.Since(*last) < d-50*time.Millisecond {
		return false
	}
	*last = time.Now()
	return true
}
