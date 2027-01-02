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

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

type activityPage struct {
	*view
	entries []proxy.Entry // newest first
	shown   []proxy.Entry // those that match
	filter  string        // all, normal, exit, failed
	frozen  bool
	asking  bool // a request is running
	known   bool // there was an answer
	gen     int  // counts how often the entries were forgotten

	inspect *toggle
	search  *entry
	freeze  *button
	list    *keyList
	empty   *text
	off     *fyne.Container // instead of the rest, without a history
	on      *fyne.Container
}

func (p *activityPage) build() fyne.CanvasObject {
	p.filter = "all"
	p.inspect = newToggle("inspect", "Show all connections", func(on bool) { p.run(ipc.Command{Op: ipc.OpInspect, Enabled: on}) })
	filter := newSegments("filter", func(f string) { p.filter = f; p.fill() },
		"all", "All", "normal", "Normal", "exit", "Exit node", "failed", "Failed")
	p.search = newSearch("activity-search", "Search", func(string) { p.fill() })
	p.freeze = newButton("freeze", "pause", "Freeze", secondary, func() {
		p.frozen = !p.frozen
		p.view.render()
		p.refresh()
	})
	p.list = newList(
		func() int { return len(p.shown) },
		func() fyne.CanvasObject { return newEntryRow(p) },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			r := o.(*entryRow)
			r.line.Hidden = i == 0
			r.set(p.shown[i])
		},
	)
	p.list.OnSelected = func(widget.ListItemID) { p.list.UnselectAll() }
	p.empty = newText("", 13, colMuted, regular, oneLine)
	tools := row(10, filter.Container, grow(p.search), p.freeze)
	p.on = col(14,
		card(0, 0, setting("Show all connections", "By default, only connections that your rules are about come to sluice. "+
			"This asks programs that follow the system proxy settings to send it all of them, until sluice quits.", p.inspect)),
		tools, card(6, 6, onTop(center(p.empty), plain(p.list))))
	p.on.Layout = colLayout{gap: 14, fill: true}
	p.off = col(0, banner(neutral, "info", "The history is off", "It remembers the latest connections in memory, until sluice quits.",
		action{"history-on", "Turn on", func() { p.configure(func(s *config.Settings) { s.History = true }) }}))
	return filling(16, title("Activity"), onTop(p.off, p.on))
}

func (p *activityPage) render() {
	p.on.Hidden, p.off.Hidden = !p.s.History, p.s.History
	p.inspect.set(p.s.Inspect)
	if p.frozen {
		p.freeze.set("play", "Continue")
	} else {
		p.freeze.set("pause", "Freeze")
	}
	p.fill()
}

// refresh asks for the latest connections.
func (p *activityPage) refresh() {
	if p.frozen || p.asking || p.lost != "" || !p.loaded || !p.s.History {
		return
	}
	p.asking = true
	gen := p.gen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		list, err := p.be.Activity(ctx)
		slices.Reverse(list)
		p.post(func() {
			p.asking = false
			if err != nil || p.frozen || gen != p.gen { // it may have been meanwhile
				return
			}
			if !p.known || !slices.Equal(list, p.entries) {
				p.entries, p.known = list, true
				p.fill()
			}
		})
	}()
}

// forget drops the connections, as the main process does when the history is
// switched off.
func (p *activityPage) forget() {
	p.entries, p.shown, p.frozen, p.known = nil, nil, false, false
	p.gen++
}

func (p *activityPage) fill() {
	p.shown = p.filtered()
	text := "No connections yet."
	switch {
	case len(p.entries) > 0:
		text = "No connection matches."
	case !p.known:
		text = "Loading…"
	}
	p.empty.set(text)
	p.empty.Hidden = len(p.shown) > 0
	p.list.Refresh()
}

func (p *activityPage) filtered() (out []proxy.Entry) {
	q := strings.ToLower(strings.TrimSpace(p.search.Text))
	for _, e := range p.entries {
		switch {
		case p.filter == "normal" && !e.Bypass, p.filter == "exit" && e.Bypass, p.filter == "failed" && e.Error == "":
		case q != "" && !strings.Contains(strings.ToLower(e.Host+"\n"+e.App), q):
		default:
			out = append(out, e)
		}
	}
	return out
}

// entryRow shows a connection. The list reuses rows.
type entryRow struct {
	widget.BaseWidget
	p *activityPage
	e proxy.Entry

	tile      *tile
	host, sub *text
	way       *pill
	down, up  *text
	sizes     *fyne.Container
	time      *text
	add       *button
	content   *fyne.Container
	line      *fyne.Container
}

func newEntryRow(p *activityPage) *entryRow {
	r := &entryRow{p: p, tile: newTile("globe", 32, neutral), host: newText("", 14, colText, medium, ellipsis),
		sub: newText("", 12, colMuted, regular, ellipsis), way: newPill("", neutral),
		down: newText("", 12, colMuted, regular, oneLine), up: newText("", 12, colMuted, regular, oneLine),
		time: newText("", 12, colMuted, regular, oneLine)}
	r.add = iconButton("rule-for", "plus", "", ghost, func() { p.entryMenu(r.add, r.e) })
	r.sizes = fixed(72, 0, col(0, r.down, r.up))
	r.content = inset(14, 0, row(12, r.tile.Container, grow(col(0, r.host, r.sub)), fixed(68, 0, row(0, grow(caption("")), r.way.Container)),
		r.sizes, fixed(54, 0, r.time), r.add))
	r.line = container.New(betweenLayout{}, newBox(colBorder, colNone, 0))
	r.ExtendBaseWidget(r)
	return r
}

func (r *entryRow) MinSize() fyne.Size { return fyne.NewSize(200, 52) }

func (r *entryRow) Resize(s fyne.Size) {
	r.sizes.Hidden = s.Width < 540
	r.BaseWidget.Resize(s)
}

func (r *entryRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(onTop(r.line, r.content))
}

func (r *entryRow) set(e proxy.Entry) {
	r.e = e
	p := r.p
	host := e.Host
	if e.Port != "443" && e.Port != "80" {
		host = net.JoinHostPort(host, e.Port)
	}
	r.host.set(host)
	sub, c := e.Reason, colMuted
	if e.App != "" {
		name, _ := p.appTitle(e.App)
		sub = name + " · " + sub
		p.appTile(r.tile, e.App, p.list.Refresh)
	} else {
		r.tile.set("globe", neutral)
	}
	if e.Error != "" {
		sub, c = "Failed: "+e.Error, colDanger
	}
	r.sub.paint(c)
	r.sub.set(sub)
	if e.Bypass {
		r.way.set("Normal", around)
	} else {
		r.way.set("Exit node", through)
	}
	r.down.set("↓ " + size(e.Down))
	r.up.set("↑ " + size(e.Up))
	r.time.set(e.Time.Local().Format("15:04:05"))
	r.add.label = "Add a rule for " + e.Host
	r.content.Refresh()
}

// entryMenu offers rules for a connection.
func (p *activityPage) entryMenu(at fyne.CanvasObject, e proxy.Entry) {
	items := []*fyne.MenuItem{}
	add := func(label string, r rules.Rule) {
		items = append(items, fyne.NewMenuItem(label, func() {
			p.addRules(rules.List{r}, func(err string) {
				if p.setErr(err); err == "" {
					p.toast("Added "+r.Title(), nil)
				}
			})
		}))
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
		name, _ := p.appTitle(e.App)
		app := cmp.Or(p.find(e.App).Rule, e.App)
		add("List "+e.Host+" in "+name, rules.Rule{Site: e.Host, App: app})
		add("List the app "+name, rules.Rule{App: app})
	}
	items = append(items, fyne.NewMenuItemSeparator())
	add("Never list "+e.Host, rules.Rule{Site: e.Host, Except: true})
	p.menu(at, items...)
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
