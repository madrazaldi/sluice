package gui

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"

	shirei "go.hasen.dev/shirei"

	. "go.hasen.dev/shirei"
	. "go.hasen.dev/shirei/widgets"
)

type activityPage struct {
	entries     []proxy.Entry // newest first
	entriesTime time.Time
	filter      string // all, normal, exit, failed
	query       string
	frozen      bool
}

func (v *view) refreshActivity() {
	if v.frozen || !every(time.Second, &v.entriesTime) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if list, err := v.be.Activity(ctx); err == nil {
			slices.Reverse(list)
			shirei.Post(func() {
				if !v.frozen { // it may have been meanwhile
					v.entries = list
				}
			})
		}
	}()
}

func (v *view) activity() {
	if !v.s.History {
		v.notice(ToneNeutral, IcoInfo, "The history is off",
			"It remembers the latest connections in memory, until sluice quits.", func() {
				if action("history-on", "Turn on") {
					v.configure(func(s *config.Settings) { s.History = true })
				}
			})
		return
	}
	v.refreshActivity()
	v.card(func() {
		v.toggle("inspect", "Show all connections",
			"By default, only connections that your rules are about come to sluice. This asks programs that follow the system proxy settings to send it all of them, until sluice quits.",
			v.s.Inspect, func(on bool) { v.run(ipc.Command{Op: ipc.OpInspect, Enabled: on}) })
	})
	v.filter = cmp.Or(v.filter, "all")
	Container(Attrs(Row, Expand, MaxWidth(v.wide), CrossMid, Gap(10)), func() {
		NextAccessName("filter")
		SegmentedControl(&v.filter, func() {
			SegmentedCell("All", "all")
			SegmentedCell("Normal", "normal")
			SegmentedCell("Exit node", "exit")
			SegmentedCell("Failed", "failed")
		})
		attrs := CtrlTextInputAttrs()
		attrs.Placeholder, attrs.NoAutoFocus, attrs.Clearable, attrs.MinWidth = "Search", true, true, 80
		Container(Attrs(Grow(1)), func() {
			NextAccessName("activity-search")
			TextInputExt(&v.query, attrs)
		})
		label := "Freeze"
		if v.frozen {
			label = "Continue"
		}
		if action("freeze", label) {
			v.frozen = !v.frozen
		}
	})
	list := v.filtered()
	if len(list) == 0 {
		text := "No connections yet."
		if len(v.entries) > 0 {
			text = "No connection matches."
		}
		Label(text, FontSize(12), MutedText)
		return
	}
	Container(Attrs(UseSurface(SurfacePanel), Viewport, Grow(1), Expand, MaxWidth(v.wide), Corners(8), BorderWidth(1)), func() {
		VirtualListView("activity", len(list),
			func(i int) any { return list[i].ID },
			func(int, float32) float32 { return 46 },
			func(i int, w float32) { v.entryRow(list[i], w) })
	})
}

func (v *view) filtered() (out []proxy.Entry) {
	q := strings.ToLower(strings.TrimSpace(v.query))
	for _, e := range v.entries {
		switch {
		case v.filter == "normal" && !e.Bypass, v.filter == "exit" && e.Bypass, v.filter == "failed" && e.Error == "":
		case q != "" && !strings.Contains(strings.ToLower(e.Host+"\n"+e.App), q):
		default:
			out = append(out, e)
		}
	}
	return out
}

func (v *view) entryRow(e proxy.Entry, w float32) {
	Container(Attrs(Row, Expand, FixHeight(46), CrossMid, Gap(10), Pad2(4, 12)), func() {
		icon, tone := IcoShield, MutedText
		if e.Bypass {
			icon, tone = IcoWifi, ToneText(ToneSuccess)
		}
		if e.Error != "" {
			tone = ToneText(ToneDanger)
		}
		Icon(icon, FontSize(14), tone)
		Container(Attrs(FixWidth(54)), func() { Label(e.Time.Local().Format("15:04:05"), FontSize(11), MutedText) })
		Container(Attrs(Grow(1), Gap(1), MaxWidth(w-270), Clip), func() {
			host := e.Host
			if e.Port != "443" && e.Port != "80" {
				host = net.JoinHostPort(host, e.Port)
			}
			Label(host, MaxLines(1), TextEllipsis())
			sub := e.Reason
			if e.App != "" {
				name, _ := v.appTitle(e.App)
				sub = name + " · " + sub
			}
			style := MutedText
			if e.Error != "" {
				sub, style = e.Error, ToneText(ToneDanger)
			}
			Label(sub, FontSize(11), style, MaxLines(1), TextEllipsis())
		})
		Container(Attrs(FixWidth(84), CrossAlign(AlignEnd)), func() {
			Label("↓ "+size(e.Down), FontSize(11), MutedText)
			Label("↑ "+size(e.Up), FontSize(11), MutedText)
		})
		NextAccessName("rule-for")
		NextAccessLabel("Add a rule for " + e.Host)
		NextButtonType(ButtonGhost)
		CtrlMenuButton(IcoPlus, "", func() { v.entryMenu(e) })
	})
}

// entryMenu offers rules for a connection.
func (v *view) entryMenu(e proxy.Entry) {
	add := func(label string, r rules.Rule) {
		if MenuItem(NoIcon, label) {
			v.add(rules.List{r}, func(err string) {
				if v.setErr(err); err == "" {
					ToastMessage("Added " + r.Title())
				}
			})
		}
	}
	isIP := net.ParseIP(e.Host) != nil
	sites := []string{e.Host}
	if parts := strings.Split(e.Host, "."); !isIP && len(parts) > 2 {
		sites = append(sites, strings.Join(parts[1:], "."))
	}
	for _, s := range sites {
		add("List "+s, rules.Rule{Site: s})
	}
	if e.App != "" {
		name, _ := v.appTitle(e.App)
		app := cmp.Or(v.find(e.App).Rule, e.App)
		add("List "+e.Host+" in "+name, rules.Rule{Site: e.Host, App: app})
		add("List the app "+name, rules.Rule{App: app})
	}
	MenuSeparator()
	add("Never list "+e.Host, rules.Rule{Site: e.Host, Except: true})
}

func size(n int64) string {
	f, unit := float64(n), "B"
	for _, u := range []string{"kB", "MB", "GB", "TB"} {
		if f < 1000 {
			break
		}
		f, unit = f/1000, u
	}
	if unit == "B" || f >= 100 {
		return fmt.Sprintf("%.0f %s", f, unit)
	}
	return fmt.Sprintf("%.1f %s", f, unit)
}
