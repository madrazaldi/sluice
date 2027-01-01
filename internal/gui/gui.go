// Package gui is the settings window, built with Shirei. It runs in its own
// process and talks to the main one through [ipc.Client].
package gui

import (
	"context"
	"os/exec"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/browser"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tunnel"

	shirei "go.hasen.dev/shirei"
	"go.hasen.dev/shirei/app"
	"go.hasen.dev/shirei/ext/darkmode"
	"go.hasen.dev/shirei/ext/window"

	. "go.hasen.dev/shirei"
	. "go.hasen.dev/shirei/widgets"
)

const (
	width, height = 600, 760
	margin        = 20
)

// backend is the part of ipc.Client the window uses.
type backend interface {
	State(ctx context.Context, rev uint64) (ipc.State, error)
	Do(ipc.Command) (ipc.State, error)
	Apps(context.Context) ([]string, error)
}

// view holds the window's state. Except for the backend, it belongs to the UI
// thread; other goroutines change it through shirei.Post.
type view struct {
	be   backend
	dark func() bool

	loaded bool
	s      ipc.State
	lost   string // why the main process is unreachable

	site, app       string // text being entered
	siteErr, appErr string
	err             string // any other failed command

	apps    []string // running programs
	country string   // bound to the selects
	city    string
	enabled bool
	mode    rules.Mode
}

// Run shows the window until the user closes it.
func Run(c *ipc.Client, icon []byte) {
	v := &view{be: c, dark: darkmode.OSDarkMode}
	go v.watch()
	preloadFonts()
	app.SetupWindow("sluice", width, height)
	app.SetupIconBytes(icon)
	window.SetMinSize(480, 520)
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
			shirei.Post(func() { v.lost = err.Error() })
			time.Sleep(time.Second)
			continue
		}
		rev = s.Rev
		shirei.Post(func() { v.lost = ""; v.set(s) })
	}
}

func (v *view) set(s ipc.State) {
	if !v.loaded {
		v.loaded = true
		v.refreshApps()
	}
	v.s = s
	v.enabled, v.mode, v.country, v.city = s.Enabled, s.Mode, s.Exit.Country, s.Exit.City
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

func (v *view) refreshApps() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if apps, err := v.be.Apps(ctx); err == nil {
			shirei.Post(func() { v.apps = apps })
		}
	}()
}

func (v *view) frame() {
	SetDarkMode(v.dark())
	ModAttrs(UseSurface(SurfaceCanvas))
	Container(Attrs(Viewport, Pad(margin), Gap(18)), func() {
		ScrollOnInput()
		ScrollBars()
		if !v.loaded {
			if v.lost != "" {
				notice(ToneDanger, IcoCircleAlert, "Cannot reach sluice", v.lost)
			} else {
				Label("Connecting to sluice…", MutedText)
			}
			return
		}
		v.header()
		v.notices()
		for _, section := range []func(){v.location, v.modePicker, v.sites, v.appList} {
			Container(Attrs(Expand, MaxWidth(contentWidth()), Gap(8)), section)
		}
		v.footer()
	})
}

func (v *view) header() {
	text, ok := v.s.Summary()
	Container(Attrs(Row, Expand, CrossMid, Gap(12)), func() {
		tone, icon := ToneNeutral, IcoShieldOff
		switch {
		case !ok:
			tone, icon = ToneWarning, IcoShieldAlert
		case v.s.Enabled:
			tone, icon = ToneSuccess, IcoShieldCheck
		}
		Container(Attrs(UseTone(tone), Corners(10), Pad(9)), func() { Icon(icon, FontSize(22)) })
		Container(Attrs(Gap(2), Grow(1)), func() {
			Label(text, FontSize(17), FontWeight(WeightSemibold))
			if v.s.Enabled && v.s.Tunnel.ExitIP != "" {
				Label("Exit address "+v.s.Tunnel.ExitIP+" · "+v.s.Tunnel.Server, FontSize(12), MutedText)
			} else {
				Label("Split tunneling through Mullvad", FontSize(12), MutedText)
			}
		})
		was := v.enabled
		NextAccessName("enabled")
		NextAccessLabel("Split tunneling")
		ToggleSwitch(&v.enabled)
		if v.enabled != was {
			v.do(ipc.Command{Op: ipc.OpEnable, Enabled: v.enabled}, v.setErr)
		}
	})
}

func notice(tone ToneRole, icon IconGlyph, title, text string) {
	noticeWith(tone, icon, title, text, "", nil)
}

// contentWidth is the width between the window's margins. Shirei wraps text only
// at an explicit maximum width.
func contentWidth() float32 { return GetHost().WindowSize[0] - 2*margin }

func noticeWith(tone ToneRole, icon IconGlyph, title, text, button string, fn func()) {
	Container(Attrs(UseTone(tone), Expand, Row, Gap(10), Pad(12), Corners(8), BorderWidth(1)), func() {
		Icon(icon, FontSize(16))
		Container(Attrs(Gap(6), Grow(1), MaxWidth(contentWidth()-60)), func() {
			Label(title, FontWeight(WeightSemibold))
			Label(text, FontSize(12))
			if button != "" {
				NextAccessName("notice_action")
				if CtrlButton(NoIcon, button, true) {
					fn()
				}
			}
		})
	})
}

func (v *view) open(url string) func() {
	return func() {
		if err := browser.Open(url); err != nil {
			v.err = err.Error()
		}
	}
}

func (v *view) notices() {
	t := v.s.Tunnel
	switch t.Phase {
	case tunnel.NeedsLogin:
		text := "sluice joins your tailnet as a device of its own, next to the Tailscale app."
		if v.s.SystemProxy.Active {
			text += " Traffic is blocked until you do; if the sign-in page does not load, turn split tunneling off first."
		}
		if t.AuthURL == "" {
			notice(ToneWarning, IcoLogIn, "Preparing sign-in…", text)
		} else {
			noticeWith(ToneWarning, IcoLogIn, "Sign in to Tailscale", text, "Open sign-in page", v.open(t.AuthURL))
		}
	case tunnel.NeedsApproval:
		noticeWith(ToneWarning, IcoLogIn, "Waiting for approval",
			"Your tailnet requires an admin to approve new devices.", "Open admin console", v.open(ipc.MachinesURL))
	case tunnel.NoMullvad:
		noticeWith(ToneWarning, IcoShieldAlert, "This device has no Mullvad access",
			"An admin needs to add \""+t.Node+"\" to Mullvad VPN in the general settings of the Tailscale admin console, "+
				"or give it the \"mullvad\" node attribute in the policy file. Each device uses a Mullvad device slot.",
			"Show instructions", v.open(ipc.MullvadHelpURL))
	case tunnel.Connecting:
		if t.Error != "" && v.s.Enabled {
			notice(ToneWarning, IcoCircleAlert, "Connecting to "+t.Server, t.Error+". Tunneled traffic is blocked meanwhile.")
		}
	case tunnel.Starting:
		if t.Error != "" {
			notice(ToneWarning, IcoCircleAlert, "Tailscale is starting", t.Error)
		}
	}
	if v.s.Enabled && v.s.SystemProxy.Error != "" {
		notice(ToneDanger, IcoCircleAlert, "The system proxy settings could not be changed", v.s.SystemProxy.Error)
	}
	if v.lost != "" {
		notice(ToneDanger, IcoCircleAlert, "Cannot reach sluice", v.lost)
	}
	if v.err != "" {
		notice(ToneDanger, IcoCircleAlert, "That did not work", v.err)
	}
}

func heading(title, hint string) {
	Container(Attrs(Gap(2), Expand), func() {
		Label(title, FontWeight(WeightSemibold))
		if hint != "" {
			Label(hint, FontSize(12), MutedText)
		}
	})
}

func (v *view) location() {
	countries := []SelectOption[string]{{Value: "", Label: "Automatic (nearest)"}}
	cities := []SelectOption[string]{{Value: "", Label: "Any city"}}
	known := v.country == ""
	for _, l := range v.s.Locations {
		countries = append(countries, SelectOption[string]{Value: l.Code, Label: l.Name})
		if l.Code == v.country {
			known = true
			for _, c := range l.Cities {
				cities = append(cities, SelectOption[string]{Value: c.Code, Label: c.Name})
			}
		}
	}
	if !known {
		countries = append(countries, SelectOption[string]{Value: v.country, Label: v.country})
	}
	heading("Exit location", "")
	Container(Attrs(Row, Expand, Gap(10)), func() {
		half := Attrs(Grow(1), ExtrinsicWidth)
		Container(half, func() {
			NextAccessName("country")
			if SelectExt(&v.country, countries, SelectAttrs{Expand: true, Filterable: true}) {
				v.city = ""
				v.setExit()
			}
		})
		Container(half, func() {
			NextAccessName("city")
			if SelectExt(&v.city, cities, SelectAttrs{Expand: true, Filterable: true, Disabled: v.country == ""}) {
				v.setExit()
			}
		})
	})
}

func (v *view) setExit() {
	v.do(ipc.Command{Op: ipc.OpExit, Exit: config.Exit{Country: v.country, City: v.city}}, v.setErr)
}

func (v *view) modePicker() {
	heading("Mode", "")
	attrs := DefaultSegmentedControlAttrs()
	attrs.Expand = true
	NextAccessName("mode")
	if SegmentedControlExt(&v.mode, attrs, func() {
		SegmentedCell("Include", rules.Include)
		SegmentedCell("Exclude", rules.Exclude)
	}) && v.mode != v.s.Mode {
		v.site, v.app, v.siteErr, v.appErr = "", "", "", ""
		v.do(ipc.Command{Op: ipc.OpMode, Mode: v.mode}, v.setErr)
	}
	text := "Only the sites and apps below go through Mullvad. Everything else connects directly."
	if v.mode == rules.Exclude {
		text = "Everything goes through Mullvad. Only the sites and apps below connect directly."
	}
	Label(text, FontSize(12), MutedText)
}

// add submits what was typed or picked; buf keeps the text if it was invalid.
func (v *view) add(kind, value string, buf, errText *string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	v.do(ipc.Command{Op: ipc.OpAdd, Mode: v.s.Mode, Kind: kind, Value: value}, func(err string) {
		*errText = err
		if err == "" {
			*buf = ""
		}
	})
}

func (v *view) entry(kind, name, placeholder string, buf, errText *string, extra func()) {
	Container(Attrs(Row, Expand, Gap(8)), func() {
		attrs := DefaultTextInputAttrs()
		attrs.Placeholder = placeholder
		attrs.NoAutoFocus = true
		attrs.Error = *errText
		submit := false
		Container(Attrs(Grow(1)), func() {
			NextAccessName(name)
			TextInputExt(buf, attrs)
			submit = HasFocusWithin() && GetFrameInput().Key == KeyEnter
		})
		NextAccessName(name + "_add")
		NextButtonDisabled(strings.TrimSpace(*buf) == "")
		if Button(IcoPlus, "Add") || submit {
			v.add(kind, *buf, buf, errText)
		}
		if extra != nil {
			extra()
		}
	})
}

func (v *view) list(kind string, items []string, icon IconGlyph, empty string, show func(string) (title, sub string)) {
	Container(Attrs(UseSurface(SurfacePanel), Expand, Corners(8), BorderWidth(1)), func() {
		if len(items) == 0 {
			Container(Attrs(Pad(12)), func() { Label(empty, FontSize(12), MutedText) })
			return
		}
		for n, item := range items {
			if n > 0 {
				HDivider()
			}
			ContainerWithKey(kind+item, Attrs(Row, Expand, CrossMid, Gap(10), Pad2(6, 12)), func() {
				Icon(icon, FontSize(14), MutedText)
				title, sub := show(item)
				Container(Attrs(Grow(1), Gap(1)), func() {
					Label(title)
					if sub != "" {
						Label(sub, FontSize(11), MutedText, MaxLines(1), TextEllipsis())
					}
				})
				NextAccessName("remove")
				NextAccessLabel("Remove " + title)
				NextButtonType(ButtonGhost)
				if CtrlButton(IcoTrash2, "", true) {
					v.do(ipc.Command{Op: ipc.OpRemove, Mode: v.s.Mode, Kind: kind, Value: item}, v.setErr)
				}
			})
		}
	})
}

func (v *view) sites() {
	heading("Sites", "Domains include their subdomains. IP addresses and ranges work too.")
	v.entry(ipc.KindSite, "site", "example.com or 203.0.113.0/24", &v.site, &v.siteErr, nil)
	v.list(ipc.KindSite, v.s.List().Sites, IcoGlobe, "No sites yet.", func(s string) (string, string) {
		switch {
		case strings.HasPrefix(s, "*."):
			return s, "subdomains only"
		case strings.HasPrefix(s, "="):
			return s[1:], "exactly this name"
		}
		return s, ""
	})
}

// appTitle splits an app rule into a name and the path that explains it.
func appTitle(p string) (string, string) {
	if !strings.HasPrefix(p, "/") {
		return p, "any program with this name"
	}
	return strings.TrimSuffix(path.Base(p), ".app"), p
}

func (v *view) appList() {
	apps := v.s.List().Apps
	heading("Apps", "For apps that follow the system proxy settings, like browsers. Use \"sluice run\" for others.")
	v.entry(ipc.KindApp, "app", "Program name or path", &v.app, &v.appErr, func() {
		options := []SelectOption[string]{}
		for _, p := range v.apps {
			if !slices.Contains(apps, p) {
				title, _ := appTitle(p)
				options = append(options, SelectOption[string]{Value: p, Label: title})
			}
		}
		picked := ""
		NextAccessName("running")
		if SelectExt(&picked, options, SelectAttrs{
			Placeholder: "Running…", MinWidth: 110, Filterable: true, Disabled: len(options) == 0,
		}) {
			v.add(ipc.KindApp, picked, &v.app, &v.appErr)
		}
	})
	v.list(ipc.KindApp, apps, IcoAppWindow, "No apps yet.", appTitle)
}

func (v *view) footer() {
	sp := v.s.SystemProxy
	text := "Proxy for manual setup: " + v.s.ProxyAddr + " (HTTP and SOCKS5)"
	if sp.Active {
		text = "System proxy settings are managed by sluice · " + v.s.ProxyAddr
	}
	Label(text, FontSize(11), SubtleText)
}
