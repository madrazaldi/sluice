package autostart

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const unitName = "sluice.service"

var systemctl = func(args ...string) error { // replaced by tests
	return exec.Command("systemctl", append([]string{"--user"}, args...)...).Run()
}

// files returns the systemd unit, which also restarts sluice after a crash, and
// the desktop entry for systems without systemd.
func files() []string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(dir, "systemd/user", unitName), filepath.Join(dir, "autostart/sluice.desktop")}
}

func enable(exe string) error {
	f := files()
	if f == nil {
		return os.ErrNotExist
	}
	if systemctl("show-environment") == nil {
		if err := write(f[0], unit(exe)); err != nil {
			return err
		}
		if systemctl("daemon-reload") == nil && systemctl("enable", unitName) == nil {
			os.Remove(f[1])
			return nil
		}
		before()
		os.Remove(f[0])
	}
	return write(f[1], entry(exe))
}

func before() { systemctl("disable", unitName) }

func quote(exe string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(exe) + `"`
}

// unit starts sluice with the desktop. The settings are restored even if it
// crashes for good.
func unit(exe string) string {
	q := strings.ReplaceAll(quote(exe), "$", "$$")
	return `[Unit]
Description=sluice, split tunneling for Tailscale exit nodes
PartOf=graphical-session.target
After=graphical-session.target

[Service]
ExecStart=` + q + `
ExecStopPost=` + q + ` restore
Restart=on-failure
RestartSec=2

[Install]
WantedBy=graphical-session.target
`
}

func entry(exe string) string {
	// Two layers: a quoted argument inside of a string, each with escapes.
	q := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`", "%", "%%").Replace(exe)
	q = `"` + strings.ReplaceAll(q, `\`, `\\`) + `"`
	return "[Desktop Entry]\nType=Application\nName=sluice\nComment=Split tunneling for Tailscale exit nodes\nExec=" + q + "\nIcon=sluice\n"
}
