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

	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tailnet"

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
	enabled bool     // bound to the controls
	mode    rules.Mode
	// switching is set while a mode change is pending. Edits wait for it, or
	// they would end up in the list of the other mode.
	switching bool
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
	v.enabled = s.Enabled
	if !v.switching {
		v.mode = s.Mode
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
		for _, section := range []func(){v.modePicker, v.sites, v.appList} {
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
		case v.s.Splitting():
			tone, icon = ToneSuccess, IcoShieldCheck
		}
		Container(Attrs(UseTone(tone), Corners(10), Pad(9)), func() { Icon(icon, FontSize(22)) })
		Container(Attrs(Gap(2), Grow(1)), func() {
			Label(text, FontSize(17), FontWeight(WeightSemibold))
			sub := "Split tunneling for Tailscale exit nodes"
			if t := v.s.Tailscale; v.s.Splitting() {
				sub = "Exit node: " + t.Exit
				if t.Country != "" {
					sub += " · " + t.City + ", " + t.Country
				}
			}
			Label(sub, FontSize(12), MutedText)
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

// contentWidth is the width between the window's margins. Shirei wraps text only
// at an explicit maximum width.
func contentWidth() float32 { return GetHost().WindowSize[0] - 2*margin }

func notice(tone ToneRole, icon IconGlyph, title, text string) {
	Container(Attrs(UseTone(tone), Expand, Row, Gap(10), Pad(12), Corners(8), BorderWidth(1)), func() {
		Icon(icon, FontSize(16))
		Container(Attrs(Gap(6), Grow(1), MaxWidth(contentWidth()-60)), func() {
			Label(title, FontWeight(WeightSemibold))
			Label(text, FontSize(12))
		})
	})
}

func (v *view) notices() {
	switch t := v.s.Tailscale; {
	case t.Phase == tailnet.Unavailable:
		notice(ToneWarning, IcoCircleAlert, "Cannot reach Tailscale",
			"sluice works together with the Tailscale app. Install or start it, and connect.")
	case !v.s.Enabled:
	case t.Phase == tailnet.NoExit && t.OffersExit:
		notice(ToneNeutral, IcoInfo, "This computer offers itself as an exit node",
			"Tailscale does not let it use another exit node at the same time. To use one, stop offering this computer first.")
	case t.Phase == tailnet.NoExit, t.Phase == tailnet.Disconnected:
		notice(ToneNeutral, IcoInfo, "Nothing to split right now",
			"Choose an exit node in Tailscale, such as a Mullvad location. Your lists apply as soon as it is on.")
	case t.Offline:
		notice(ToneWarning, IcoCircleAlert, "The exit node is not responding",
			"Choose another one in Tailscale. Connections around the exit node still work.")
	}
	if v.s.Splitting() && v.s.Problem != "" {
		notice(ToneDanger, IcoCircleAlert, "Connections cannot go around the exit node", v.s.Problem)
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

func (v *view) modePicker() {
	heading("Mode", "")
	attrs := DefaultSegmentedControlAttrs()
	attrs.Expand = true
	attrs.Disabled = v.switching
	NextAccessName("mode")
	if SegmentedControlExt(&v.mode, attrs, func() {
		SegmentedCell("Include", rules.Include)
		SegmentedCell("Exclude", rules.Exclude)
	}) && v.mode != v.s.Mode {
		v.site, v.app, v.siteErr, v.appErr = "", "", "", ""
		// The lists shown are still those of the previous mode until the reply.
		v.switching = true
		v.do(ipc.Command{Op: ipc.OpMode, Mode: v.mode}, func(err string) {
			v.switching, v.mode = false, v.s.Mode
			v.setErr(err)
		})
	}
	text := "Only the sites and apps below use the exit node, plus apps that ignore the system proxy settings."
	if v.mode == rules.Exclude {
		text = "Everything uses the exit node, except the sites and apps below."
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
		attrs.Disabled = v.switching
		submit := false
		Container(Attrs(Grow(1)), func() {
			NextAccessName(name)
			TextInputExt(buf, attrs)
			submit = !v.switching && HasFocusWithin() && GetFrameInput().Key == KeyEnter
		})
		NextAccessName(name + "_add")
		NextButtonDisabled(v.switching || strings.TrimSpace(*buf) == "")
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
				if CtrlButton(IcoTrash2, "", !v.switching) {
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
			Placeholder: "Running…", MinWidth: 110, Filterable: true, Disabled: v.switching || len(options) == 0,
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
