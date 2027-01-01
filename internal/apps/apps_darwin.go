package apps

import (
	"os"
	"path/filepath"
	"strings"
)

func installed() (out []App) {
	dirs := []string{"/Applications", "/Applications/Utilities", "/System/Applications", "/System/Applications/Utilities", "/System/Cryptexes/App/System/Applications"}
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, "Applications"))
	}
	for _, d := range dirs {
		bundles, _ := filepath.Glob(filepath.Join(d, "*.app"))
		for _, b := range bundles {
			a := App{Name: strings.TrimSuffix(filepath.Base(b), ".app"), Rule: b, Exec: []string{"/usr/bin/open", "-n", b}}
			if icons, _ := filepath.Glob(filepath.Join(b, "Contents/Resources/*.icns")); len(icons) > 0 {
				a.Icon = icons[0]
				for _, i := range icons {
					if strings.EqualFold(filepath.Base(i), "AppIcon.icns") {
						a.Icon = i
					}
				}
			}
			out = append(out, a)
		}
	}
	return out
}
