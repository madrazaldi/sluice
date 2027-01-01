package sysproxy

import (
	"errors"
	"strings"
)

// services manages the "automatic proxy configuration" of each macOS network
// service. Admin users may change it without elevation.
type services struct{}

func platformBackend() backend { return services{} }

const networksetup = "/usr/sbin/networksetup"

// networksetup reports some failures on stdout with exit status 0.
func ns(args ...string) (string, error) {
	out, err := run(networksetup, args...)
	if err == nil && (strings.HasPrefix(out, "** Error") || strings.Contains(out, "requires admin privileges")) {
		err = errors.New(out)
	}
	return out, err
}

func (services) targets() ([]string, error) {
	out, err := ns("-listallnetworkservices")
	if err != nil {
		return nil, err
	}
	var t []string
	for i, l := range strings.Split(out, "\n") {
		// The first line is an explanation; "*" marks disabled services.
		if i > 0 && l != "" && !strings.HasPrefix(l, "*") {
			t = append(t, l)
		}
	}
	return t, nil
}

func (services) read(t string) (settings, error) {
	out, err := ns("-getautoproxyurl", t)
	if err != nil {
		return nil, err
	}
	s := settings{"url": ""}
	for _, l := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(l, ": ")
		switch k {
		case "URL":
			if v != "(null)" {
				s[savedURL] = v
			}
		case "Enabled":
			s["enabled"] = v
		}
	}
	if s["enabled"] == "Yes" {
		s["url"] = s[savedURL]
	}
	return s, nil
}

func (services) apply(t, url string) error {
	_, err := ns("-setautoproxyurl", t, url) // also enables it
	return err
}

// restore needs two steps to put back an inactive URL, because setting one also
// enables it; see Manager.interrupted.
func (services) restore(t string, s settings) error {
	if u := s[savedURL]; u != "" {
		if _, err := ns("-setautoproxyurl", t, u); err != nil {
			return err
		}
	}
	if s["enabled"] == "Yes" {
		return nil
	}
	_, err := ns("-setautoproxystate", t, "off")
	return err
}
