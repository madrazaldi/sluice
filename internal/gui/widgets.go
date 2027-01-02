package gui

import (
	"image/color"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// render is a widget renderer made of functions.
type render struct {
	objs    func() []fyne.CanvasObject
	layout  func(fyne.Size)
	min     func() fyne.Size
	refresh func()
}

func (r *render) Destroy()                     {}
func (r *render) Layout(s fyne.Size)           { r.layout(s) }
func (r *render) MinSize() fyne.Size           { return r.min() }
func (r *render) Objects() []fyne.CanvasObject { return r.objs() }
func (r *render) Refresh()                     { r.refresh() }

// Text

type weight int

const (
	regular weight = iota
	medium
	semibold
)

type flow int

const (
	oneLine  flow = iota
	ellipsis      // one line, cut off if it is too long
	wrapped
)

// text is a label. Fyne's own has padding that does not fit this design, and
// cannot tell how high it will be.
type text struct {
	widget.BaseWidget
	s      string
	size   float32
	color  fyne.ThemeColorName
	weight weight
	flow   flow

	linesFor float32 // the width that lines is for
	lines    []string
	drawn    []fyne.CanvasObject
}

func newText(s string, size float32, c fyne.ThemeColorName, w weight, f flow) *text {
	t := &text{s: s, size: size, color: c, weight: w, flow: f}
	t.ExtendBaseWidget(t)
	return t
}

func title(s string) *text   { return newText(s, 22, colText, semibold, ellipsis) }
func heading(s string) *text { return newText(s, 14, colText, semibold, wrapped) }
func body(s string) *text    { return newText(s, 14, colText, regular, wrapped) }
func caption(s string) *text { return newText(s, 12, colMuted, regular, wrapped) }

// set changes the text. An empty one takes no space.
func (t *text) set(s string) {
	if t.s != s {
		t.s, t.lines = s, nil
		t.Refresh()
	}
	if (s == "") == t.Visible() {
		if s == "" {
			t.Hide()
		} else {
			t.Show()
		}
	}
}

func (t *text) paint(c fyne.ThemeColorName) {
	if t.color != c {
		t.color = c
		t.Refresh()
	}
}

func (t *text) lineHeight() float32 { return t.size * 1.4 }

func (t *text) style() (fyne.TextStyle, fyne.Resource) {
	if t.weight == medium {
		return fyne.TextStyle{}, fontMedium
	}
	return fyne.TextStyle{Bold: t.weight == semibold}, nil
}

func (t *text) measure(s string) float32 {
	style, font := t.style()
	size, _ := fyne.CurrentApp().Driver().RenderedTextSize(s, t.size, style, font)
	return size.Width
}

// fit returns how many runes of s fit into w.
func (t *text) fit(s []rune, w float32) int {
	lo, hi := 0, len(s)
	for lo < hi {
		if mid := (lo + hi + 1) / 2; t.measure(string(s[:mid])) <= w {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

func (t *text) layoutLines(w float32) []string {
	if t.lines != nil && t.linesFor == w {
		return t.lines
	}
	t.linesFor = w
	t.lines = []string{t.s}
	switch {
	case t.flow != oneLine && w < t.size: // no room for any text
		t.lines[0] = ""
	case t.flow == ellipsis && t.measure(t.s) > w+.5:
		r := []rune(t.s)
		t.lines[0] = strings.TrimRight(string(r[:t.fit(r, w-t.measure("…"))]), " ") + "…"
	case t.flow == wrapped:
		t.lines = nil
		for _, par := range strings.Split(t.s, "\n") {
			t.lines = append(t.lines, t.wrap(par, w)...)
		}
	}
	return t.lines
}

func (t *text) wrap(s string, w float32) (out []string) {
	line := ""
	for _, word := range strings.Fields(s) {
		next := strings.TrimPrefix(line+" "+word, " ")
		if t.measure(next) <= w+.5 {
			line = next
			continue
		}
		if line != "" {
			out = append(out, line)
		}
		for r := []rune(word); ; {
			if n := max(t.fit(r, w+.5), 1); n < len(r) {
				out = append(out, string(r[:n]))
				r = r[n:]
				continue
			}
			line = string(r)
			break
		}
	}
	return append(out, line)
}

func (t *text) heightFor(w float32) float32 {
	if t.flow != wrapped {
		return t.lineHeight()
	}
	return float32(len(t.layoutLines(w))) * t.lineHeight()
}

func (t *text) minSize() fyne.Size {
	switch t.flow {
	case oneLine:
		return fyne.NewSize(t.measure(t.s), t.lineHeight())
	case ellipsis:
		return fyne.NewSize(min(t.measure(t.s), 24), t.lineHeight())
	}
	w := t.Size().Width
	if w == 0 {
		return fyne.NewSize(24, t.lineHeight())
	}
	return fyne.NewSize(24, t.heightFor(w))
}

func (t *text) update() {
	lines := t.layoutLines(t.Size().Width)
	style, font := t.style()
	t.drawn = t.drawn[:min(len(t.drawn), len(lines))]
	for i, s := range lines {
		if i == len(t.drawn) {
			t.drawn = append(t.drawn, canvas.NewText("", nil))
		}
		c := t.drawn[i].(*canvas.Text)
		c.Text, c.TextSize, c.TextStyle, c.FontSource, c.Color = s, t.size, style, font, theme.Color(t.color)
		place(c, 0, float32(i)*t.lineHeight(), t.Size().Width, t.lineHeight())
		c.Refresh()
	}
}

func (t *text) CreateRenderer() fyne.WidgetRenderer {
	return &render{
		objs:    func() []fyne.CanvasObject { return t.drawn },
		layout:  func(fyne.Size) { t.update() },
		min:     t.minSize,
		refresh: func() { t.lines = nil; t.update(); canvas.Refresh(t) },
	}
}

// Shapes

// box is a rounded rectangle in colors of the theme.
type box struct {
	widget.BaseWidget
	fill, border fyne.ThemeColorName
	radius, line float32
	shadow       bool
}

func newBox(fill, border fyne.ThemeColorName, radius float32) *box {
	b := &box{fill: fill, border: border, radius: radius, line: 1}
	b.ExtendBaseWidget(b)
	return b
}

func (b *box) paint(fill, border fyne.ThemeColorName, line float32) {
	if b.fill != fill || b.border != border || b.line != line {
		b.fill, b.border, b.line = fill, border, line
		b.Refresh()
	}
}

func (b *box) CreateRenderer() fyne.WidgetRenderer {
	r := canvas.NewRectangle(nil)
	update := func() {
		r.FillColor, r.CornerRadius = theme.Color(b.fill), b.radius
		r.StrokeColor, r.StrokeWidth = theme.Color(b.border), b.line
		if b.border == colNone {
			r.StrokeWidth = 0
		}
		if b.shadow {
			r.Shadow = canvas.Shadow{Color: theme.Color(theme.ColorNameShadow), BlurRadius: 24, Offset: fyne.NewPos(0, 6)}
		}
		r.Refresh()
	}
	update()
	return &render{
		objs:    func() []fyne.CanvasObject { return []fyne.CanvasObject{r} },
		layout:  r.Resize,
		min:     func() fyne.Size { return fyne.Size{} },
		refresh: update,
	}
}

// card is a panel with content.
func card(x, y float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(onLayout{}, newBox(colCard, colBorder, 12), inset(x, y, o))
}

func divider() fyne.CanvasObject { return fixed(0, 1, newBox(colBorder, colNone, 0)) }

// icon shows a glyph, or an image.
type icon struct {
	widget.BaseWidget
	g    glyph
	size float32
	img  *canvas.Image // replaces the glyph
}

func newIcon(name string, size float32, c fyne.ThemeColorName) *icon {
	i := &icon{g: glyph{name, c}, size: size}
	i.ExtendBaseWidget(i)
	return i
}

func (i *icon) set(name string, c fyne.ThemeColorName) {
	if g := (glyph{name, c}); i.g != g || i.img != nil {
		i.g, i.img = g, nil
		i.Refresh()
	}
}

func (i *icon) show(img *canvas.Image) {
	if i.img != img {
		i.img = img
		i.Refresh()
	}
}

func (i *icon) CreateRenderer() fyne.WidgetRenderer {
	own := canvas.NewImageFromResource(i.g)
	own.FillMode = canvas.ImageFillContain
	now := func() *canvas.Image {
		if i.img != nil {
			return i.img
		}
		return own
	}
	layout := func(s fyne.Size) { place(now(), (s.Width-i.size)/2, (s.Height-i.size)/2, i.size, i.size) }
	return &render{
		objs:   func() []fyne.CanvasObject { return []fyne.CanvasObject{now()} },
		layout: layout,
		min:    func() fyne.Size { return fyne.NewSquareSize(i.size) },
		refresh: func() {
			own.Resource = i.g
			layout(i.Size())
			now().Refresh()
			canvas.Refresh(i)
		},
	}
}

// tile is an icon on a tinted square.
type tile struct {
	*fyne.Container
	box  *box
	icon *icon
	size float32
}

func newTile(name string, size float32, t tone) *tile {
	b, i := newBox(t.bg, colNone, size*.28), newIcon(name, size*.5, t.fg)
	return &tile{container.New(onLayout{}, b, fixed(size, size, i)), b, i, size}
}

func (t *tile) set(name string, tn tone) {
	t.box.paint(tn.bg, colNone, 1)
	t.icon.size = t.size * .5
	t.icon.set(name, tn.fg)
}

// pill is a short text on a tinted background.
type pill struct {
	*fyne.Container
	box  *box
	text *text
}

func newPill(s string, t tone) *pill {
	b, l := newBox(t.bg, colNone, 10), newText(s, 11, t.fg, medium, oneLine)
	return &pill{container.New(onLayout{}, b, inset(8, 2.5, l)), b, l}
}

func (p *pill) set(s string, t tone) {
	p.box.paint(t.bg, colNone, 1)
	p.text.paint(t.fg)
	p.text.set(s)
}

// Controls. The name is for tests.

// unhandled passes a key on to the window, which only gets those that are typed
// while nothing has the focus.
func unhandled(k *fyne.KeyEvent) {
	for _, w := range fyne.CurrentApp().Driver().AllWindows() {
		if fn := w.Canvas().OnTypedKey(); fn != nil {
			fn(k)
		}
	}
}

// pressable has what all controls that can be clicked share.
type pressable struct {
	widget.BaseWidget
	name            string
	label           string // also for screen readers
	off             bool
	hovered, active bool
	focused         bool
	tap             func()
	update          func()
	outdated        func() bool // for those in rows that are reused
}

func (p *pressable) tag() string { return p.name }

// gone reports whether the control is about something that is no longer shown.
func (p *pressable) gone() bool { return p.outdated != nil && p.outdated() }

func (p *pressable) changed() {
	if p.update != nil {
		p.update()
	}
}

func (p *pressable) Tapped(*fyne.PointEvent) {
	if !p.off && p.tap != nil {
		p.tap()
	}
}
func (p *pressable) TappedSecondary(*fyne.PointEvent) {}
func (p *pressable) MouseIn(*desktop.MouseEvent)      { p.hovered = true; p.changed() }
func (p *pressable) MouseMoved(*desktop.MouseEvent)   {}
func (p *pressable) MouseOut()                        { p.hovered, p.active = false, false; p.changed() }
func (p *pressable) MouseDown(*desktop.MouseEvent)    { p.active = true; p.changed() }
func (p *pressable) MouseUp(*desktop.MouseEvent)      { p.active = false; p.changed() }
func (p *pressable) FocusGained()                     { p.focused = true; p.changed() }
func (p *pressable) FocusLost()                       { p.focused = false; p.changed() }
func (p *pressable) TypedRune(rune)                   {}
func (p *pressable) Disabled() bool                   { return p.off }
func (p *pressable) Enable()                          { p.setOff(false) }
func (p *pressable) Disable()                         { p.setOff(true) }
func (p *pressable) TypedKey(k *fyne.KeyEvent) {
	if k.Name == fyne.KeySpace || k.Name == fyne.KeyReturn || k.Name == fyne.KeyEnter {
		p.Tapped(nil)
		return
	}
	unhandled(k)
}
func (p *pressable) Cursor() desktop.Cursor {
	if p.off {
		return desktop.DefaultCursor
	}
	return desktop.PointerCursor
}
func (p *pressable) AccessibilityLabel() string             { return p.label }
func (p *pressable) AccessibilityRole() fyne.AccessibleRole { return fyne.AccessibleRoleButton }

func (p *pressable) setOff(off bool) {
	if p.off != off {
		p.off = off
		p.changed()
	}
}

type kind int

const (
	secondary kind = iota
	primary
	ghost
	ghostDanger // turns red below the pointer
	solidDanger
)

const (
	buttonHeight = 36
	smallButton  = 30
)

// button has an icon, a text, or both.
type button struct {
	pressable
	kind   kind
	icon   string
	height float32
	arrow  bool // it opens a menu

	box  *box
	text *text
	pic  *icon
	down *icon
}

func newButton(name, icon, label string, k kind, tap func()) *button {
	b := &button{kind: k, icon: icon, height: buttonHeight, box: newBox(colCard, theme.ColorNameInputBorder, 8),
		text: newText(label, 13, colText, medium, oneLine), pic: newIcon("x", 16, colText), down: newIcon("chevron-down", 14, colMuted)}
	b.name, b.label, b.tap, b.update = name, label, tap, b.restyle
	b.ExtendBaseWidget(b)
	b.restyle()
	return b
}

// iconButton only shows an icon; label describes it.
func iconButton(name, icon, label string, k kind, tap func()) *button {
	b := newButton(name, icon, "", k, tap)
	b.label, b.height = label, smallButton
	return b
}

// selectButton opens a menu. Its text is cut off if it is too long.
func selectButton(name, icon, label string, tap func()) *button {
	b := newButton(name, icon, label, secondary, tap)
	b.arrow, b.text.flow = true, ellipsis
	return b
}

func small(b *button) *button { b.height = smallButton; return b }

func (b *button) set(icon, label string) {
	if b.icon != icon || b.text.s != label {
		b.icon, b.label = icon, label
		b.text.set(label)
		b.restyle()
		b.Refresh()
	}
}

func (b *button) restyle() {
	fg, fill, border := colText, colCard, theme.ColorNameInputBorder
	lit := !b.off && (b.hovered || b.active)
	switch b.kind {
	case primary:
		fg, fill, border = theme.ColorNameForegroundOnPrimary, colPrimary, colNone
		if lit {
			fill = colPrimaryLit
		}
	case solidDanger:
		fg, fill, border = colDanger, colDangerBg, colDanger
		if lit {
			fg, fill = colCard, colDanger
		}
	case ghost, ghostDanger:
		fg, fill, border = colMuted, colNone, colNone
		if lit && b.kind == ghostDanger {
			fg, fill = colDanger, colDangerBg
		} else if lit {
			fg, fill = colText, colNeutral
		}
	default:
		if lit {
			fill = colNeutral
		}
	}
	if b.off {
		fg = theme.ColorNameDisabled
		if fill != colNone {
			fill, border = colNeutral, colNone
		}
	}
	line := float32(1)
	if b.focused {
		border, line = colPrimary, 2
		if b.kind == primary {
			border = colText
		}
	}
	b.box.paint(fill, border, line)
	b.text.paint(fg)
	if b.icon != "" {
		b.pic.set(b.icon, fg)
	}
}

func (b *button) CreateRenderer() fyne.WidgetRenderer {
	pad := func() float32 {
		if b.text.s == "" {
			return (b.height - b.pic.size) / 2
		}
		return b.height*.36 + .5
	}
	parts := func() (out []fyne.CanvasObject) {
		if b.icon != "" {
			out = append(out, b.pic)
		}
		if b.text.s != "" {
			out = append(out, b.text)
		}
		if b.arrow {
			out = append(out, b.down)
		}
		return out
	}
	width := func() (w float32) {
		for i, o := range parts() {
			if i > 0 {
				w += 7
			}
			w += o.MinSize().Width
		}
		return w
	}
	layout := func(s fyne.Size) {
		b.box.Resize(s)
		x := (s.Width - width()) / 2
		b.text.Hidden, b.down.Hidden = false, false
		if b.arrow && s.Width < 2*b.height { // no room for more than the icon
			b.text.Hidden, b.down.Hidden = true, true
			place(b.pic, (s.Width-b.pic.size)/2, (s.Height-b.pic.size)/2, b.pic.size, b.pic.size)
			return
		}
		if b.arrow { // like a select box
			x = pad()
			place(b.down, s.Width-pad()-14, (s.Height-14)/2, 14, 14)
		}
		for _, o := range parts() {
			if o == fyne.CanvasObject(b.down) {
				continue
			}
			m := o.MinSize()
			if b.arrow && o == fyne.CanvasObject(b.text) {
				m.Width = s.Width - pad() - 21 - x
			}
			place(o, x, (s.Height-m.Height)/2, m.Width, m.Height)
			x += m.Width + 7
		}
	}
	return &render{
		objs:   func() []fyne.CanvasObject { return append([]fyne.CanvasObject{b.box}, parts()...) },
		layout: layout,
		min:    func() fyne.Size { return fyne.NewSize(width()+2*pad(), b.height) },
		refresh: func() {
			layout(b.Size())
			b.box.Refresh()
			b.text.Refresh()
			b.pic.Refresh()
			b.down.Refresh()
			canvas.Refresh(b)
		},
	}
}

// toggle is a switch.
type toggle struct {
	pressable
	on     bool
	change func(bool)
	scale  float32

	track *box
	knob  *box
	anim  *fyne.Animation
}

func newToggle(name, label string, change func(bool)) *toggle {
	t := &toggle{change: change, scale: 1, track: newBox(colFaint, colNone, 11), knob: newBox(colKnob, colNone, 8)}
	t.name, t.label, t.update = name, label, t.restyle
	t.tap = func() {
		t.slide(!t.on)
		if t.change != nil {
			t.change(t.on)
		}
	}
	t.ExtendBaseWidget(t)
	t.restyle()
	return t
}

func (t *toggle) restyle() {
	fill, border, knob := colFaint, colNone, colKnob
	if t.on {
		fill, knob = colPrimary, theme.ColorNameForegroundOnPrimary
	}
	if t.off {
		fill, knob = colNeutral, colFaint
	}
	if t.focused {
		border = colText
	}
	t.track.paint(fill, border, 2)
	t.knob.paint(knob, colNone, 1)
}

func (t *toggle) knobAt(on bool) fyne.Position {
	x := float32(3)
	if on {
		x = 21
	}
	return fyne.NewPos(x*t.scale, 3*t.scale)
}

// set shows the actual state.
func (t *toggle) set(on bool) {
	if t.on != on {
		t.slide(on)
	}
}

// jump is set without the movement, for what was not visible before.
func (t *toggle) jump(on bool) {
	if t.anim != nil {
		t.anim.Stop()
		t.anim = nil
	}
	t.on = on
	t.restyle()
	t.knob.Move(t.knobAt(on))
}

func (t *toggle) slide(on bool) {
	if t.Size().IsZero() {
		t.jump(on)
		return
	}
	if t.anim != nil {
		t.anim.Stop()
	}
	t.on = on
	t.restyle()
	t.anim = canvas.NewPositionAnimation(t.knob.Position(), t.knobAt(on), 120*time.Millisecond, func(p fyne.Position) {
		t.knob.Move(p)
		canvas.Refresh(t)
	})
	t.anim.Start()
}

func (t *toggle) CreateRenderer() fyne.WidgetRenderer {
	t.track.radius, t.knob.radius = 11*t.scale, 8*t.scale
	return &render{
		objs: func() []fyne.CanvasObject { return []fyne.CanvasObject{t.track, t.knob} },
		layout: func(s fyne.Size) {
			t.track.Resize(s)
			t.knob.Resize(fyne.NewSquareSize(16 * t.scale))
			t.knob.Move(t.knobAt(t.on))
		},
		min:     func() fyne.Size { return fyne.NewSize(40*t.scale, 22*t.scale) },
		refresh: func() { t.restyle(); t.track.Refresh(); t.knob.Refresh(); canvas.Refresh(t) },
	}
}

// option is a surface that can be clicked and selected, with any content.
type option struct {
	pressable
	content  fyne.CanvasObject
	selected bool
	style    func(o *option) (fill, border fyne.ThemeColorName)
	box      *box
}

func newOption(name, label string, radius float32, content fyne.CanvasObject, tap func()) *option {
	o := &option{content: content, box: newBox(colNone, colNone, radius)}
	o.name, o.label, o.tap, o.update = name, label, tap, o.restyle
	o.ExtendBaseWidget(o)
	return o
}

func (o *option) restyle() {
	fill, border := colNone, colNone
	if o.style != nil {
		fill, border = o.style(o)
	}
	line := float32(1)
	if o.focused {
		border, line = colPrimary, 2
	}
	o.box.paint(fill, border, line)
}

func (o *option) choose(on bool) {
	o.selected = on
	o.restyle()
}

func (o *option) heightFor(w float32) float32 { return heightOf(o.content, w) }

func (o *option) CreateRenderer() fyne.WidgetRenderer {
	o.restyle()
	return &render{
		objs:    func() []fyne.CanvasObject { return []fyne.CanvasObject{o.box, o.content} },
		layout:  func(s fyne.Size) { o.box.Resize(s); o.content.Resize(s) },
		min:     func() fyne.Size { return o.content.MinSize() },
		refresh: func() { o.restyle(); o.box.Refresh(); o.content.Refresh(); canvas.Refresh(o) },
	}
}

// segments is a row of options of which one is selected.
type segments struct {
	*fyne.Container
	values []string
	opts   []*option
	labels []*text
}

// newSegments takes pairs of a value and its label.
func newSegments(name string, pick func(string), pairs ...string) *segments {
	s := &segments{}
	cells := []fyne.CanvasObject{}
	for i := 0; i < len(pairs); i += 2 {
		value := pairs[i]
		l := newText(pairs[i+1], 13, colMuted, medium, oneLine)
		o := newOption(name+"-"+value, pairs[i+1], 7, inset(12, 5.5, center(l)), func() {
			s.set(value)
			pick(value)
		})
		o.style = func(o *option) (fyne.ThemeColorName, fyne.ThemeColorName) {
			switch {
			case o.selected:
				return colCard, colBorder
			case o.hovered:
				return theme.ColorNameHover, colNone
			}
			return colNone, colNone
		}
		s.values, s.opts, s.labels = append(s.values, value), append(s.opts, o), append(s.labels, l)
		cells = append(cells, o)
	}
	s.Container = container.New(onLayout{}, newBox(colNeutral, colNone, 9), inset(3, 3, row(2, cells...)))
	s.set(s.values[0])
	return s
}

func (s *segments) set(value string) {
	at := slices.Index(s.values, value)
	for i, o := range s.opts {
		o.choose(i == at)
		c := colMuted
		if i == at {
			c = colText
		}
		s.labels[i].paint(c)
	}
}

// entry is a text field.
type entry struct {
	widget.Entry
	name string
}

func newEntry(name, placeholder string) *entry {
	e := &entry{name: name}
	e.PlaceHolder = placeholder
	e.ExtendBaseWidget(e)
	return e
}

func (e *entry) tag() string { return e.name }

// MinSize makes a field as high as the buttons next to it.
func (e *entry) MinSize() fyne.Size {
	return e.Entry.MinSize().Max(fyne.NewSize(0, buttonHeight))
}

func (e *entry) TypedKey(k *fyne.KeyEvent) {
	if k.Name == fyne.KeyEscape {
		unhandled(k)
		return
	}
	e.Entry.TypedKey(k)
}

// TypedShortcut keeps Fyne from pasting into a field that is off.
func (e *entry) TypedShortcut(s fyne.Shortcut) {
	if _, reads := s.(*fyne.ShortcutCopy); e.Disabled() && !reads {
		return
	}
	e.Entry.TypedShortcut(s)
}

// newSearch is a field that filters a list while typing.
func newSearch(name, placeholder string, changed func(string)) *entry {
	e := newEntry(name, placeholder)
	e.Icon = glyph{"search", colMuted}
	empty := iconButton(name+"-clear", "x", "Clear the search", ghost, func() { e.SetText("") })
	empty.Hide()
	e.ActionItem = empty
	e.OnChanged = func(s string) {
		if s == "" {
			empty.Hide()
		} else {
			empty.Show()
		}
		changed(s)
	}
	return e
}

// keyList is a list that can be used with the keyboard.
type keyList struct{ widget.List }

func newList(length func() int, create func() fyne.CanvasObject, update func(widget.ListItemID, fyne.CanvasObject)) *keyList {
	l := &keyList{}
	l.Length, l.CreateItem, l.UpdateItem = length, create, update
	l.HideSeparators = true // they keep their color when the theme changes
	l.ExtendBaseWidget(l)
	return l
}

func (l *keyList) TypedKey(k *fyne.KeyEvent) {
	switch k.Name {
	case fyne.KeyEscape:
		unhandled(k)
	case fyne.KeyReturn, fyne.KeyEnter:
		l.List.TypedKey(&fyne.KeyEvent{Name: fyne.KeySpace})
	default:
		l.List.TypedKey(k)
	}
}

// noShadow is a theme without Fyne's shadows at the edges of what scrolls, which
// look like stray lines inside of a card.
type noShadow struct{ fyne.Theme }

func (t noShadow) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	if n == theme.ColorNameShadow {
		return color.Transparent
	}
	return t.Theme.Color(n, v)
}

func plain(o fyne.CanvasObject) fyne.CanvasObject {
	return container.NewThemeOverride(o, noShadow{fyne.CurrentApp().Settings().Theme()})
}

// field is a text field with an error message.
type field struct {
	*fyne.Container
	in      *entry
	err     *text
	frame   *fyne.Container // the field without the message
	ring    *box            // marks the field as wrong
	changed func()
}

func newField(name, placeholder string) *field {
	f := &field{in: newEntry(name, placeholder), err: newText("", 12, colDanger, regular, wrapped)}
	f.err.Hide()
	f.ring = newBox(colNone, colDanger, 8)
	f.ring.line = 2
	f.ring.Hide()
	f.frame = container.New(belowLayout{}, f.in, f.ring)
	f.Container = col(4, f.frame, f.err)
	f.in.OnChanged = func(string) {
		f.fail("")
		if f.changed != nil {
			f.changed()
		}
	}
	return f
}

// brief shortens an error that quotes a long text.
func brief(s string) string {
	if r := []rune(s); len(r) > 240 {
		return string(r[:160]) + " … " + string(r[len(r)-60:])
	}
	return s
}

func (f *field) fail(s string) {
	f.err.set(brief(s))
	if s == "" {
		f.ring.Hide()
	} else {
		f.ring.Show()
	}
}

// answered handles the reply to a command with the text sent, which next
// replaces. What was typed meanwhile stays.
func (v *view) answered(f *field, sent, next, err string) {
	switch {
	case err == "" && f.in.Text == sent:
		f.fail("")
		f.in.SetText(next)
	case err != "" && f.in.Text == sent:
		f.fail(err)
	case err != "":
		v.setErr(err)
	}
	v.render()
}

func (f *field) value() string { return strings.TrimSpace(f.in.Text) }

// Composition

// action is a button's text and effect.
type action struct {
	name, label string
	do          func()
}

// banner tells about something above the content of a page.
func banner(t tone, icon, head, detail string, actions ...action) fyne.CanvasObject {
	parts := []fyne.CanvasObject{newText(head, 14, t.fg, semibold, wrapped)}
	if detail != "" {
		d := caption(detail)
		d.size, d.color = 13, colText
		parts = append(parts, d)
	}
	line := []fyne.CanvasObject{newIcon(icon, 18, t.fg), grow(col(3, parts...))}
	for _, a := range actions {
		line = append(line, small(newButton(a.name, "", a.label, secondary, a.do)))
	}
	return container.New(onLayout{}, newBox(t.bg, colNone, 10), inset(14, 11, row(12, line...)))
}

// section is a titled group of content.
func section(name, hint string, content fyne.CanvasObject) *fyne.Container {
	head := col(2, heading(name))
	if hint != "" {
		head.Add(caption(hint))
	}
	return col(10, head, content)
}

// setting is a row with a text on the left and controls on the right.
func setting(name, hint string, controls ...fyne.CanvasObject) *fyne.Container {
	words := col(2, body(name))
	if hint != "" {
		words.Add(caption(hint))
	}
	return inset(16, 12, row(16, append([]fyne.CanvasObject{grow(words)}, controls...)...))
}

// rowsCard is a card whose rows are separated by lines.
func rowsCard(rows ...fyne.CanvasObject) *fyne.Container {
	c := col(0)
	for i, r := range rows {
		if i > 0 {
			c.Add(divider())
		}
		c.Add(r)
	}
	return card(0, 0, c)
}
