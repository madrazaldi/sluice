package gui

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/tailnet"

	shirei "go.hasen.dev/shirei"

	. "go.hasen.dev/shirei"
	. "go.hasen.dev/shirei/widgets"
)

type overviewPage struct {
	verifying bool

	target, targetApp string
	route             *ipc.Route
	routeErr          string
	testing           bool
}

func (v *view) overview() {
	v.header()
	v.notices()
	if !v.s.Welcomed {
		v.welcome()
	}
	v.ways()
	v.tester()
	if sandbox.Supported {
		v.launcher()
	}
}

func (v *view) header() {
	text, ok := v.s.Summary()
	Container(Attrs(Row, Expand, MaxWidth(v.wide), CrossMid, Gap(12)), func() {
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
			if v.s.Splitting() {
				sub = "Everything uses the exit node, except what you list"
				if v.s.Mode == rules.Include {
					sub = "Only what you list uses the exit node"
				}
			}
			Label(sub, FontSize(12), MutedText)
		})
		if v.s.Enabled {
			if v.s.PausedUntil != nil {
				if action("resume", "Resume") {
					v.run(ipc.Command{Op: ipc.OpPause})
				}
			} else {
				NextAccessName("pause")
				CtrlMenuButton(IcoPause, "Pause", func() {
					for _, p := range []struct {
						label   string
						minutes int
					}{{"For 5 minutes", 5}, {"For 15 minutes", 15}, {"For an hour", 60}, {"For 8 hours", 480}} {
						if MenuItem(NoIcon, p.label) {
							v.run(ipc.Command{Op: ipc.OpPause, Minutes: p.minutes})
						}
					}
				})
			}
		}
		was := v.enabled
		NextAccessName("enabled")
		NextAccessLabel("Split tunneling")
		ToggleSwitch(&v.enabled)
		if v.enabled != was {
			v.run(ipc.Command{Op: ipc.OpEnable, Enabled: v.enabled})
		}
	})
}

func (v *view) notices() {
	switch t := v.s.Tailscale; {
	case t.Phase == tailnet.Unavailable:
		v.notice(ToneWarning, IcoCircleAlert, "Cannot reach Tailscale",
			"sluice works together with the Tailscale app. Install or start it, and connect.", nil)
	case !v.s.Enabled:
	case t.Phase == tailnet.NoExit && t.OffersExit:
		v.notice(ToneNeutral, IcoInfo, "This computer offers itself as an exit node",
			"Tailscale does not let it use another exit node at the same time. To use one, stop offering this computer first.", nil)
	case t.Phase == tailnet.NoExit, t.Phase == tailnet.Disconnected:
		v.notice(ToneNeutral, IcoInfo, "Nothing to split right now",
			"Choose an exit node in Tailscale, such as a Mullvad location. Your rules apply as soon as it is on.", nil)
	case t.Offline:
		v.notice(ToneWarning, IcoCircleAlert, "The exit node is not responding",
			"Choose another one in Tailscale. Connections around the exit node still work.", nil)
	}
	if v.s.Untrusted && v.s.Enabled {
		v.notice(ToneNeutral, IcoShield, "You have not marked this network as trusted",
			"Everything uses the exit node here.", func() {
				if v.s.Network.ID != "" && action("trust", "Trust this network") {
					v.trust(true)
				}
			})
	}
	if v.s.Idle && v.s.Welcomed && v.s.Enabled && v.s.PausedUntil == nil && v.s.Tailscale.Phase == tailnet.Active {
		v.notice(ToneNeutral, IcoInfo, "Everything uses the exit node",
			"List a site or an app to send it over your normal connection.", func() {
				if action("go-rules", "Add a rule") {
					v.page = ruleList
				}
			})
	}
	if v.s.Problem != "" {
		v.notice(ToneDanger, IcoCircleAlert, "Connections cannot go around the exit node", v.s.Problem, nil)
	}
	if v.s.Enabled && v.s.SystemProxy.Error != "" {
		v.notice(ToneDanger, IcoCircleAlert, "The system proxy settings could not be changed", v.s.SystemProxy.Error, nil)
	}
	for _, w := range v.s.Warnings {
		v.notice(ToneWarning, IcoTriangleAlert, w.Title, w.Text, nil)
	}
	if u := v.s.Update; u != nil {
		v.notice(ToneAccent, IcoDownload, "Version "+u.Version+" is available", "", func() {
			if action("update", "See what is new") {
				OpenURL(u.URL)
			}
		})
	}
}

func (v *view) welcome() {
	v.notice(ToneAccent, IcoSparkles, "Welcome to sluice",
		"1. Turn on an exit node in Tailscale; sluice follows along.\n"+
			"2. List the sites and apps that should use your normal connection, or switch to Include mode to list what uses the exit node instead.\n"+
			"3. Check here that both ways work.", func() {
			if action("welcome-rules", "Add rules") {
				v.page = ruleList
				v.configure(func(s *config.Settings) { s.Welcomed = true })
			}
			if action("welcome-done", "Got it") {
				v.configure(func(s *config.Settings) { s.Welcomed = true })
			}
		})
}

// ways shows both connections, and their public addresses once verified.
func (v *view) ways() {
	s := &v.s
	v.section("Your two ways to the internet", "", func() {
		row := func(icon IconGlyph, title, detail string, a *ipc.Address) {
			Container(Attrs(Row, Expand, CrossMid, Gap(12), Pad2(10, 12)), func() {
				Icon(icon, FontSize(18), MutedText)
				Container(Attrs(Grow(1), Gap(2)), func() {
					Label(title)
					Label(detail, FontSize(11), MutedText)
				})
				switch {
				case a == nil:
				case a.Error != "":
					Label(a.Error, FontSize(12), ToneText(ToneDanger), MaxLines(1), TextEllipsis())
				default:
					Label(strings.TrimSpace(a.IP+"  "+a.Country), FontWeight(WeightSemibold))
				}
			})
		}
		exit, direct := (*ipc.Address)(nil), (*ipc.Address)(nil)
		if s.Verified != nil {
			exit, direct = &s.Verified.Exit, &s.Verified.Direct
		}
		t := s.Tailscale
		if t.Phase == tailnet.Active {
			place := t.Exit
			if t.Country != "" {
				place += " · " + strings.TrimPrefix(t.City+", "+t.Country, ", ")
			}
			row(IcoShield, "Exit node", place, exit)
		} else {
			row(IcoShield, "Exit node", "not in use", nil)
		}
		HDivider()
		row(IcoWifi, "Normal connection", cmp.Or(s.Network.Name, "this network"), direct)
		HDivider()
		Container(Attrs(Row, Expand, CrossMid, Gap(12), Pad2(8, 12)), func() {
			note := "Asks 1.1.1.1 what your address is, both ways."
			tone := MutedText
			if c := s.Verified; c != nil {
				note = "Both ways work and have different addresses. Checked at " + c.Time.Local().Format("15:04") + "."
				if !c.OK() {
					note, tone = "The traffic is not split: one way does not work, or both have the same address.", ToneText(ToneWarning)
				}
			}
			Container(Attrs(Grow(1), MaxWidth(v.wide-150)), func() { Label(note, FontSize(11), tone) })
			NextAccessName("verify")
			label := "Check now"
			if v.verifying {
				label = "Checking…"
			}
			if CtrlButton(NoIcon, label, !v.verifying && t.Phase == tailnet.Active) {
				v.verifying = true
				v.do(ipc.Command{Op: ipc.OpVerify}, func(err string) { v.verifying = false; v.setErr(err) })
			}
		})
	})
}

// tester explains where a connection would go.
func (v *view) tester() {
	v.section("Where does it go?", "Enter a site, and an app if your rules name any.", func() {
		Container(Attrs(Pad(12), Gap(10), Expand), func() {
			enter := false
			v.split(func() {
				enter = input("test-site", "example.com", v.routeErr, &v.target)
				enter = input("test-app", "App (optional)", "", &v.targetApp) || enter
			}, func() {
				NextAccessName("test")
				NextButtonDisabled(v.testing || strings.TrimSpace(v.target) == "")
				if Button(NoIcon, "Explain") || (enter && !v.testing) {
					v.test(false)
				}
				NextAccessName("connect")
				NextButtonDisabled(v.testing || strings.TrimSpace(v.target) == "")
				if Button(NoIcon, "Connect") {
					v.test(true)
				}
			})
			if r := v.route; r != nil {
				v.showRoute(r)
			}
		})
	})
}

func (v *view) test(try bool) {
	v.testing = true
	target, app := strings.TrimSpace(v.target), strings.TrimSpace(v.targetApp)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		r, err := v.be.Test(ctx, target, app, try)
		shirei.Post(func() {
			v.testing, v.route, v.routeErr = false, nil, ""
			if err != nil {
				v.routeErr = err.Error()
				return
			}
			v.route = &r
		})
	}()
}

func (v *view) showRoute(r *ipc.Route) {
	tone, icon, title := ToneNeutral, IcoShield, r.Host+" takes the system's way, as usual"
	switch {
	case r.Bypass:
		tone, icon, title = ToneSuccess, IcoWifi, r.Host+" uses your normal connection"
	case v.s.Tailscale.Phase == tailnet.Active:
		title = r.Host + " uses the exit node"
	}
	lines := []string{"Because: " + r.Reason + "."}
	if r.Bypass && !r.Proxied {
		title = r.Host + " uses your normal connection, if the app connects through sluice"
		lines = append(lines, "Apps that follow the system proxy settings do not at the moment.")
	}
	if r.DependsOnApp {
		lines = append(lines, "This depends on the app; enter one to see.")
	}
	lines = append(lines, "DNS: "+r.DNS+".")
	switch {
	case r.Error != "":
		tone = ToneDanger
		lines = append(lines, "Connecting failed: "+r.Error)
	case r.Tried:
		lines = append(lines, fmt.Sprintf("Connected to %s in %d ms.", r.Address, r.Millis))
	}
	Container(Attrs(UseTone(tone), Expand, Row, Gap(10), Pad(10), Corners(6), BorderWidth(1)), func() {
		Icon(icon, FontSize(16))
		Container(Attrs(Gap(4), Grow(1), MaxWidth(v.wide-90)), func() {
			Label(title, FontWeight(WeightSemibold))
			Label(strings.Join(lines, "\n"), FontSize(12))
		})
	})
}

// launcher starts an installed app around the exit node.
func (v *view) launcher() {
	v.section("Start an app around the exit node", "", func() {
		v.field("All of its traffic uses your normal connection, whatever the rules",
			"Close the app first if it is running. In a terminal: sluice run -- COMMAND", func() {
				options := []SelectOption[string]{}
				for _, a := range v.apps.Installed {
					options = append(options, SelectOption[string]{Value: a.Rule, Label: a.Name})
				}
				picked := ""
				NextAccessName("launch")
				if SelectExt(&picked, options, SelectAttrs{
					Placeholder: "Choose an app…", MinWidth: 160, Filterable: true, Disabled: len(options) == 0,
				}) && picked != "" {
					v.run(ipc.Command{Op: ipc.OpLaunch, Name: picked})
				}
			})
	})
	v.refreshApps()
}
