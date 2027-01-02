package gui

import (
	"cmp"
	"strings"

	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tailnet"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func onTop(objs ...fyne.CanvasObject) *fyne.Container { return container.New(onLayout{}, objs...) }

// diagram shows how the traffic splits: from this computer through the exit
// node, and around it.
type diagram struct {
	*fyne.Container
	exit, direct *way
}

// way is one of the two ways to the internet.
type way struct {
	tone   tone
	wire   *wire
	label  *pill // what takes this way
	box    *box
	tile   *tile
	pic    string
	name   *text
	detail *text
	ip     *text
	land   *pill
	card   *fyne.Container
}

func newWay(name, pic string, t tone, up bool) *way {
	w := &way{tone: t, pic: pic, wire: newWire(up), label: newPill("", t), box: newBox(colCard, colBorder, 11),
		tile: newTile(pic, 36, t), name: newText(name, 14, colText, semibold, ellipsis),
		detail: newText("", 12, colMuted, regular, wrapped), ip: newText("", 13, colText, medium, wrapped), land: newPill("", neutral)}
	w.card = onTop(w.box, inset(13, 11, row(12, w.tile.Container, grow(col(1, row(8, grow(w.name), w.land.Container), w.detail, w.ip)))))
	return w
}

func newDiagram() *diagram {
	d := &diagram{exit: newWay("Exit node", "shield", through, true), direct: newWay("Normal connection", "wifi", around, false)}
	device := col(7, center(onTop(newBox(colNeutral, colNone, 15), fixed(58, 58, newIcon("laptop", 27, colText)))),
		center(newText("This computer", 12, colMuted, medium, oneLine)))
	d.Container = container.New(diagramLayout{}, d.exit.wire, d.direct.wire, device, d.exit.card, d.direct.card,
		d.exit.label.Container, d.direct.label.Container)
	return d
}

const (
	wayHeight   = 84 // at least
	wayGap      = 20
	deviceWidth = 92
)

type diagramLayout struct{}

// cards returns the size of a card.
func (diagramLayout) cards(o []fyne.CanvasObject, w float32) (float32, float32) {
	cw := min(max(w*.46, 250), 330)
	return cw, max(wayHeight, heightOf(o[3], cw), heightOf(o[4], cw))
}

func (l diagramLayout) heightFor(o []fyne.CanvasObject, w float32) float32 {
	_, h := l.cards(o, w)
	return 2*h + wayGap
}
func (l diagramLayout) MinSize(o []fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(360, l.heightFor(o, 360))
}
func (l diagramLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	cards, high := l.cards(o, s.Width)
	wires := s.Width - deviceWidth - cards
	mid := s.Height / 2
	// The device's icon, not its caption, is level with the middle.
	place(o[2], 0, mid-29, deviceWidth, heightOf(o[2], deviceWidth))
	place(o[3], s.Width-cards, 0, cards, high)
	place(o[4], s.Width-cards, s.Height-high, cards, high)
	start := float32(deviceWidth) - 12
	top := high / 2
	place(o[0], start, top-4, wires+12, mid-top+8)
	place(o[1], start, mid-4, wires+12, mid-top+8)
	for i := range 2 {
		l, w := o[5+i], o[i].(*wire)
		m, at := l.MinSize(), w.at(.76).Add(w.Position())
		place(l, at.X-m.Width/2, at.Y-m.Height/2, m.Width, m.Height)
	}
}

// wire is the line from the computer to a card.
type wire struct {
	widget.BaseWidget
	up    bool
	color fyne.ThemeColorName
	width float32
}

func newWire(up bool) *wire {
	w := &wire{up: up, color: colFaint, width: 2}
	w.ExtendBaseWidget(w)
	return w
}

func (w *wire) paint(c fyne.ThemeColorName, width float32) {
	if w.color != c || w.width != width {
		w.color, w.width = c, width
		w.Refresh()
	}
}

// points are the start, the control points and the end of the curve.
func (w *wire) points() [4]fyne.Position {
	s := w.Size()
	from, to := s.Height-4, float32(4)
	if !w.up {
		from, to = to, from
	}
	return [4]fyne.Position{fyne.NewPos(0, from), fyne.NewPos(s.Width*.38, from), fyne.NewPos(s.Width*.12, to), fyne.NewPos(s.Width-4, to)}
}

// at returns the point at t, from 0 to 1.
func (w *wire) at(t float32) (out fyne.Position) {
	u := 1 - t
	for i, f := range []float32{u * u * u, 3 * u * u * t, 3 * u * t * t, t * t * t} {
		p := w.points()[i]
		out = out.AddXY(p.X*f, p.Y*f)
	}
	return out
}

func (w *wire) CreateRenderer() fyne.WidgetRenderer {
	line := canvas.NewCubicBezierCurve(fyne.Position{}, fyne.Position{}, fyne.Position{}, fyne.Position{}, nil)
	end := canvas.NewCircle(nil)
	layout := func(s fyne.Size) {
		p := w.points()
		line.Resize(s)
		line.StartPoint, line.ControlPoints, line.EndPoint = p[0], []fyne.Position{p[1], p[2]}, p[3]
		place(end, p[3].X-4, p[3].Y-4, 8, 8)
	}
	update := func() {
		line.StrokeColor, line.StrokeWidth = theme.Color(w.color), w.width
		end.FillColor = theme.Color(w.color)
		line.Refresh()
		end.Refresh()
	}
	update()
	return &render{
		objs:    func() []fyne.CanvasObject { return []fyne.CanvasObject{line, end} },
		layout:  layout,
		min:     func() fyne.Size { return fyne.Size{} },
		refresh: func() { layout(w.Size()); update(); canvas.Refresh(w) },
	}
}

// show makes the way look used, or not.
func (w *way) show(label, detail string, used bool, a *ipc.Address) {
	t, line := w.tone, float32(3)
	if !used {
		t, line = neutral, 1.5
	}
	c := t.fg
	if !used {
		c = colFaint
	}
	w.wire.paint(c, line)
	w.label.set(label, t)
	w.tile.set(w.pic, t)
	w.detail.set(detail)
	w.ip.set("")
	w.land.Hide()
	switch {
	case a == nil:
	case a.Error != "":
		w.wire.paint(colDanger, 2)
		w.ip.paint(colDanger)
		w.ip.set(a.Error)
	default:
		w.ip.paint(colText)
		w.ip.set(splitIP(a.IP))
		w.land.set(a.Country, neutral)
		w.land.Hidden = a.Country == ""
	}
}

// fail marks the way as not working.
func (w *way) fail(label string) {
	w.wire.paint(colDanger, 2)
	w.label.set(label, danger)
}

// splitIP breaks a long IPv6 address in the middle.
func splitIP(ip string) string {
	if parts := strings.Split(ip, ":"); len(ip) > 24 && len(parts) > 4 {
		return strings.Join(parts[:4], ":") + ":\n" + strings.Join(parts[4:], ":")
	}
	return ip
}

func (d *diagram) set(s *ipc.State) {
	var exitIP, directIP *ipc.Address
	on := s.Tailscale.Phase == tailnet.Active
	if s.Verified != nil && on {
		exitIP, directIP = &s.Verified.Exit, &s.Verified.Direct
	}
	listed := 0
	for _, r := range s.List() {
		if !r.Off {
			listed++
		}
	}
	rest, list := "Everything else", ruleCount(listed)
	exit, direct := "Everything", "Not used"
	switch {
	case !on:
		exit, direct = direct, exit
	case !s.Splitting():
	case byHand(s):
		exit, direct = rest, "By proxy only"
	case s.Mode == rules.Include:
		exit, direct = list, rest
	default:
		exit, direct = rest, list
	}
	place := "None in use"
	if on {
		place = exitPlace(s.Tailscale)
	}
	d.exit.show(exit, place, on, exitIP)
	d.direct.show(direct, cmp.Or(s.Network.Name, "This network"), !on || s.Splitting(), directIP)
	switch {
	case !s.Splitting():
	case s.Problem != "":
		d.direct.fail("Blocked")
	case s.SystemProxy.Error != "":
		d.direct.fail("Not applied")
	}
	if on && s.Tailscale.Offline {
		d.exit.fail("Not responding")
	}
}
