package gui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
)

// Fyne asks objects for a minimum size without telling them how wide they will
// be, which does not work for wrapped text. The layouts in this file pass the
// width down and get the height back.

// flexible is an object whose height depends on its width.
type flexible interface{ heightFor(w float32) float32 }

// flexLayout is a layout whose height depends on its width.
type flexLayout interface {
	fyne.Layout
	heightFor(objs []fyne.CanvasObject, w float32) float32
}

func heightOf(o fyne.CanvasObject, w float32) float32 {
	switch o := o.(type) {
	case flexible:
		return o.heightFor(w)
	case *fyne.Container:
		if l, ok := o.Layout.(flexLayout); ok {
			return l.heightFor(o.Objects, w)
		}
	}
	return o.MinSize().Height
}

func place(o fyne.CanvasObject, x, y, w, h float32) {
	o.Move(fyne.NewPos(x, y))
	o.Resize(fyne.NewSize(w, h))
}

func visible(objs []fyne.CanvasObject) (out []fyne.CanvasObject) {
	for _, o := range objs {
		if o.Visible() {
			out = append(out, o)
		}
	}
	return out
}

// colLayout stacks objects. With fill, the last one gets the remaining height.
type colLayout struct {
	gap  float32
	fill bool
}

func col(gap float32, objs ...fyne.CanvasObject) *fyne.Container {
	return container.New(colLayout{gap: gap}, objs...)
}

func (l colLayout) heightFor(objs []fyne.CanvasObject, w float32) (h float32) {
	for i, o := range visible(objs) {
		if i > 0 {
			h += l.gap
		}
		h += heightOf(o, w)
	}
	return h
}

func (l colLayout) MinSize(objs []fyne.CanvasObject) fyne.Size {
	w := float32(0)
	for _, o := range visible(objs) {
		w = max(w, o.MinSize().Width)
	}
	return fyne.NewSize(w, l.heightFor(objs, w))
}

func (l colLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	y := float32(0)
	objs = visible(objs)
	for i, o := range objs {
		h := heightOf(o, size.Width)
		if l.fill && i == len(objs)-1 {
			h = max(size.Height-y, 0)
		}
		place(o, 0, y, size.Width, h)
		y += h + l.gap
	}
}

// growLayout marks an object that shares the free width of a row.
type growLayout struct{}

func grow(o fyne.CanvasObject) *fyne.Container { return container.New(growLayout{}, o) }

func (growLayout) heightFor(objs []fyne.CanvasObject, w float32) float32 { return heightOf(objs[0], w) }
func (growLayout) MinSize(objs []fyne.CanvasObject) fyne.Size            { return objs[0].MinSize() }
func (growLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	place(objs[0], 0, 0, size.Width, size.Height)
}

// rowLayout puts objects next to each other, centered vertically unless top is
// set; with stretch, all get the height of the row. If it is narrower than
// stack, they go below each other.
type rowLayout struct {
	gap          float32
	top, stretch bool
	stack        float32
}

func row(gap float32, objs ...fyne.CanvasObject) *fyne.Container {
	return container.New(rowLayout{gap: gap}, objs...)
}

func (l rowLayout) widths(objs []fyne.CanvasObject, w float32) []float32 {
	out := make([]float32, len(objs))
	free, growing := w-l.gap*float32(max(len(objs)-1, 0)), 0
	for i, o := range objs {
		if c, ok := o.(*fyne.Container); ok {
			if _, ok := c.Layout.(growLayout); ok {
				growing++
				out[i] = -1
				continue
			}
		}
		out[i] = o.MinSize().Width
		free -= out[i]
	}
	for i := range out {
		if out[i] < 0 {
			out[i] = max(free, 0) / float32(growing)
		}
	}
	return out
}

func (l rowLayout) heightFor(objs []fyne.CanvasObject, w float32) (h float32) {
	if w < l.stack {
		return colLayout{gap: l.gap}.heightFor(objs, w)
	}
	objs = visible(objs)
	for i, ow := range l.widths(objs, w) {
		h = max(h, heightOf(objs[i], ow))
	}
	return h
}

func (l rowLayout) MinSize(objs []fyne.CanvasObject) fyne.Size {
	w := float32(0)
	for i, o := range visible(objs) {
		if i > 0 {
			w += l.gap
		}
		w += o.MinSize().Width
	}
	if l.stack > 0 {
		w = colLayout{}.MinSize(objs).Width
	}
	return fyne.NewSize(w, l.heightFor(objs, w))
}

func (l rowLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	if size.Width < l.stack {
		colLayout{gap: l.gap}.Layout(objs, size)
		return
	}
	objs = visible(objs)
	x := float32(0)
	for i, w := range l.widths(objs, size.Width) {
		h, y := heightOf(objs[i], w), float32(0)
		switch {
		case l.stretch:
			h = size.Height
		case !l.top:
			y = (size.Height - h) / 2
		}
		place(objs[i], x, y, w, h)
		x += w + l.gap
	}
}

// insetLayout adds padding.
type insetLayout struct{ x, y float32 }

func inset(x, y float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(insetLayout{x, y}, o)
}

func (l insetLayout) heightFor(objs []fyne.CanvasObject, w float32) float32 {
	return heightOf(objs[0], w-2*l.x) + 2*l.y
}

func (l insetLayout) MinSize(objs []fyne.CanvasObject) fyne.Size {
	return objs[0].MinSize().AddWidthHeight(2*l.x, 2*l.y)
}

func (l insetLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	place(objs[0], l.x, l.y, size.Width-2*l.x, size.Height-2*l.y)
}

// onLayout puts objects on top of each other. The last one decides the size.
type onLayout struct{}

func (onLayout) heightFor(objs []fyne.CanvasObject, w float32) float32 {
	return heightOf(objs[len(objs)-1], w)
}
func (onLayout) MinSize(objs []fyne.CanvasObject) fyne.Size { return objs[len(objs)-1].MinSize() }
func (onLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		place(o, 0, 0, size.Width, size.Height)
	}
}

// belowLayout is onLayout for which the first object decides the size.
type belowLayout struct{ onLayout }

func (belowLayout) heightFor(objs []fyne.CanvasObject, w float32) float32 {
	return heightOf(objs[0], w)
}
func (belowLayout) MinSize(objs []fyne.CanvasObject) fyne.Size { return objs[0].MinSize() }

// fixedLayout has a fixed size. Zero leaves a dimension to the object, which is
// centered.
type fixedLayout struct{ w, h float32 }

func fixed(w, h float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(fixedLayout{w, h}, o)
}

func (l fixedLayout) heightFor(objs []fyne.CanvasObject, w float32) float32 {
	if l.h > 0 {
		return l.h
	}
	return heightOf(objs[0], w)
}

func (l fixedLayout) MinSize(objs []fyne.CanvasObject) fyne.Size {
	w := l.w
	if w == 0 {
		w = objs[0].MinSize().Width
	}
	return fyne.NewSize(w, l.heightFor(objs, w))
}

func (l fixedLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	place(objs[0], 0, 0, size.Width, size.Height)
}

// centerLayout centers an object at its minimum size.
type centerLayout struct{}

func center(o fyne.CanvasObject) *fyne.Container { return container.New(centerLayout{}, o) }

func (centerLayout) heightFor(objs []fyne.CanvasObject, w float32) float32 {
	return heightOf(objs[0], min(w, objs[0].MinSize().Width))
}
func (centerLayout) MinSize(objs []fyne.CanvasObject) fyne.Size { return objs[0].MinSize() }
func (centerLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	w := min(size.Width, objs[0].MinSize().Width)
	h := heightOf(objs[0], w)
	place(objs[0], (size.Width-w)/2, (size.Height-h)/2, w, h)
}

// pageLayout pads the content of a page and limits its width. In a scroll
// container, width must be set to that of the container.
type pageLayout struct{ width float32 }

const maxPage = 900

func (l *pageLayout) bounds(w float32) (x, inner float32) {
	pad := float32(28)
	if w < 600 {
		pad = 20
	}
	inner = min(w-2*pad, maxPage)
	return (w - inner) / 2, inner
}

func (l *pageLayout) MinSize(objs []fyne.CanvasObject) fyne.Size {
	_, w := l.bounds(l.width)
	return fyne.NewSize(0, heightOf(objs[0], w)+48)
}

func (l *pageLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	x, w := l.bounds(size.Width)
	place(objs[0], x, 24, w, size.Height-48)
}

// scrollLayout tells a page in a scroll container how wide it is.
type scrollLayout struct{ page *pageLayout }

func (l scrollLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (l scrollLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	changed := l.page.width != size.Width
	l.page.width = size.Width
	place(objs[0], 0, 0, size.Width, size.Height)
	if changed {
		objs[0].Refresh()
	}
}

// scrolling makes a page that scrolls.
func scrolling(content fyne.CanvasObject) fyne.CanvasObject {
	l := &pageLayout{}
	return container.New(scrollLayout{l}, container.NewVScroll(container.New(l, content)))
}

// bodyLayout is for a scroll container that is as high as its content if there
// is room. It is a bit wider, for the scroll bar and so that no border is cut.
type bodyLayout struct {
	content fyne.CanvasObject
	width   float32
}

// heightFor leaves a pixel, or rounding could make the scroll bar show up.
func (l *bodyLayout) heightFor(_ []fyne.CanvasObject, w float32) float32 {
	return heightOf(l.content, w) + 1
}
func (l *bodyLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (l *bodyLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	changed := l.width != size.Width
	l.width = size.Width
	place(objs[0], -bleed, 0, size.Width+2*bleed, size.Height)
	if changed {
		objs[0].Refresh()
	}
}

const bleed = 10

// widthLayout gives the content of the scroll container its height.
type widthLayout struct{ *bodyLayout }

func (l widthLayout) MinSize([]fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(0, heightOf(l.content, l.width))
}
func (l widthLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	place(objs[0], bleed, 0, size.Width-2*bleed, size.Height)
}

func scrollBody(content fyne.CanvasObject) (*fyne.Container, *container.Scroll) {
	l := &bodyLayout{content: content}
	s := container.NewVScroll(container.New(widthLayout{l}, content))
	return container.New(l, plain(s)), s
}

// betweenLayout is for the line above a row of a list, in the middle of the gap.
type betweenLayout struct{}

func (betweenLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }
func (betweenLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	place(objs[0], 0, -(theme.Padding()+1)/2, size.Width, 1)
}

// filling makes a page whose last part gets the remaining height.
func filling(gap float32, objs ...fyne.CanvasObject) fyne.CanvasObject {
	return container.New(&pageLayout{}, container.New(colLayout{gap: gap, fill: true}, objs...))
}
