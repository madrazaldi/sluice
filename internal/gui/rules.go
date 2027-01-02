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
	list   *keyList
	items  []ruleItem
	tall   map[int]float32 // the heights that were set, by position
	empty  *fyne.Container
	none   *text

	// What the rows show. Each fill makes those outdated that it does not use.
	fills   int
	of      rules.List
	mode    rules.Mode
	profile string
	hints   map[string]string // by rule, for hinted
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
	tone  tone
	text  *text
}

func (p *rulesPage) build() fyne.CanvasObject {
	p.modes = map[rules.Mode]*modeCard{}
	modes := row(12, grow(p.modeCard(rules.Exclude, "Exclude", "Everything except your list uses the exit node.", around)),
		grow(p.modeCard(rules.Include, "Include", "", through)))
	modes.Layout = rowLayout{gap: 12, stretch: true}

	p.entry = newField("entry", "example.com or @firefox")
	p.entry.in.OnSubmitted = func(string) { p.submit() }
	p.entry.changed = p.buttons
	p.add = newButton("add", "plus", "Add", primary, p.submit)
	p.app = newButton("apps", "app-window", "App", secondary, p.addApp)
	p.preset = newButton("presets", "blocks", "Service", secondary, p.addPreset)
	p.more = newButton("more", "ellipsis", "", secondary, p.moreMenu)
	p.more.label = "More"
	adder := row(8, grow(p.entry.Container), p.add, p.app, p.preset, p.more)
	adder.Layout = rowLayout{gap: 8, top: true}

	p.count = newText("", 13, colMuted, medium, oneLine)
	p.search = newSearch("search", "Search rules", func(string) { p.fill() })
	p.tools = row(12, grow(p.count), fixed(230, 0, p.search))

	p.list = newList(
		func() int { return len(p.items) },
		func() fyne.CanvasObject { return newRuleRow(p) },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			r := o.(*ruleRow)
			r.line.Hidden = i == 0
			r.set(p.items[i])
		},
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
		col(6, adder, caption("Sites include their subdomains, and IP ranges work too. \"example.com @firefox\" is for one app, \"!\" makes an exception.")),
		p.tools, card(6, 6, onTop(p.empty, center(p.none), plain(p.list))))
}

func (p *rulesPage) modeCard(m rules.Mode, name, detail string, t tone) *option {
	c := &modeCard{dot: newBox(t.fg, colNone, 5), ring: newBox(colCard, colFaint, 9), tone: t, text: caption(detail)}
	c.radio = onTop(c.ring, fixed(18, 18, center(fixed(10, 10, c.dot))))
	l := row(12, c.radio, grow(col(2, newText(name, 14, colText, semibold, ellipsis), c.text)))
	l.Layout = rowLayout{gap: 12, top: true}
	c.option = newOption("mode-"+string(m), name, 11, inset(15, 13, l), func() { p.choose(m) })
	c.style = func(o *option) (fyne.ThemeColorName, fyne.ThemeColorName) {
		switch {
		case o.selected:
			return t.bg, t.fg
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
			c.ring.paint(colCard, c.tone.fg, 2)
		} else {
			c.ring.paint(colCard, colFaint, 1.5)
		}
	}
	p.modes[rules.Include].text.set(includes(&p.s))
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
			"Switch", primary, func() { p.switchMode(m) }).list = true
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
	p.fill()
	p.do(ipc.Command{Op: ipc.OpMode, Mode: m}, func(err string) {
		p.switching = false
		p.setErr(err)
		p.view.render()
	})
}

// addRules submits rules. done gets the error text, or "".
func (v *view) addRules(list rules.List, done func(string)) {
	v.do(ipc.Command{Op: ipc.OpAdd, Mode: v.s.Mode, Rules: list}, done)
}

func (p *rulesPage) submit() {
	if p.switching || p.entry.value() == "" {
		return
	}
	sent := p.entry.in.Text
	r, err := rules.ParseRule(sent)
	if err != nil {
		p.entry.fail(err.Error())
		p.view.render()
		return
	}
	p.addRules(rules.List{r}, func(err string) { p.answered(p.entry, sent, "", err) })
}

func (p *rulesPage) addApp() {
	list := p.s.List()
	p.pickApp("Add an app", true, func(r string) bool { return list.Index(rules.Rule{App: r}) >= 0 }, func(rule string) {
		if !p.switching {
			p.addRules(rules.List{{App: rule}}, p.setErr)
		}
	}).list = true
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
	p.pick("Add a service", "Search services", func() []choice { return list }, func() string { return "" }, func(name string) {
		if !p.switching {
			p.run(ipc.Command{Op: ipc.OpPreset, Mode: p.s.Mode, Name: name})
		}
	}).list = true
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
	if runtime.GOOS != "darwin" || p.lost != "" || p.open != page(p) || p.switching {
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
	var d *dialog
	var add *button
	done := func(err string) {
		lock(false, in, add)
		if err == "" {
			d.close()
			return
		}
		p.failed(d, err)
	}
	add = newButton("paste-add", "", "Add", primary, func() {
		profiles, list, err := config.ParseImport(in.Text)
		switch {
		case err != nil:
			done(err.Error())
		case profiles != nil:
			p.confirmImport(profiles, func() {
				lock(true, in, add)
				d.list = false // the import may change the list, and that is fine
				p.do(ipc.Command{Op: ipc.OpImport, Profiles: profiles}, func(err string) {
					d.list = true
					if done(err); err == "" {
						what := "1 profile"
						if len(profiles) > 1 {
							what = fmt.Sprintf("%d profiles", len(profiles))
						}
						p.toast("Imported "+what, nil)
					}
				})
			})
		case !p.switching:
			lock(true, in, add)
			p.addRules(list, done)
		}
	})
	d = p.openDialog("Paste or import", 520, false, col(12,
		caption("Sites separated by spaces, commas or lines, or a backup of your rules."), in),
		buttons(add, newButton("paste-cancel", "", "Cancel", secondary, func() { d.close() })))
	add.setOff(true)
	in.OnChanged = func(s string) {
		add.setOff(strings.TrimSpace(s) == "")
		d.clear()
	}
	d.list = true
	p.win.Canvas().Focus(in)
}

func (p *rulesPage) confirmImport(list []config.Profile, do func()) {
	names := []string{}
	for _, f := range list {
		names = append(names, f.Title())
	}
	p.confirm("Import these profiles?", strings.Join(names, ", ")+"\n\nProfiles of yours with the same names are replaced.",
		"Import", primary, do)
}

// fill puts the rules that match the search into the list.
func (p *rulesPage) fill() {
	list := p.s.List()
	if !slices.Equal(list, p.of) {
		p.of, p.hints = list, nil
	}
	p.mode, p.profile = p.s.Mode, p.s.Title()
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
	count := ruleCount(len(list))
	if off > 0 {
		count += fmt.Sprintf(", %d off", off)
	}
	p.count.set(count)
	p.tools.Hidden = len(list) == 0
	p.empty.Hidden = len(list) > 0
	p.none.Hidden = len(list) == 0 || len(p.items) > 0
	// Fyne refreshes the list for each height that changes.
	for i, it := range p.items {
		h, set := p.tall[i]
		if !set {
			h = ruleHeight
		}
		if now := p.height(it); now != h {
			if p.tall == nil {
				p.tall = map[int]float32{}
			}
			p.tall[i] = now
			p.list.SetItemHeight(i, now)
		}
	}
	p.fills++ // after the refreshes above, which also use rows that end up off screen
	p.list.Refresh()
	c := p.win.Canvas()
	if f, ok := c.Focused().(interface{ gone() bool }); ok && f.gone() {
		c.Unfocus()
	}
}

func ruleCount(n int) string {
	if n == 1 {
		return "1 rule"
	}
	return fmt.Sprintf("%d rules", n)
}

func (p *rulesPage) height(it ruleItem) float32 {
	switch {
	case it.group != nil:
		return 42
	case p.hint(it.rule) != "":
		return 70
	}
	return ruleHeight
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

const ruleHeight = 52 // without a hint

// ruleRow shows a rule or the head of a group. The list reuses rows.
type ruleRow struct {
	widget.BaseWidget
	p  *rulesPage
	it ruleItem
	// fills is the fill that it is from.
	fills int

	line             *fyne.Container // to the row above
	rule             *fyne.Container
	tile             *tile
	title, sub, hint *text
	except           *pill
	edit, remove     *button
	on               *toggle

	head      *fyne.Container
	name      *text
	size      *text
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
	r.edit = iconButton("", "pencil", "", ghost, func() { r.act(func() { p.edit(r.it.rule) }) })
	r.remove = iconButton("", "trash-2", "", ghostDanger, func() {
		r.act(func() {
			p.remove(rules.List{r.it.rule}, ipc.Command{Op: ipc.OpRemove, Mode: p.s.Mode, Rules: rules.List{r.it.rule}})
		})
	})
	r.on = newToggle("", "", func(on bool) {
		old, next := r.it.rule, r.it.rule
		next.Off = !on
		r.act(func() { p.run(ipc.Command{Op: ipc.OpEdit, Mode: p.s.Mode, Old: &old, Rules: rules.List{next}}) })
	})
	r.on.scale = .85
	r.rule = inset(14, 0, row(12, r.tile.Container, grow(col(0, r.title, r.sub, r.hint)), r.except.Container,
		row(2, r.edit, r.remove), r.on))

	r.name = newText("", 13, colText, semibold, ellipsis)
	r.size = newText("", 12, colMuted, regular, oneLine)
	r.removeAll = iconButton("", "trash-2", "", ghostDanger, func() {
		r.act(func() {
			p.remove(r.it.group, ipc.Command{Op: ipc.OpRemoveGroup, Mode: p.s.Mode, Name: r.it.rule.Group})
		})
	})
	r.allOn = newToggle("", "", func(on bool) {
		r.act(func() { p.run(ipc.Command{Op: ipc.OpGroup, Mode: p.s.Mode, Name: r.it.rule.Group, Enabled: on}) })
	})
	r.allOn.scale = .85
	r.head = onTop(newBox(colNeutral, colNone, 8), inset(14, 0, row(12, grow(r.name), r.size, r.removeAll, r.allOn)))
	outdated := func() bool { return !r.current() }
	for _, b := range []*button{r.edit, r.remove, r.removeAll} {
		b.outdated = outdated
	}
	r.on.outdated, r.allOn.outdated = outdated, outdated
	r.line = container.New(betweenLayout{}, newBox(colBorder, colNone, 0))
	r.ExtendBaseWidget(r)
	return r
}

func (r *ruleRow) MinSize() fyne.Size { return fyne.NewSize(200, ruleHeight) }

// current reports whether the row can act on what it shows. A row that is no
// longer on screen can still have the focus, and show a rule of another list, or
// a group that has changed.
func (r *ruleRow) current() bool {
	p := r.p
	return !p.switching && r.fills == p.fills && p.mode == p.s.Mode && p.profile == p.s.Title() && slices.Equal(p.of, p.s.List())
}

func (r *ruleRow) unfocus() {
	c := r.p.win.Canvas()
	switch c.Focused() {
	case r.edit, r.remove, r.on, r.removeAll, r.allOn:
		c.Unfocus()
	}
}

// act runs do, unless the row is outdated.
func (r *ruleRow) act(do func()) {
	if r.current() {
		do()
	} else {
		r.p.view.render() // also turns the switch back
	}
}

func (r *ruleRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(onTop(r.line, r.rule, r.head))
}

func (r *ruleRow) set(it ruleItem) {
	reused := !r.it.rule.Same(it.rule) || r.it.rule.Group != it.rule.Group
	if reused {
		r.unfocus() // or the next key would be for another rule
	}
	r.it, r.fills = it, r.p.fills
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
		r.size.set(ruleCount(len(it.group)))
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

	var d *dialog
	var ok *button
	controls := func() []fyne.Disableable {
		return []fyne.Disableable{site.in, app.in, note.in, group.in, except, choose, ok}
	}
	save := func() {
		if ok.off {
			return
		}
		lock(true, controls()...)
		next := old
		next.Site, next.App, next.Note, next.Group, next.Except = site.in.Text, app.in.Text, note.in.Text, group.in.Text, except.on
		p.do(ipc.Command{Op: ipc.OpEdit, Mode: p.s.Mode, Old: &old, Rules: rules.List{next}}, func(err string) {
			lock(false, controls()...)
			if err == "" {
				d.close()
				return
			}
			p.failed(d, err)
		})
	}
	ok = newButton("edit-save", "", "Save", primary, save)
	line := func(name string, o fyne.CanvasObject) fyne.CanvasObject {
		return col(5, newText(name, 12, colMuted, medium, oneLine), o)
	}
	d = p.openDialog("Edit rule", 460, false, col(14,
		line("Site", site.Container),
		line("App", row(6, grow(app.Container), choose)),
		line("Note", note.Container),
		line("Group", group.Container),
		row(12, grow(col(1, body("Exception"), caption("Treat this as not listed, although another rule matches."))), except),
	), buttons(ok, newButton("edit-cancel", "", "Cancel", secondary, func() { d.close() })))
	for _, f := range []*field{site, app, note, group} {
		f.in.OnSubmitted = func(string) { save() }
		f.changed = d.clear
	}
	d.list = true
	site.in.CursorColumn = len([]rune(old.Site))
	p.win.Canvas().Focus(site.in)
}
