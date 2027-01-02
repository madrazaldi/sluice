package gui

import (
	"bytes"
	"embed"
	"fmt"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// Inter and the Lucide icons; their licenses are next to them.
//
//go:embed assets
var assets embed.FS

func asset(name string) []byte {
	b, err := assets.ReadFile("assets/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

var (
	fontRegular  = fyne.NewStaticResource("Inter-Regular.ttf", asset("fonts/Inter-Regular.ttf"))
	fontMedium   = fyne.NewStaticResource("Inter-Medium.ttf", asset("fonts/Inter-Medium.ttf"))
	fontSemibold = fyne.NewStaticResource("Inter-SemiBold.ttf", asset("fonts/Inter-SemiBold.ttf"))
)

// The names of the colors that Fyne does not have. Everything that goes around
// the exit node has the "around" color, and what goes through it "through".
const (
	colText    = theme.ColorNameForeground
	colPrimary = theme.ColorNamePrimary
	colMuted   = theme.ColorNamePlaceHolder
	colBorder  = theme.ColorNameSeparator

	colNone     fyne.ThemeColorName = "none"
	colSidebar  fyne.ThemeColorName = "sidebar"
	colCard     fyne.ThemeColorName = "card"
	colFaint    fyne.ThemeColorName = "faint" // lines and shapes only
	colNeutral  fyne.ThemeColorName = "neutral-soft"
	colAround   fyne.ThemeColorName = "around"
	colAroundBg fyne.ThemeColorName = "around-soft"
	colThru     fyne.ThemeColorName = "through"
	colThruBg   fyne.ThemeColorName = "through-soft"
	colWarn     fyne.ThemeColorName = "warn"
	colWarnBg   fyne.ThemeColorName = "warn-soft"
	colDanger   fyne.ThemeColorName = "danger"
	colDangerBg fyne.ThemeColorName = "danger-soft"

	colPrimaryLit fyne.ThemeColorName = "primary-lit" // below the pointer
	colKnob       fyne.ThemeColorName = "knob"
)

// tone is a pair of colors: for text and icons, and for the surface below.
type tone struct{ fg, bg fyne.ThemeColorName }

var (
	neutral = tone{colMuted, colNeutral}
	around  = tone{colAround, colAroundBg}
	through = tone{colThru, colThruBg}
	warning = tone{colWarn, colWarnBg}
	danger  = tone{colDanger, colDangerBg}
)

func rgb(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}
}

func rgba(v uint32, a uint8) color.NRGBA {
	c := rgb(v)
	c.A = a
	return c
}

// palette has the light and the dark variant of each color.
var palette = map[fyne.ThemeColorName][2]color.NRGBA{
	theme.ColorNameBackground:          {rgb(0xf4f7f7), rgb(0x0e1316)},
	theme.ColorNameForeground:          {rgb(0x13201f), rgb(0xe8eef1)},
	theme.ColorNamePlaceHolder:         {rgb(0x55666b), rgb(0x93a4ad)},
	theme.ColorNameDisabled:            {rgb(0x93a1a5), rgb(0x5b6a73)},
	theme.ColorNamePrimary:             {rgb(0x0d7a6e), rgb(0x2dd4bf)},
	theme.ColorNameForegroundOnPrimary: {rgb(0xffffff), rgb(0x06201c)},
	theme.ColorNameFocus:               {rgba(0x0d7a6e, 0x33), rgba(0x2dd4bf, 0x3c)},
	theme.ColorNameSelection:           {rgba(0x0d7a6e, 0x38), rgba(0x2dd4bf, 0x48)},
	theme.ColorNameHover:               {rgba(0x10302c, 0x0c), rgba(0xd5f5f0, 0x0d)},
	theme.ColorNamePressed:             {rgba(0x10302c, 0x1c), rgba(0xd5f5f0, 0x20)},
	theme.ColorNameInputBackground:     {rgb(0xffffff), rgb(0x10161a)},
	theme.ColorNameInputBorder:         {rgb(0xc6d1d3), rgb(0x34424b)},
	theme.ColorNameMenuBackground:      {rgb(0xffffff), rgb(0x1b242a)},
	theme.ColorNameOverlayBackground:   {rgb(0xffffff), rgb(0x1b242a)},
	theme.ColorNameSeparator:           {rgb(0xdde4e5), rgb(0x263139)},
	theme.ColorNameShadow:              {rgba(0x0b1a19, 0x30), rgba(0x000000, 0x80)},
	theme.ColorNameScrollBar:           {rgba(0x13201f, 0x50), rgba(0xe8eef1, 0x50)},
	theme.ColorNameScrollBarBackground: {rgba(0, 0), rgba(0, 0)},
	theme.ColorNameError:               {rgb(0xb3261e), rgb(0xff8a80)},

	colNone:     {rgba(0, 0), rgba(0, 0)},
	colSidebar:  {rgb(0xe9eeee), rgb(0x0a0e10)},
	colCard:     {rgb(0xffffff), rgb(0x151c21)},
	colFaint:    {rgb(0xb4c1c4), rgb(0x42515b)},
	colNeutral:  {rgb(0xe9eeee), rgb(0x202a31)},
	colAround:   {rgb(0x0d7a6e), rgb(0x2dd4bf)},
	colAroundBg: {rgb(0xdaf2ee), rgb(0x12332f)},
	colThru:     {rgb(0x4f46c8), rgb(0xa9a4ff)},
	colThruBg:   {rgb(0xe8e7fb), rgb(0x262543)},
	colWarn:     {rgb(0x8a5000), rgb(0xf5b94a)},
	colWarnBg:   {rgb(0xfdf0d9), rgb(0x33270f)},
	colDanger:   {rgb(0xb3261e), rgb(0xff8a80)},
	colDangerBg: {rgb(0xfce8e6), rgb(0x3a1a19)},

	colPrimaryLit: {rgb(0x0a6359), rgb(0x6ce6d6)},
	colKnob:       {rgb(0xffffff), rgb(0xe8eef1)},
}

// look is sluice's theme. It follows the system's choice of light or dark.
type look struct{ force *fyne.ThemeVariant }

func (l look) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	if l.force != nil {
		v = *l.force
	}
	if c, ok := palette[n]; ok {
		if v == theme.VariantLight {
			return c[0]
		}
		return c[1]
	}
	return theme.DefaultTheme().Color(n, v)
}

func (look) Font(s fyne.TextStyle) fyne.Resource {
	switch {
	case s.Monospace || s.Symbol:
		return theme.DefaultTheme().Font(s)
	case s.Bold:
		return fontSemibold
	}
	return fontRegular
}

func (look) Icon(n fyne.ThemeIconName) fyne.Resource { return theme.DefaultTheme().Icon(n) }

func (look) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameText:
		return 14
	case theme.SizeNameInnerPadding:
		return 9
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 8
	case theme.SizeNameModalBlurRadius:
		return 0
	}
	return theme.DefaultTheme().Size(n)
}

// glyph is an icon in a color of the theme. Its name contains the actual color,
// because Fyne caches the drawing by name.
type glyph struct {
	name  string
	color fyne.ThemeColorName
}

func (g glyph) hex() string {
	r, gr, b, _ := theme.Color(g.color).RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, gr>>8, b>>8)
}

func (g glyph) Name() string { return g.name + g.hex() + ".svg" }

func (g glyph) Content() []byte {
	return bytes.ReplaceAll(asset("icons/"+g.name+".svg"), []byte("currentColor"), []byte(g.hex()))
}
