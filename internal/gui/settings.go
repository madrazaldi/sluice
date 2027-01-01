package gui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"

	shirei "go.hasen.dev/shirei"

	. "go.hasen.dev/shirei"
	. "go.hasen.dev/shirei/widgets"
)

type settingsPage struct {
	dns, port   string // text being entered
	dnsErr      string
	portErr     string
	startPort   int // the port in use
	profileName string
	profileErr  string
	checks      []ipc.Check
	checking    bool
}

// loadSettings fills the text fields.
func (v *view) loadSettings(s *ipc.State) {
	v.dns = strings.Join(s.DNSServers, ", ")
	v.port = strconv.Itoa(s.ProxyPort)
	v.startPort = s.ProxyPort
}

func (v *view) settings() {
	s := &v.s
	v.section("General", "", func() {
		v.toggle("autostart", "Start at login", "Also starts sluice again if it crashes.", s.Autostart,
			func(on bool) { v.run(ipc.Command{Op: ipc.OpAutostart, Enabled: on}) })
		HDivider()
		v.toggle("updates", "Look for new versions", "Asks GitHub once a day. Nothing is installed.", s.CheckUpdates,
			func(on bool) { v.configure(func(c *config.Settings) { c.CheckUpdates = on }) })
		HDivider()
		v.toggle("history", "Remember the latest connections", "In memory only, for the Activity page.", s.History,
			func(on bool) { v.configure(func(c *config.Settings) { c.History = on }) })
	})
	v.networks()
	v.profiles()
	v.dnsSection()
	v.proxySection()
	if s.Helper.Supported {
		v.helperSection()
	}
	v.diagnosis()
	Label("sluice "+s.Version, FontSize(11), SubtleText)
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

func (v *view) here() config.Network {
	return config.Network{ID: v.s.Network.ID, Name: cmp.Or(v.s.Network.Name, "Unnamed network")}
}

func (v *view) trust(on bool) {
	here := v.here()
	v.configure(func(c *config.Settings) { network(c, here).Trusted = on })
}

func (v *view) networks() {
	s := &v.s
	v.section("Networks", "Networks are recognized by their router, not by their name.", func() {
		v.toggle("trusted-only", "Split only on trusted networks", "On all others, everything uses the exit node.", s.TrustedOnly,
			func(on bool) { v.configure(func(c *config.Settings) { c.TrustedOnly = on }) })
		list := slices.Clone(s.Networks)
		here := v.here()
		if here.ID != "" && s.Settings.Network(here.ID) == nil {
			list = append(list, here)
		}
		for _, n := range list {
			HDivider()
			ContainerWithKey("network "+n.ID, Attrs(Expand), func() { v.networkRow(n, n.ID == here.ID) })
		}
	})
}

func (v *view) networkRow(n config.Network, current bool) {
	hint := ""
	if current {
		hint = "You are here"
	}
	v.field(n.Name, hint, func() {
		trusted := n.Trusted
		NextAccessName("trusted-" + n.ID)
		CheckBox(&trusted, "Trusted")
		if trusted != n.Trusted {
			v.configure(func(c *config.Settings) { network(c, n).Trusted = trusted })
		}
		if names := v.s.ProfileNames(); len(names) > 1 {
			options := []SelectOption[string]{{Value: "", Label: "Keep the profile"}}
			for _, p := range names {
				options = append(options, SelectOption[string]{Value: p, Label: "Use " + p})
			}
			profile := n.Profile
			NextAccessName("profile-" + n.ID)
			if SelectExt(&profile, options, SelectAttrs{MinWidth: 130, MaxWidth: 170, Look: DefaultCtrlButtonLook()}) && profile != n.Profile {
				v.configure(func(c *config.Settings) { network(c, n).Profile = profile })
			}
		}
		if v.s.Settings.Network(n.ID) != nil && iconAction("forget-"+n.ID, "Forget "+n.Name, IcoTrash2) {
			v.configure(func(c *config.Settings) {
				c.Networks = slices.DeleteFunc(c.Networks, func(x config.Network) bool { return x.ID == n.ID })
			})
		}
	})
}

func (v *view) profiles() {
	names := v.s.ProfileNames()
	v.section("Profiles", "Each profile has its own mode and rules, for example for work and travel.", func() {
		for i, n := range names {
			if i > 0 {
				HDivider()
			}
			ContainerWithKey("profile "+n, Attrs(Expand), func() {
				hint := ""
				if n == v.s.Title() {
					hint = "In use"
				}
				v.field(n, hint, func() {
					if n == v.s.Title() {
						return
					}
					if action("use-"+n, "Use") {
						v.run(ipc.Command{Op: ipc.OpProfile, Name: n})
					}
					if iconAction("remove-"+n, "Remove "+n, IcoTrash2) {
						v.run(ipc.Command{Op: ipc.OpRemoveProfile, Name: n})
					}
				})
			})
		}
		HDivider()
		Container(Attrs(Row, Expand, Gap(8), Pad2(10, 12)), func() {
			input("profile-name", "Name", v.profileErr, &v.profileName)
			empty := strings.TrimSpace(v.profileName) == ""
			submit := func(op string) {
				v.do(ipc.Command{Op: op, Name: strings.TrimSpace(v.profileName)}, func(err string) {
					if v.profileErr = err; err == "" {
						v.profileName = ""
					}
				})
			}
			NextAccessName("profile-add")
			NextButtonDisabled(empty)
			if Button(IcoPlus, "Copy to a new one") {
				submit(ipc.OpAddProfile)
			}
			NextAccessName("profile-rename")
			NextButtonDisabled(empty)
			if Button(NoIcon, "Rename") {
				submit(ipc.OpRenameProfile)
			}
		})
	})
}

func (v *view) dnsSection() {
	s := &v.s
	v.section("DNS for the normal connection", "Who looks up the names of sites that go around the exit node. All others are looked up through Tailscale.", func() {
		Container(Attrs(Pad(12), Gap(8), Expand), func() {
			Container(Attrs(Row, Expand, Gap(8)), func() {
				enter := input("dns", "Your network's servers", v.dnsErr, &v.dns)
				NextAccessName("dns-preset")
				MenuButton(NoIcon, "Choose", func() {
					for _, o := range []struct{ label, servers string }{
						{"Your network's servers", ""},
						{"Cloudflare, encrypted", "tls://1.1.1.1, tls://1.0.0.1"},
						{"Quad9, encrypted", "tls://9.9.9.9, tls://149.112.112.112"},
						{"Google, encrypted", "tls://8.8.8.8, tls://8.8.4.4"},
					} {
						if MenuItem(NoIcon, o.label) {
							v.dns = o.servers
							v.saveDNS()
						}
					}
				})
				NextAccessName("dns-save")
				NextButtonDisabled(v.dns == strings.Join(s.DNSServers, ", "))
				if Button(NoIcon, "Save") || enter {
					v.saveDNS()
				}
			})
			Label("IP addresses; tls:// in front encrypts the queries.", FontSize(11), MutedText)
		})
		HDivider()
		v.toggle("dns-fallback", "Use the exit node if they do not answer",
			"Otherwise such sites fail to load. The exit node then learns their names, and may choose servers that are far away.", s.DNSFallback,
			func(on bool) { v.configure(func(c *config.Settings) { c.DNSFallback = on }) })
	})
}

func (v *view) saveDNS() {
	servers := strings.FieldsFunc(v.dns, func(r rune) bool { return r == ',' || r == ' ' || r == ';' })
	cfg := v.s.Config.Clone()
	cfg.DNSServers = servers
	v.do(ipc.Command{Op: ipc.OpConfigure, Settings: &cfg.Settings}, func(err string) {
		if v.dnsErr = err; err == "" {
			v.dns = strings.Join(v.s.DNSServers, ", ")
		}
	})
}

func (v *view) proxySection() {
	s := &v.s
	hint := "For apps with a proxy setting of their own: " + s.ProxyAddr + ", HTTP or SOCKS5"
	v.section("Proxy", hint, func() {
		v.toggle("manage-proxy", "Change the system proxy settings", "Needed for browsers and most other apps. They are restored when sluice has nothing to do.", s.ManageSystemProxy,
			func(on bool) { v.configure(func(c *config.Settings) { c.ManageSystemProxy = on }) })
		for _, t := range s.SystemProxy.Targets {
			HDivider()
			state := "set"
			if t.Error != "" {
				state = t.Error
			}
			v.field(t.Name, state, nil)
		}
		HDivider()
		note := ""
		if s.ProxyPort != v.startPort {
			note = "Used from the next start of sluice"
		}
		v.field("Port", note, func() {
			Container(Attrs(Row, Gap(8), FixWidth(170)), func() {
				enter := input("port", "19840", v.portErr, &v.port)
				NextAccessName("port-save")
				NextButtonDisabled(v.port == strconv.Itoa(s.ProxyPort))
				if Button(NoIcon, "Save") || enter {
					n, err := strconv.Atoi(strings.TrimSpace(v.port))
					if err != nil {
						v.portErr = "not a number"
						return
					}
					v.configureThen(func(c *config.Settings) { c.ProxyPort = n }, func(err string) { v.portErr = err })
				}
			})
		})
	})
}

func (v *view) helperSection() {
	h := v.s.Helper
	v.section("Helper", "Some apps ignore the system proxy settings. The helper, which runs as root, lets app and IP rules cover all of their traffic, if no rule needs the name of a site to keep traffic on the exit node.", func() {
		if !h.Running {
			const command = "sudo sluice helper install"
			v.field("Not installed", command, func() {
				if action("copy-helper", "Copy command") {
					RequestTextCopy(command)
				}
			})
			return
		}
		state := "Not needed right now"
		if h.Error != "" {
			state = h.Error
		} else if h.Active {
			state = "In use"
		}
		v.toggle("use-helper", "Use the helper", state, v.s.UseHelper,
			func(on bool) { v.configure(func(c *config.Settings) { c.UseHelper = on }) })
	})
}

func (v *view) diagnosis() {
	v.section("Diagnosis", "", func() {
		v.field("Look for problems", "Also connects to 1.1.1.1 both ways. In a terminal: sluice doctor", func() {
			label := "Start"
			if v.checking {
				label = "Checking…"
			}
			NextAccessName("doctor")
			if CtrlButton(NoIcon, label, !v.checking) {
				v.checking = true
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					defer cancel()
					list, err := v.be.Doctor(ctx)
					shirei.Post(func() {
						v.checking, v.checks = false, list
						if err != nil {
							v.err = err.Error()
						}
					})
				}()
			}
		})
		for i, c := range v.checks {
			HDivider()
			ContainerWithKey(fmt.Sprint("check ", i), Attrs(Row, Expand, Gap(10), Pad2(8, 12)), func() {
				icon, tone := IcoInfo, MutedText
				switch c.Level {
				case ipc.Good:
					icon, tone = IcoCircleCheck, ToneText(ToneSuccess)
				case ipc.Warn:
					icon, tone = IcoTriangleAlert, ToneText(ToneWarning)
				case ipc.Bad:
					icon, tone = IcoCircleAlert, ToneText(ToneDanger)
				}
				Icon(icon, FontSize(14), tone)
				Container(Attrs(FixWidth(130)), func() { Label(c.Name, FontSize(12)) })
				Container(Attrs(Grow(1), Gap(2), MaxWidth(v.wide-200)), func() {
					Label(c.Detail, FontSize(12))
					if c.Fix != "" {
						Label(c.Fix, FontSize(11), MutedText)
					}
				})
			})
		}
	})
}
