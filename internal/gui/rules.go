package gui

import (
	"fmt"
	"runtime"
	"slices"
	"strings"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/presets"
	"github.com/madrazaldi/sluice/internal/rules"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type rulesPage struct {
	*view

	// switching is set while a mode change is pending. Edits wait for it, or
	// they would end up in the list of the other mode.
	switching bool
	modes     map[rules.Mode]*modeCard

	entry  *field
	add    *button
	app    *button
	preset *button
	more   *button

	tools  *fyne.Container
	count  *text
	search *entry
	list   *widget.List
	items  []ruleItem
	empty  *fyne.Container
	none   *text

	editing *dialog // the editor, if it is open

	hints map[string]string // by rule, for hinted
	of    rules.List
}

// ruleItem is a row of the list: a rule, or the head of a group.
type ruleItem struct {
	rule  rules.Rule
	group rules.List // all rules of the group, also those that the search hides
}

type modeCard struct {
	*option
	radio *fyne.Container
	dot   *box
	ring  *box
}

func (p *rulesPage) build() fyne.CanvasObject {
	p.modes = map[rules.Mode]*modeCard{}
	modes := row(12, grow(p.modeCard(rules.Exclude, "Exclude", "Everything uses the exit node, except what is listed.")),
		grow(p.modeCard(rules.Include, "Include", "Only what is listed uses the exit node.")))
	modes.Layout = rowLayout{gap: 12, stretch: true}

	p.entry = newField("entry", "example.com, 203.0.113.0/24 or @firefox")
	p.entry.in.OnSubmitted = func(string) { p.submit() }
	p.entry.in.OnChanged = func(string) { p.entry.fail(""); p.buttons() }
	p.add = newButton("add", "plus", "Add", primary, p.submit)
	p.app = newButton("apps", "app-window", "App", secondary, p.addApp)
	p.preset = newButton("presets", "blocks", "Service", secondary, p.addPreset)
	p.more = newButton("more", "ellipsis", "", secondary, p.moreMenu)
	p.more.label = "More"
	adder := row(8, grow(p.entry.Container), p.add, p.app, p.preset, p.more)
	adder.Layout = rowLayout{gap: 8, top: true}

	p.count = newText("", 13, colMuted, medium, oneLine)
	p.search = newEntry("search", "Search rules")
	p.search.OnChanged = func(string) { p.fill() }
	p.tools = row(12, grow(p.count), fixed(230, 0, p.search))

	p.list = widget.NewList(
		func() int { return len(p.items) },
		func() fyne.CanvasObject { return newRuleRow(p) },
		func(i widget.ListItemID, o fyne.CanvasObject) { o.(*ruleRow).set(p.items[i]) },
	)
	p.list.OnSelected = func(i widget.ListItemID) {
		p.list.UnselectAll()
		if it := p.items[i]; it.group == nil {
			p.edit(it.rule)
		}
	}
	p.none = newText("No rule matches the search.", 13, colMuted, regular, oneLine)
	p.empty = center(fixed(360, 0, col(8,
		center(newTile("list", 48, neutral).Container),
		center(newText("Nothing listed yet", 15, colText, semibold, oneLine)),
		center(newText("Add a site, an app, or all sites of a service above.", 13, colMuted, regular, oneLine)))))
	return filling(16, title("Rules"), modes,
		col(6, adder, caption("A site includes its subdomains. \"example.com @firefox\" is a site in one app. \"!\" in front makes an exception.")),
		p.tools, card(6, 6, onTop(p.empty, center(p.none), p.list)))
}

func (p *rulesPage) modeCard(m rules.Mode, name, detail string) *option {
	c := &modeCard{dot: newBox(colPrimary, colNone, 5), ring: newBox(colCard, colFaint, 9)}
	c.radio = onTop(c.ring, fixed(18, 18, center(fixed(10, 10, c.dot))))
	l := row(12, c.radio, grow(col(2, newText(name, 14, colText, semibold, ellipsis), caption(detail))))
	l.Layout = rowLayout{gap: 12, top: true}
	c.option = newOption("mode-"+string(m), name, 11, inset(15, 13, l), func() { p.choose(m) })
	c.style = func(o *option) (fyne.ThemeColorName, fyne.ThemeColorName) {
		switch {
		case o.selected:
			return colAroundBg, colPrimary
		case o.hovered:
			return colCard, colFaint
		}
		return colCard, colBorder
	}
	p.modes[m] = c
	return c.option
}

func (p *rulesPage) render() {
	for m, c := range p.modes {
		on := m == p.s.Mode
		c.choose(on)
		c.dot.Hidden = !on
		if on {
			c.ring.paint(colCard, colPrimary, 2)
		} else {
			c.ring.paint(colCard, colFaint, 1.5)
		}
	}
	p.buttons()
	p.fill()
}

func (p *rulesPage) buttons() {
	p.add.setOff(p.switching || p.entry.value() == "")
	p.app.setOff(p.switching)
	p.preset.setOff(p.switching)
	p.more.setOff(p.switching)
}

// choose asks before it switches to an empty list.
func (p *rulesPage) choose(m rules.Mode) {
	if m == p.s.Mode || p.switching {
		return
	}
	if m == rules.Include && !slices.ContainsFunc(p.s.Include, func(r rules.Rule) bool { return !r.Off }) {
		p.confirm("Switch to Include mode?",
			"Its list is empty. Until you add something, nothing that follows the system proxy settings uses the exit node.",
			"Switch", primary, func() { p.switchMode(m) })
		return
	}
	p.switchMode(m)
}

func (p *rulesPage) switchMode(m rules.Mode) {
	p.entry.in.SetText("")
	p.listChanged()
	// The rules shown are still those of the previous mode until the reply.
	p.switching = true
	p.buttons()
	p.do(ipc.Command{Op: ipc.OpMode, Mode: m}, func(err string) {
		p.switching = false
		p.setErr(err)
		p.view.render()
	})
}

// listChanged closes the editor when another list is about to be shown, because
// its rule belongs to the previous one.
func (p *rulesPage) listChanged() {
	if p.editing != nil {
		p.editing.close()
		p.editing = nil
	}
}

// addRules submits rules. done gets the error text, or "".
func (v *view) addRules(list rules.List, done func(string)) {
	v.do(ipc.Command{Op: ipc.OpAdd, Mode: v.s.Mode, Rules: list}, done)
}

func (p *rulesPage) submit() {
	if p.switching || p.entry.value() == "" {
		return
	}
	r, err := rules.ParseRule(p.entry.in.Text)
	if err != nil {
		p.entry.fail(err.Error())
		p.view.render()
		return
	}
	p.addRules(rules.List{r}, func(err string) {
		if err == "" {
			p.entry.in.SetText("")
		}
		p.entry.fail(err)
		p.view.render()
	})
}

func (p *rulesPage) addApp() {
	list := p.s.List()
	p.pickApp("Add an app", true, func(r string) bool { return list.Index(rules.Rule{App: r}) >= 0 }, func(rule string) {
		if !p.switching {
			p.addRules(rules.List{{App: rule}}, p.setErr)
		}
	})
}

func (p *rulesPage) addPreset() {
	have := p.s.List().Groups()
	list := []choice{}
	for _, s := range presets.All {
		c := choice{value: s.Name, title: s.Name, sub: fmt.Sprintf("%s · %d sites", s.Category, len(s.Sites)), icon: "globe"}
		if len(s.Sites) == 1 {
			c.sub = s.Category + " · 1 site"
		}
		if slices.ContainsFunc(have, func(g string) bool { return strings.EqualFold(g, s.Name) }) {
			c.badge = "Added"
		}
		list = append(list, c)
	}
	p.pick("Add a service", "Search services", list, func(name string) {
		if !p.switching {
			p.run(ipc.Command{Op: ipc.OpPreset, Mode: p.s.Mode, Name: name})
		}
	})
}

func (p *rulesPage) moreMenu() {
	paste := fyne.NewMenuItem("Paste or import…", p.paste)
	paste.Icon = glyph{"clipboard-paste", colMuted}
	backup := fyne.NewMenuItem("Copy all rules for a backup", func() {
		fyne.CurrentApp().Clipboard().SetContent(string(p.s.Export()))
		p.toast("Copied the rules of all profiles", nil)
	})
	backup.Icon = glyph{"copy", colMuted}
	p.menu(p.more, paste, backup)
}

// dropped adds apps that are dropped on the window. Only on macOS, the files of
// apps are also what their rules name.
func (p *rulesPage) dropped(_ fyne.Position, files []fyne.URI) {
	if runtime.GOOS != "darwin" || p.open != page(p) || p.switching {
		return
	}
	list := rules.List{}
	for _, f := range files {
		list = append(list, rules.Rule{App: f.Path()})
	}
	p.addRules(list, p.setErr)
}

// paste adds many rules at once.
func (p *rulesPage) paste() {
	in := newEntry("paste", "example.com\nexample.org\n…")
	in.MultiLine, in.Wrapping = true, fyne.TextWrapBreak
	in.SetMinRowsVisible(8)
	fail := newText("", 12, colDanger, regular, wrapped)
	fail.Hide()
	var d *dialog
	done := func(err string) {
		if err == "" {
			d.close()
			return
		}
		fail.set(err)
		d.Refresh()
	}
	d = p.openDialog("Paste or import", 520, false, col(12,
		caption("Sites separated by spaces, commas or lines, or a backup of your rules."), in, fail,
		buttons(newButton("paste-add", "", "Add", primary, func() {
			profiles, list, err := config.ParseImport(in.Text)
			switch {
			case err != nil:
				done(err.Error())
			case profiles != nil:
				p.confirmImport(profiles, done)
			case !p.switching:
				p.addRules(list, done)
			}
		}), newButton("paste-cancel", "", "Cancel", secondary, func() { d.close() }))))
	in.esc = d.close
	p.win.Canvas().Focus(in)
}

func (p *rulesPage) confirmImport(list []config.Profile, done func(string)) {
	names := []string{}
	for _, f := range list {
		names = append(names, f.Title())
	}
	p.confirm("Import these profiles?", strings.Join(names, ", ")+"\n\nProfiles of yours with the same names are replaced.",
		"Import", primary, func() { p.do(ipc.Command{Op: ipc.OpImport, Profiles: list}, done) })
}

// fill puts the rules that match the search into the list.
func (p *rulesPage) fill() {
	list := p.s.List()
	if !slices.Equal(list, p.of) {
		p.of, p.hints = list, nil
	}
	q := strings.ToLower(strings.TrimSpace(p.search.Text))
	match := func(r rules.Rule) bool {
		name := ""
		if r.App != "" {
			name, _ = p.appTitle(r.App)
		}
		return q == "" || strings.Contains(strings.ToLower(strings.Join([]string{r.Site, r.App, name, r.Note, r.Group}, "\n")), q)
	}
	p.items = nil
	off := 0
	for _, r := range list {
		if r.Off {
			off++
		}
		if r.Group == "" && match(r) {
			p.items = append(p.items, ruleItem{rule: r})
		}
	}
	for _, g := range list.Groups() {
		all, members := rules.List{}, []ruleItem{}
		for _, r := range list {
			if !strings.EqualFold(r.Group, g) {
				continue
			}
			if all = append(all, r); match(r) {
				members = append(members, ruleItem{rule: r})
			}
		}
		if len(members) > 0 {
			p.items = append(append(p.items, ruleItem{rule: rules.Rule{Group: g}, group: all}), members...)
		}
	}
	count := fmt.Sprintf("%d rules", len(list))
	if len(list) == 1 {
		count = "1 rule"
	}
	if off > 0 {
		count += fmt.Sprintf(", %d off", off)
	}
	p.count.set(count)
	p.tools.Hidden = len(list) == 0
	p.empty.Hidden = len(list) > 0
	p.none.Hidden = len(list) == 0 || len(p.items) > 0
	for i, it := range p.items {
		p.list.SetItemHeight(i, p.height(it))
	}
	p.list.Refresh()
}

func (p *rulesPage) height(it ruleItem) float32 {
	switch {
	case it.group != nil:
		return 42
	case p.hint(it.rule) != "":
		return 70
	}
	return 52
}

// hint is List.Hint for the current list, which takes too long for every frame.
func (p *rulesPage) hint(r rules.Rule) string {
	if r.Off {
		return ""
	}
	h, ok := p.hints[r.String()]
	if !ok {
		if p.hints == nil {
			p.hints = map[string]string{}
		}
		h = p.of.Hint(r)
		p.hints[r.String()] = h
	}
	return h
}

// ruleRow shows a rule or the head of a group. The list reuses rows.
type ruleRow struct {
	widget.BaseWidget
	p  *rulesPage
	it ruleItem

	rule             *fyne.Container
	tile             *tile
	title, sub, hint *text
	except           *pill
	edit, remove     *button
	on               *toggle

	head      *fyne.Container
	name      *text
	size      *pill
	removeAll *button
	allOn     *toggle
}

func newRuleRow(p *rulesPage) *ruleRow {
	r := &ruleRow{p: p}
	r.tile = newTile("globe", 32, neutral)
	r.title = newText("", 14, colText, medium, ellipsis)
	r.sub = newText("", 12, colMuted, regular, ellipsis)
	r.hint = newText("", 12, colWarn, regular, ellipsis)
	r.except = newPill("Exception", warning)
	r.edit = iconButton("", "pencil", "", ghost, func() { p.edit(r.it.rule) })
	r.remove = iconButton("", "trash-2", "", ghostDanger, func() {
		p.remove(rules.List{r.it.rule}, ipc.Command{Op: ipc.OpRemove, Mode: p.s.Mode, Rules: rules.List{r.it.rule}})
	})
	r.on = newToggle("", "", func(on bool) {
		old, next := r.it.rule, r.it.rule
		next.Off = !on
		p.run(ipc.Command{Op: ipc.OpEdit, Mode: p.s.Mode, Old: &old, Rules: rules.List{next}})
	})
	r.on.scale = .85
	r.rule = inset(14, 0, row(12, r.tile.Container, grow(col(0, r.title, r.sub, r.hint)), r.except.Container,
		row(2, r.edit, r.remove), r.on))

	r.name = newText("", 13, colText, semibold, oneLine)
	r.size = newPill("", neutral)
	r.removeAll = iconButton("", "trash-2", "", ghostDanger, func() {
		p.remove(r.it.group, ipc.Command{Op: ipc.OpRemoveGroup, Mode: p.s.Mode, Name: r.it.rule.Group})
	})
	r.allOn = newToggle("", "", func(on bool) {
		p.run(ipc.Command{Op: ipc.OpGroup, Mode: p.s.Mode, Name: r.it.rule.Group, Enabled: on})
	})
	r.allOn.scale = .85
	r.head = onTop(newBox(colNeutral, colNone, 8), inset(14, 0, row(12, row(8, r.name, r.size.Container), grow(caption("")), r.removeAll, r.allOn)))
	r.ExtendBaseWidget(r)
	return r
}

func (r *ruleRow) MinSize() fyne.Size { return fyne.NewSize(200, 52) }

func (r *ruleRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.New(onLayout{}, r.rule, r.head))
}

func (r *ruleRow) set(it ruleItem) {
	reused := !r.it.rule.Same(it.rule) || r.it.rule.Group != it.rule.Group
	r.it = it
	p, x := r.p, it.rule
	sync := func(t *toggle, on bool) {
		t.setOff(p.switching)
		if reused {
			t.jump(on)
		} else {
			t.set(on)
		}
	}
	r.rule.Hidden, r.head.Hidden = it.group != nil, it.group == nil
	if it.group != nil {
		id := strings.ToLower(x.Group)
		r.name.set(x.Group)
		r.size.set(fmt.Sprint(len(it.group)), neutral)
		r.removeAll.name, r.removeAll.label = "remove-group-"+id, "Remove the group "+x.Group
		r.allOn.name, r.allOn.label = "group-"+id, "Use the group "+x.Group
		sync(r.allOn, slices.ContainsFunc(it.group, func(r rules.Rule) bool { return !r.Off }))
		r.head.Refresh()
		return
	}
	head, sub := "", ""
	switch {
	case x.Site == "":
		head, sub = p.appTitle(x.App)
	case strings.HasPrefix(x.Site, "*."):
		head, sub = x.Site, "Subdomains only"
	case strings.HasPrefix(x.Site, "="):
		head, sub = x.Site[1:], "Exactly this name"
	default:
		head = x.Site
	}
	if x.App != "" {
		p.appTile(r.tile, x.App, p.list.Refresh)
		if x.Site != "" {
			app, _ := p.appTitle(x.App)
			head += " in " + app
		}
	} else if _, ip := rules.Network(x.Site); ip {
		r.tile.set("network", neutral)
	} else {
		r.tile.set("globe", neutral)
	}
	if x.Note != "" {
		sub = strings.TrimPrefix(sub+" · "+x.Note, " · ")
	}
	r.title.set(head)
	c := theme.ColorNameForeground
	if x.Off {
		c = colMuted
	}
	r.title.paint(c)
	r.sub.set(sub)
	r.hint.set(p.hint(x))
	r.except.Hidden = !x.Except
	id := x.String()
	r.edit.name, r.edit.label = "edit-"+id, "Edit "+head
	r.remove.name, r.remove.label = "remove-"+id, "Remove "+head
	r.on.name, r.on.label = "use-"+id, "Use "+head
	sync(r.on, !x.Off)
	r.rule.Refresh()
}

// remove runs cmd, which removes list, and offers to undo it.
func (p *rulesPage) remove(list rules.List, cmd ipc.Command) {
	if p.switching {
		return
	}
	profile := p.s.Config.Profile.Name
	p.do(cmd, func(err string) {
		if p.setErr(err); err != "" {
			return
		}
		what := list[0].Title()
		if len(list) > 1 {
			what = fmt.Sprintf("%d rules", len(list))
		}
		p.toast("Removed "+what, func() {
			if p.s.Config.Profile.Name != profile {
				p.setErr("Cannot undo: the rules were removed from another profile.")
				return
			}
			p.do(ipc.Command{Op: ipc.OpAdd, Mode: cmd.Mode, Rules: list}, p.setErr)
		})
	})
}

// edit opens the editor for a rule.
func (p *rulesPage) edit(old rules.Rule) {
	if p.switching {
		return
	}
	site, app := newField("edit-site", "Any site"), newField("edit-app", "Any app")
	note, group := newField("edit-note", "Why it is listed"), newField("edit-group", "None")
	site.in.SetText(old.Site)
	app.in.SetText(old.App)
	note.in.SetText(old.Note)
	group.in.SetText(old.Group)
	except := newToggle("edit-except", "Exception", nil)
	except.jump(old.Except)
	choose := iconButton("edit-app-pick", "app-window", "Choose an app", secondary, func() {
		p.pickApp("Choose an app", true, nil, app.in.SetText)
	})
	choose.height = buttonHeight
	fail := newText("", 12, colDanger, regular, wrapped)
	fail.Hide()

	var d *dialog
	save := func() {
		next := old
		next.Site, next.App, next.Note, next.Group, next.Except = site.in.Text, app.in.Text, note.in.Text, group.in.Text, except.on
		p.do(ipc.Command{Op: ipc.OpEdit, Mode: p.s.Mode, Old: &old, Rules: rules.List{next}}, func(err string) {
			if err == "" {
				d.close()
				return
			}
			fail.set(err)
			d.Refresh()
		})
	}
	line := func(name string, o fyne.CanvasObject) fyne.CanvasObject {
		return col(5, newText(name, 12, colMuted, medium, oneLine), o)
	}
	d = p.openDialog("Edit rule", 460, false, col(14,
		line("Site", site.Container),
		line("App", row(6, grow(app.Container), choose)),
		line("Note", note.Container),
		line("Group", group.Container),
		row(12, grow(col(1, body("Exception"), caption("Treat this as not listed, although another rule matches."))), except),
		fail,
		buttons(newButton("edit-save", "", "Save", primary, save), newButton("edit-cancel", "", "Cancel", secondary, func() { d.close() })),
	))
	for _, f := range []*field{site, app, note, group} {
		f.in.esc = d.close
		f.in.OnSubmitted = func(string) { save() }
	}
	p.editing = d
}
