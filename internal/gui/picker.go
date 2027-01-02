package gui

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/apps"
	"github.com/madrazaldi/sluice/internal/ipc"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// programs knows the programs on this computer.
type programs struct {
	apps  ipc.Apps
	asked bool                     // whether there was an answer yet
	known map[string]apps.App      // installed programs by rule
	icons map[string]*canvas.Image // by file; nil while loading, or without one
}

// refreshApps keeps the list of programs current.
func (v *view) refreshApps() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		a, err := v.be.Apps(ctx)
		v.post(func() {
			if err != nil {
				a = v.apps
			}
			v.setApps(a)
		})
	}()
}

func (v *view) setApps(a ipc.Apps) {
	same := slices.Equal(a.Running, v.apps.Running) && slices.EqualFunc(a.Installed, v.apps.Installed,
		func(a, b apps.App) bool { return a.Rule == b.Rule && a.Name == b.Name && a.Icon == b.Icon })
	first := !v.asked
	v.apps, v.asked = a, true
	if !same {
		clear(v.known)
		v.render()
	}
	if !same || first {
		for _, d := range v.dialogs {
			if d.fill != nil {
				d.fill()
			}
		}
	}
}

// find returns the installed program that an app rule stands for.
func (v *view) find(rule string) apps.App {
	a, ok := v.known[rule]
	if !ok {
		a, _ = apps.Find(v.apps.Installed, rule)
		if v.known == nil {
			v.known = map[string]apps.App{}
		}
		v.known[rule] = a
	}
	return a
}

// appIcon returns a program's own icon, or nil. Once it has loaded, the icon is
// passed to then.
func (v *view) appIcon(rule string, then func()) *canvas.Image {
	file := v.find(rule).Icon
	if file == "" {
		return nil
	}
	img, ok := v.icons[file]
	if !ok {
		if v.icons == nil {
			v.icons = map[string]*canvas.Image{}
		}
		v.icons[file] = nil
		go func() {
			if loaded, err := apps.LoadIcon(file); err == nil {
				v.post(func() {
					img := canvas.NewImageFromImage(loaded)
					img.FillMode = canvas.ImageFillContain
					v.icons[file] = img
					then()
				})
			}
		}()
	}
	return img
}

// appTitle splits an app rule into a name and the path that explains it.
func (v *view) appTitle(rule string) (string, string) {
	name := v.find(rule).Name
	if !strings.HasPrefix(rule, "/") {
		return cmp.Or(name, rule), "Any program called " + rule
	}
	return cmp.Or(name, strings.TrimSuffix(path.Base(rule), ".app")), rule
}

// appTile makes a tile show a program.
func (v *view) appTile(t *tile, rule string, then func()) {
	img := v.appIcon(rule, then)
	switch {
	case img == nil:
		t.set("app-window", neutral)
	case t.icon.img == nil || t.icon.img.Image != img.Image:
		own := canvas.NewImageFromImage(img.Image) // an object can only be in one place
		own.FillMode = canvas.ImageFillContain
		t.box.paint(colNone, colNone, 1)
		t.icon.size = t.size * .84
		t.icon.show(own)
	}
}

// choice is an item of a picker.
type choice struct {
	value      string
	title, sub string
	app        string // the app rule whose icon to show, or
	icon       string // the name of a glyph
	badge      string
}

// pick lets the user choose from a list that can be searched. While there is
// nothing to choose, it shows none.
func (v *view) pick(name, placeholder string, all func() []choice, none func() string, chosen func(string)) *dialog {
	list := all()
	shown := list
	var d *dialog
	done := func(c choice) {
		d.close()
		chosen(c.value)
	}
	var items *keyList
	items = newList(
		func() int { return len(shown) },
		func() fyne.CanvasObject { return newChoiceRow() },
		func(i widget.ListItemID, o fyne.CanvasObject) { o.(*choiceRow).set(v, shown[i], items.Refresh) },
	)
	items.HideSeparators = true
	items.OnSelected = func(i widget.ListItemID) { done(shown[i]) }
	empty := newText("", 13, colMuted, regular, oneLine)
	filter := func(q string) {
		q = strings.ToLower(strings.TrimSpace(q))
		shown = slices.DeleteFunc(slices.Clone(list), func(c choice) bool {
			return !strings.Contains(strings.ToLower(c.title+"\n"+c.sub), q)
		})
		switch {
		case len(list) == 0:
			empty.set(none())
		case len(shown) == 0:
			empty.set("Nothing matches.")
		default:
			empty.set("")
		}
		items.ScrollToTop()
		items.Refresh()
	}
	search := newSearch("pick-search", placeholder, filter)
	search.OnSubmitted = func(string) {
		if len(shown) > 0 {
			done(shown[0])
		}
	}
	const rows = 7
	content := col(12, search, onTop(center(empty), fixed(0, rows*(choiceHeight+theme.Padding())-theme.Padding(), plain(items))))
	content.Layout = colLayout{gap: 12, fill: true}
	d = v.openDialog(name, 460, true, content, nil)
	d.fill = func() {
		if len(list) > 0 {
			return // it must not move below the pointer
		}
		list = all()
		filter(search.Text)
		d.Refresh()
	}
	filter("")
	d.Refresh()
	v.win.Canvas().Focus(search)
	return d
}

const choiceHeight = 50

type choiceRow struct {
	widget.BaseWidget
	tile       *tile
	title, sub *text
	badge      *pill
	content    *fyne.Container
}

func newChoiceRow() *choiceRow {
	r := &choiceRow{tile: newTile("globe", 32, neutral), title: newText("", 14, colText, medium, ellipsis),
		sub: newText("", 12, colMuted, regular, ellipsis), badge: newPill("", around)}
	r.content = inset(8, 7, row(11, r.tile.Container, grow(col(0, r.title, r.sub)), r.badge.Container))
	r.ExtendBaseWidget(r)
	return r
}

func (r *choiceRow) set(v *view, c choice, reload func()) {
	r.title.set(c.title)
	r.sub.set(c.sub)
	r.badge.set(c.badge, around)
	r.badge.Hidden = c.badge == ""
	if c.app != "" {
		v.appTile(r.tile, c.app, reload)
	} else {
		r.tile.set(c.icon, neutral)
	}
	r.content.Refresh()
}

func (r *choiceRow) MinSize() fyne.Size { return fyne.NewSize(80, choiceHeight) }

func (r *choiceRow) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(r.content) }

// pickApp lets the user choose a program. skip leaves some out.
func (v *view) pickApp(name string, running bool, skip func(rule string) bool, chosen func(rule string)) *dialog {
	return v.pick(name, "Search apps", func() []choice { return v.appChoices(running, skip) }, func() string {
		if !v.asked {
			return "Looking for apps…"
		}
		return "There are no apps to choose."
	}, chosen)
}

func (v *view) appChoices(running bool, skip func(rule string) bool) []choice {
	list, seen := []choice{}, map[string]bool{}
	add := func(c choice) {
		if c.value != "" && !seen[c.value] && (skip == nil || !skip(c.value)) {
			seen[c.value] = true
			c.app = c.value
			list = append(list, c)
		}
	}
	if running {
		for _, r := range v.apps.Running {
			// Prefer the installed app's own rule, which covers all of its programs.
			title, sub := v.appTitle(r)
			add(choice{value: cmp.Or(v.find(r).Rule, r), title: title, sub: sub, badge: "Running"})
		}
	}
	for _, a := range v.apps.Installed {
		_, sub := v.appTitle(a.Rule)
		add(choice{value: a.Rule, title: a.Name, sub: sub})
	}
	return list
}
