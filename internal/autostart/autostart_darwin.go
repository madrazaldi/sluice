package autostart

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
)

const label = "io.github.madrazaldi.sluice"

func files() []string {
	h, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(h, "Library/LaunchAgents", label+".plist")}
}

func enable(exe string) error {
	f := files()
	if f == nil {
		return os.ErrNotExist
	}
	return write(f[0], agent(exe))
}

func before() {}

// agent is read by launchd at the next login. It starts sluice again after a
// crash, but not after quitting.
func agent(exe string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(exe))
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>Label</key><string>` + label + `</string>
	<key>ProgramArguments</key><array><string>` + b.String() + `</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>LimitLoadToSessionType</key><string>Aqua</string>
	<key>ProcessType</key><string>Interactive</string>
</dict></plist>
`
}
