// Package browser opens web pages.
package browser

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// Open shows url in the default browser.
func Open(url string) error {
	// Some URLs come from the control server; never hand over anything else.
	if !strings.HasPrefix(url, "https://") {
		return fmt.Errorf("refusing to open %q", url)
	}
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "/usr/bin/open"
	}
	cmd := exec.Command(name, url)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
