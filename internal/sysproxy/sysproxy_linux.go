package sysproxy

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// desktops manages the proxy settings of GNOME-like desktops (GSettings) and
// KDE Plasma (kioslaverc). Browsers read one or the other, depending on the
// desktop, so both are set where present.
type desktops struct{}

func platformBackend() backend { return desktops{} }

const (
	gnome = "gnome"
	kde   = "kde"

	gschema = "org.gnome.system.proxy"
)

func (desktops) targets() (t []string, _ error) {
	if _, err := run("gsettings", "get", gschema, "mode"); err == nil {
		t = append(t, gnome)
	}
	if strings.Contains(os.Getenv("XDG_CURRENT_DESKTOP"), "KDE") {
		if kdeTool("kwriteconfig") != "" {
			t = append(t, kde)
		}
	}
	return t, nil
}

// kdeTool returns the program's name on Plasma 6 or 5, or "".
func kdeTool(name string) string {
	for _, v := range []string{"6", "5"} {
		if _, err := lookPath(name + v); err == nil {
			return name + v
		}
	}
	return ""
}

var lookPath = exec.LookPath // replaced by tests

func kread(key string) (string, error) {
	return run(kdeTool("kreadconfig"), "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key)
}

func kwrite(key, value string) error {
	args := []string{"--file", "kioslaverc", "--group", "Proxy Settings", "--key", key}
	if value == "" {
		args = append(args, "--delete")
	} else {
		args = append(args, value)
	}
	_, err := run(kdeTool("kwriteconfig"), args...)
	return err
}

const kdePAC = "2" // KProtocolManager::PACProxy

func (desktops) read(t string) (settings, error) {
	s := settings{"url": ""}
	switch t {
	case gnome:
		mode, err := run("gsettings", "get", gschema, "mode")
		if err != nil {
			return nil, err
		}
		u, err := run("gsettings", "get", gschema, "autoconfig-url")
		if err != nil {
			return nil, err
		}
		// Kept as GVariant text, which "gsettings set" accepts.
		s["mode"], s["autoconfig-url"] = mode, u
		if mode == "'auto'" {
			s["url"] = strings.Trim(u, "'")
		}
	case kde:
		typ, err := kread("ProxyType")
		if err != nil {
			return nil, err
		}
		u, err := kread("Proxy Config Script")
		if err != nil {
			return nil, err
		}
		s["type"], s["script"] = typ, u
		if typ == kdePAC {
			s["url"] = u
		}
	default:
		return nil, fmt.Errorf("unknown target %q", t)
	}
	return s, nil
}

func (desktops) apply(t, url string) error {
	if t == kde {
		return writeKDE(kv{"Proxy Config Script", url}, kv{"ProxyType", kdePAC})
	}
	return writeGNOME(kv{"autoconfig-url", "'" + url + "'"}, kv{"mode", "'auto'"})
}

func (desktops) restore(t string, s settings) error {
	if t == kde {
		return writeKDE(kv{"ProxyType", s["type"]}, kv{"Proxy Config Script", s["script"]})
	}
	if s == nil {
		s = settings{"mode": "'none'", "autoconfig-url": "''"}
	}
	return writeGNOME(kv{"mode", s["mode"]}, kv{"autoconfig-url", s["autoconfig-url"]})
}

// kv is one setting. The order of writing matters in case the second one fails:
// apply writes the URL first, so that a PAC file is never active without one.
// restore writes the mode first, so that our URL is either still active or has no
// effect any more. Either way it is still there, and restoring can be resumed.
type kv struct{ key, value string }

func writeGNOME(list ...kv) error {
	for _, x := range list {
		if _, err := run("gsettings", "set", gschema, x.key, x.value); err != nil {
			return err
		}
	}
	return nil
}

func writeKDE(list ...kv) error {
	for _, x := range list {
		if err := kwrite(x.key, x.value); err != nil {
			return err
		}
	}
	// Tell running KDE programs. Browsers watch the file instead.
	run("dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration", "string:")
	return nil
}
