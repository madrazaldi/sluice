// Command icon writes the app icon as a PNG or, for a directory ending in
// .iconset, in all sizes that macOS's iconutil wants.
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/madrazaldi/sluice/internal/tray"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: icon FILE.png | DIR.iconset")
	}
	out := os.Args[1]
	files := map[string]int{out: 256}
	if strings.HasSuffix(out, ".iconset") {
		files = map[string]int{}
		if err := os.MkdirAll(out, 0o755); err != nil {
			log.Fatal(err)
		}
		for _, n := range []int{16, 32, 128, 256, 512} {
			files[filepath.Join(out, fmt.Sprintf("icon_%dx%d.png", n, n))] = n
			files[filepath.Join(out, fmt.Sprintf("icon_%dx%d@2x.png", n, n))] = 2 * n
		}
	}
	for name, size := range files {
		if err := os.WriteFile(name, tray.AppIcon(size), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
