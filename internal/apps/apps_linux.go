package apps

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

func dataDirs() []string {
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		h, _ := os.UserHomeDir()
		home = filepath.Join(h, ".local/share")
	}
	dirs := os.Getenv("XDG_DATA_DIRS")
	if dirs == "" {
		dirs = "/usr/local/share:/usr/share"
	}
	out := append([]string{home}, filepath.SplitList(dirs)...)
	return append(out, filepath.Join(home, "flatpak/exports/share"), "/var/lib/flatpak/exports/share", "/var/lib/snapd/desktop")
}

func installed() (out []App) {
	icons := iconIndex()
	seen := map[string]bool{}
	for _, d := range dataDirs() {
		root := filepath.Join(d, "applications")
		filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, ".desktop") {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			id := strings.TrimSuffix(strings.ReplaceAll(rel, "/", "-"), ".desktop")
			if seen[id] { // overridden by a directory that goes first
				return nil
			}
			seen[id] = true
			b, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			if a, ok := parseDesktop(id, string(b)); ok {
				if !filepath.IsAbs(a.Icon) {
					a.Icon = icons[a.Icon]
				}
				if filepath.Ext(a.Icon) != ".png" {
					a.Icon = ""
				}
				out = append(out, a)
			}
			return nil
		})
	}
	return out
}

// parseDesktop reads a desktop entry. ok is false if it is not shown in menus.
func parseDesktop(id, text string) (a App, ok bool) {
	kv := map[string]string{}
	section := ""
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			section = l
		} else if k, v, ok := strings.Cut(l, "="); ok && section == "[Desktop Entry]" {
			kv[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	if kv["Type"] != "Application" || kv["NoDisplay"] == "true" || kv["Hidden"] == "true" || kv["Terminal"] == "true" {
		return a, false
	}
	a = App{Name: kv["Name"], Icon: kv["Icon"], Exec: splitExec(kv["Exec"])}
	if len(a.Exec) == 0 {
		return a, false
	}
	switch {
	case kv["X-Flatpak"] != "":
		a.Rule = kv["X-Flatpak"]
	case kv["X-SnapInstanceName"] != "":
		a.Rule = "/snap/bin/" + kv["X-SnapInstanceName"]
	default:
		a.Rule = program(id, a.Exec)
	}
	return a, true
}

// runtimes are programs that run others. A rule for one would apply to all of
// those.
var runtimes = regexp.MustCompile(`^(sh|bash|dash|zsh|fish|busybox|python|pypy|perl|ruby|node|nodejs|bun|deno|java|gjs|gjs-console|electron|mono|wine|wine64|lua|luajit|php|qml|tclsh|wish)[0-9.]*$`)

// program returns the one that a command ends up running. That cannot be
// told of scripts; the desktop then runs them in a unit named after the
// entry's id, which is a rule as well.
func program(id string, cmd []string) string {
	for len(cmd) > 1 && (filepath.Base(cmd[0]) == "env" || strings.Contains(cmd[0], "=")) {
		cmd = cmd[1:]
	}
	p, err := exec.LookPath(cmd[0])
	if err != nil {
		return ""
	}
	if p, err = filepath.EvalSymlinks(p); err != nil {
		return ""
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := make([]byte, 4)
	f.Read(head)
	if runtimes.MatchString(filepath.Base(p)) || !bytes.Equal(head, []byte("\x7fELF")) {
		return id
	}
	return p
}

// splitExec splits an Exec line and drops the placeholders for files.
func splitExec(s string) (out []string) {
	var cur strings.Builder
	quoted, started := false, false
	flush := func() {
		if w := cur.String(); started && (len(w) != 2 || w[0] != '%' || w == "%%") && w != "@@" && w != "@@u" {
			out = append(out, strings.ReplaceAll(w, "%%", "%"))
		}
		cur.Reset()
		started = false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			quoted, started = !quoted, true
		case c == '\\' && quoted && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case c == ' ' && !quoted:
			flush()
		default:
			started = true
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// iconIndex maps icon names to PNG files of a size that looks good in a list.
func iconIndex() map[string]string {
	out := map[string]string{}
	for _, d := range dataDirs() {
		for _, size := range []string{"64x64", "128x128", "48x48", "256x256", "96x96", "512x512", "32x32"} {
			files, _ := filepath.Glob(filepath.Join(d, "icons/hicolor", size, "apps/*.png"))
			for _, f := range files {
				if name := strings.TrimSuffix(filepath.Base(f), ".png"); out[name] == "" {
					out[name] = f
				}
			}
		}
		files, _ := filepath.Glob(filepath.Join(d, "pixmaps/*.png"))
		for _, f := range files {
			if name := strings.TrimSuffix(filepath.Base(f), ".png"); out[name] == "" {
				out[name] = f
			}
		}
	}
	return out
}
