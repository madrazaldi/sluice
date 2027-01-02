package gui

import (
	"slices"
	"time"

	"github.com/madrazaldi/sluice/internal/ipc"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// shell is what surrounds the pages: the navigation, errors, dialogs and toasts.
type shell struct {
	v    *view
	root *fyne.Container

	nav     map[page]*navItem
	profile *button
	status  *statusLine

	open    page
	alerts  *fyne.Container // above the page
	content *fyne.Container
	pages   map[page]fyne.CanvasObject
	waiting *waiting // instead of a page, without a connection

	toastBox  *fyne.Container
	toastUndo func()
	toastID   int

	dialogs []*dialog
	popup   *widget.PopUpMenu // the latest menu
	away    bool              // the dialogs are hidden, without a connection
}

type navItem struct {
	*option
	name string
	icon *icon
	text *text
	pic  string
}

const (
	sideWidth = 212
	railWidth = 64 // in a narrow window, the navigation only has icons
)

func newShell(v *view) *shell {
	sh := &shell{v: v, nav: map[page]*navItem{}, pages: map[page]fyne.CanvasObject{}}
	mark := canvas.NewImageFromResource(logo)
	mark.FillMode = canvas.ImageFillContain
	brand := row(10, fixed(26, 26, mark), grow(newText("sluice", 17, colText, semibold, ellipsis)))
	items := col(4)
	for _, n := range []struct {
		page       page
		pic, title string
		name       string
	}{
		{v.overview, "layout-dashboard", "Overview", "nav-overview"},
		{v.rules, "list", "Rules", "nav-rules"},
		{v.activity, "activity", "Activity", "nav-activity"},
		{v.settings, "settings", "Settings", "nav-settings"},
	} {
		items.Add(sh.navItem(n.page, n.name, n.pic, n.title).option)
		sh.pages[n.page] = n.page.build()
	}
	sh.profile = selectButton("profile", "users", "", sh.profileMenu)
	sh.profile.Hide()
	sh.status = newStatusLine()
	side := container.New(onLayout{}, newBox(colSidebar, colNone, 0),
		container.New(sideLayout{}, brand, items, sh.profile, sh.status.Container))
	sh.alerts = col(8)
	sh.waiting = newWaiting()
	sh.content = container.New(onLayout{}, sh.waiting.page)
	sh.toastBox = container.New(toastLayout{})
	sh.toastBox.Hide()
	main := container.New(mainLayout{}, sh.alerts, sh.content)
	sh.root = container.New(shellLayout{}, newBox(theme.ColorNameBackground, colNone, 0), side, main, sh.toastBox)
	return sh
}

func (sh *shell) navItem(p page, name, pic, label string) *navItem {
	n := &navItem{name: label, pic: pic, icon: newIcon(pic, 18, colMuted), text: newText(label, 14, colMuted, medium, ellipsis)}
	n.option = newOption(name, label, 9, inset(11, 9, row(11, n.icon, grow(n.text))), func() { sh.show(p) })
	n.style = func(o *option) (fyne.ThemeColorName, fyne.ThemeColorName) {
		switch {
		case o.selected:
			return colCard, colBorder
		case o.hovered:
			return theme.ColorNameHover, colNone
		}
		return colNone, colNone
	}
	sh.nav[p] = n
	return n
}

// show opens a page.
func (sh *shell) show(p page) {
	if sh.open == p {
		return
	}
	sh.open, sh.v.err = p, ""
	for q, n := range sh.nav {
		n.choose(q == p)
		c := colMuted
		if q == p {
			c = colPrimary
		}
		n.icon.set(n.pic, c)
		if q == p {
			c = colText
		}
		n.text.paint(c)
	}
	sh.render()
	if p == page(sh.v.activity) {
		sh.v.activity.refresh()
	}
}

// render makes everything on screen show the current state.
func (sh *shell) render() {
	v := sh.v
	sh.alerts.Objects = nil
	if v.err != "" {
		sh.alerts.Add(banner(danger, "circle-alert", "That did not work", v.err, action{"dismiss", "Dismiss", func() { v.setErr("") }}))
	}
	if !v.loaded || v.lost != "" {
		// What the pages say may no longer be true, and their controls cannot work.
		if v.lost != "" {
			sh.hideDialogs()
		}
		sh.waiting.set(v.lost)
		sh.status.show(colWarn, "Not connected")
		sh.profile.Hide()
		sh.content.Objects = []fyne.CanvasObject{sh.waiting.page}
		sh.root.Refresh()
		return
	}
	sh.showDialogs()
	names := v.s.ProfileNames()
	sh.profile.Hidden = len(names) < 2
	sh.profile.set("users", v.s.Title())
	sh.status.set(&v.s)
	sh.open.render()
	sh.content.Objects = []fyne.CanvasObject{sh.pages[sh.open]}
	sh.root.Refresh()
}

// hideDialogs puts the dialogs away, with what is typed in them, and makes sure
// that no hidden control gets keys.
func (sh *shell) hideDialogs() {
	if sh.away {
		return
	}
	sh.away = true
	sh.hideMenu()
	sh.toastBox.Hide()
	c := sh.v.win.Canvas()
	for _, d := range slices.Backward(sh.dialogs) {
		c.Overlays().Remove(d)
	}
	c.Unfocus()
}

func (sh *shell) showDialogs() {
	if !sh.away {
		return
	}
	sh.away = false
	for _, d := range sh.dialogs {
		sh.v.win.Canvas().Overlays().Add(d)
	}
}

func (sh *shell) hideMenu() {
	if sh.popup != nil {
		sh.popup.Hide()
		sh.popup = nil
	}
}

// waiting tells that there is no connection to the main process.
type waiting struct {
	page      fyne.CanvasObject
	tile      *tile
	head, sub *text
}

func newWaiting() *waiting {
	w := &waiting{tile: newTile("refresh-cw", 44, neutral), head: newText("", 20, colText, semibold, wrapped),
		sub: newText("", 13, colMuted, regular, wrapped)}
	w.page = scrolling(col(0, card(20, 18, row(14, w.tile.Container, grow(col(3, w.head, w.sub))))))
	w.set("")
	return w
}

func (w *waiting) set(lost string) {
	if lost == "" {
		w.head.set("Connecting to sluice…")
		w.sub.set("")
		return
	}
	w.tile.set("circle-alert", warning)
	w.head.set("Cannot reach sluice")
	w.sub.set(lost + "\nThis window reconnects by itself as soon as sluice runs again.")
}

// profileMenu switches between profiles.
func (sh *shell) profileMenu() {
	v := sh.v
	items := []*fyne.MenuItem{}
	for _, n := range v.s.ProfileNames() {
		i := fyne.NewMenuItem(n, func() {
			if n != v.s.Title() {
				v.run(ipc.Command{Op: ipc.OpProfile, Name: n})
			}
		})
		i.Checked = n == v.s.Title()
		items = append(items, i)
	}
	items = append(items, fyne.NewMenuItemSeparator(), fyne.NewMenuItem("Manage profiles…", func() {
		v.settings.pick("profiles")
		sh.show(v.settings)
	}))
	v.menu(sh.profile, items...)
}

// menu opens a menu at a button.
func (v *view) menu(at fyne.CanvasObject, items ...*fyne.MenuItem) {
	c := v.win.Canvas()
	m := widget.NewPopUpMenu(fyne.NewMenu("", items...), c)
	pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(at)
	pos.Y += at.Size().Height + 4
	// Align the right edges where the menu would not fit, and go above the
	// button at the bottom of the window.
	if m.MinSize().Width+pos.X > c.Size().Width-8 {
		pos.X += at.Size().Width - m.MinSize().Width
	}
	if m.MinSize().Height+pos.Y > c.Size().Height-8 {
		pos.Y = max(pos.Y-at.Size().Height-8-m.MinSize().Height, 8)
	}
	v.popup = m
	m.ShowAtPosition(pos)
}

// statusLine is the short state at the bottom of the navigation.
type statusLine struct {
	*fyne.Container
	dot  *box
	text *text
}

func newStatusLine() *statusLine {
	l := &statusLine{dot: newBox(colFaint, colNone, 4), text: newText("", 12, colMuted, regular, wrapped)}
	l.Container = row(9, fixed(8, 8, l.dot), grow(l.text))
	return l
}

func (l *statusLine) set(s *ipc.State) {
	text, ok := s.Summary()
	c := colFaint
	switch {
	case !ok:
		c = colWarn
	case s.Splitting():
		c = colAround
	}
	l.show(c, text)
}

func (l *statusLine) show(c fyne.ThemeColorName, text string) {
	l.dot.paint(c, colNone, 1)
	l.text.set(text)
}

// Layouts

type shellLayout struct{}

func (shellLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (shellLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	side := float32(sideWidth)
	if s.Width < 820 {
		side = railWidth
	}
	place(o[0], 0, 0, s.Width, s.Height)
	place(o[1], 0, 0, side, s.Height)
	place(o[2], side, 0, s.Width-side, s.Height)
	place(o[3], side, s.Height-76, s.Width-side, 56)
}

// sideLayout has the brand and the pages at the top, and the profile and the
// state at the bottom.
type sideLayout struct{}

func (sideLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (sideLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	w := s.Width - 24
	place(o[1], 12, 72, w, heightOf(o[1], w))
	h := float32(17)
	if s.Width <= railWidth { // only the logo and the dot of the state
		place(o[0], 19, 24, 26, 26)
		place(o[3], (s.Width-8)/2, s.Height-h-20, 8, h)
	} else {
		place(o[0], 22, 24, w-20, 26)
		h = heightOf(o[3], w-20)
		place(o[3], 22, s.Height-h-20, w-20, h)
	}
	place(o[2], 12, s.Height-h-20-14-buttonHeight, w, buttonHeight)
}

// mainLayout puts the alerts above the page, aligned with its content.
type mainLayout struct{}

func (mainLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (mainLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	y := float32(0)
	if len(o[0].(*fyne.Container).Objects) > 0 {
		x, w := (&pageLayout{}).bounds(s.Width)
		h := heightOf(o[0], w)
		place(o[0], x, 20, w, h)
		y = 20 + h - 8
	}
	place(o[1], 0, y, s.Width, s.Height-y)
}

type toastLayout struct{}

func (toastLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (toastLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	for _, o := range o {
		w := min(o.MinSize().Width, s.Width-40)
		h := heightOf(o, w)
		place(o, (s.Width-w)/2, s.Height-h, w, h)
	}
}

// toast shows a message for a while. With undo, it has a button for that.
func (sh *shell) toast(message string, undo func()) { sh.toastWith("check", message, undo) }

func (sh *shell) toastWith(pic, message string, undo func()) {
	sh.toastID++
	id := sh.toastID
	words := newText(message, 13, colText, medium, ellipsis)
	parts := []fyne.CanvasObject{newIcon(pic, 16, colAround), fixed(min(words.measure(message)+1, 380), 0, words)}
	wait := 3 * time.Second
	if undo != nil {
		wait = 8 * time.Second
		parts = append(parts, small(newButton("undo", "", "Undo", secondary, func() {
			sh.toastBox.Hide()
			undo()
		})))
	}
	back := newBox(theme.ColorNameOverlayBackground, colBorder, 10)
	back.shadow = true
	sh.toastBox.Objects = []fyne.CanvasObject{container.New(onLayout{}, back, inset(14, 9, row(12, parts...)))}
	sh.toastBox.Show()
	sh.toastBox.Refresh()
	time.AfterFunc(wait, func() {
		sh.v.post(func() {
			if sh.toastID == id {
				sh.toastBox.Hide()
			}
		})
	})
}

// Dialogs

// dialog shows content above the window until it is closed.
type dialog struct {
	widget.BaseWidget
	width float32
	panel *fyne.Container
	// light ones have nothing to lose and close on a click next to them.
	light bool
	close func()
	list  bool   // it is about the list of rules in use
	fill  func() // called when the programs are known
	body  *container.Scroll
	err   *text // what went wrong, above the content
}

func (d *dialog) Tapped(e *fyne.PointEvent) {
	p, s := d.panel.Position(), d.panel.Size()
	outside := e.Position.X < p.X || e.Position.Y < p.Y || e.Position.X > p.X+s.Width || e.Position.Y > p.Y+s.Height
	if d.light && outside {
		d.close()
	}
}

func (d *dialog) CreateRenderer() fyne.WidgetRenderer {
	scrim := canvas.NewRectangle(nil)
	update := func() { scrim.FillColor = rgba(0x050a0a, 0x99); scrim.Refresh() }
	update()
	layout := func(s fyne.Size) {
		scrim.Resize(s)
		w := min(d.width, s.Width-48)
		h := min(heightOf(d.panel, w), s.Height-48)
		place(d.panel, (s.Width-w)/2, max((s.Height-h)*.4, 24), w, h)
	}
	return &render{
		objs:    func() []fyne.CanvasObject { return []fyne.CanvasObject{scrim, d.panel} },
		layout:  layout,
		min:     func() fyne.Size { return fyne.Size{} },
		refresh: func() { update(); layout(d.Size()); d.panel.Refresh() },
	}
}

// dialogLayout has the title, the content, and maybe the buttons, which stay
// visible if the window is too low for all of the content.
type dialogLayout struct{}

const dialogGap = 14

func (dialogLayout) heightFor(o []fyne.CanvasObject, w float32) float32 {
	return colLayout{gap: dialogGap}.heightFor(o, w)
}
func (dialogLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (dialogLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	top := heightOf(o[0], s.Width)
	place(o[0], 0, 0, s.Width, top)
	end := s.Height
	if len(o) > 2 {
		h := heightOf(o[2], s.Width)
		place(o[2], 0, end-h, s.Width, h)
		end -= h + dialogGap
	}
	place(o[1], 0, top+dialogGap, s.Width, max(end-top-dialogGap, 0))
}

// fail shows an error, or none for "".
func (d *dialog) fail(err string) {
	d.err.set(brief(err))
	d.Refresh()
	d.body.ScrollToTop()
}

// clear drops the error when the content changes.
func (d *dialog) clear() {
	if d.err.s != "" {
		d.err.set("")
		d.Refresh()
	}
}

// failed shows why saving a dialog did not work, even if it was closed meanwhile.
func (v *view) failed(d *dialog, err string) {
	if slices.Contains(v.dialogs, d) {
		d.fail(err)
	} else {
		v.setErr(err)
	}
}

// lock turns controls off while a command with their content is running.
func lock(on bool, controls ...fyne.Disableable) {
	for _, c := range controls {
		if on {
			c.Disable()
		} else {
			c.Enable()
		}
	}
}

// openDialog shows a titled dialog. Without a foot, which has the buttons, the
// content must cope with less height than it asks for.
func (v *view) openDialog(name string, width float32, light bool, content, foot fyne.CanvasObject) *dialog {
	back := newBox(theme.ColorNameOverlayBackground, colBorder, 14)
	back.shadow = true
	d := &dialog{width: width, light: light}
	d.close = func() { v.dismiss(d) }
	head := row(12, grow(newText(name, 17, colText, semibold, wrapped)), iconButton("close", "x", "Close", ghost, d.close))
	parts := []fyne.CanvasObject{head, content}
	if foot != nil {
		d.err = newText("", 13, colDanger, regular, wrapped)
		d.err.Hide()
		var body *fyne.Container
		body, d.body = scrollBody(col(12, d.err, content))
		parts = []fyne.CanvasObject{head, body, foot}
	}
	d.panel = container.New(onLayout{}, back, inset(20, 18, container.New(dialogLayout{}, parts...)))
	d.ExtendBaseWidget(d)
	v.dialogs = append(v.dialogs, d)
	v.win.Canvas().Overlays().Add(d)
	return d
}

// dismiss closes a dialog and those it opened.
func (v *view) dismiss(d *dialog) {
	if i := slices.Index(v.dialogs, d); i >= 0 {
		v.dialogs = v.dialogs[:i]
		v.win.Canvas().Overlays().Remove(d) // with those above it
	}
}

// listChanged closes what is about the list of rules in use, when that is about
// to be another one. What is chosen there would end up in the wrong list.
func (v *view) listChanged() {
	v.hideMenu()
	for _, d := range v.dialogs {
		if d.list {
			v.dismiss(d)
			v.toastWith("info", "Another list is in use now, so the dialog was closed", nil)
			return
		}
	}
}

// closeDialog closes the topmost dialog.
func (v *view) closeDialog() {
	if n := len(v.dialogs); n > 0 && !v.away {
		v.dismiss(v.dialogs[n-1])
	}
}

// confirm asks before something happens.
func (v *view) confirm(name, question, yes string, k kind, do func()) *dialog {
	var d *dialog
	ok := newButton("confirm", "", yes, k, func() { d.close(); do() })
	cancel := newButton("cancel", "", "Cancel", secondary, func() { d.close() })
	d = v.openDialog(name, 420, false, body(question), buttons(ok, cancel))
	if k == solidDanger {
		ok = cancel
	}
	v.win.Canvas().Focus(ok)
	return d
}

// buttons are the buttons at the end of a dialog, the main one first.
func buttons(main, other fyne.CanvasObject) fyne.CanvasObject {
	return row(8, grow(caption("")), other, main)
}
