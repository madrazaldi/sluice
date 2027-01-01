// Package rules decides which traffic goes around Tailscale's exit node.
//
// A [List] names sites (domains and IP ranges) and apps. In [Include] mode only
// traffic matching the list uses the exit node; in [Exclude] mode everything
// except matching traffic does. The list means the same thing in both modes.
//
// The same rule set is evaluated in two places: in Go, by the local proxy, and
// in JavaScript, by the generated PAC file that browsers run. [Set.Decide] is
// the reference; the tests run both against the same hosts to keep them equal.
package rules

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Mode selects how a List is interpreted.
type Mode string

const (
	// Include sends only what is listed through the exit node.
	Include Mode = "include"
	// Exclude sends everything except what is listed through the exit node.
	Exclude Mode = "exclude"
)

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool { return m == Include || m == Exclude }

// List is the user's selection of sites and apps.
type List struct {
	Sites []string `json:"sites"` // see [NormalizeSite]
	Apps  []string `json:"apps"`  // see [NormalizeApp]
}

// App identifies the program behind a connection.
type App struct {
	// Paths are executables that can claim the connection: the process itself
	// and, on macOS, the app responsible for it. Empty means unidentified.
	Paths []string
}

// Decision is the outcome for one connection.
type Decision struct {
	// Bypass means around the exit node. Otherwise the system decides, which
	// means the exit node for everything on the internet.
	Bypass bool
	Reason string // short, human readable
}

// localSuffixes are names of the local network or the tailnet. Those are left to
// the system in either mode.
var localSuffixes = []string{"localhost", "local", "lan", "internal", "home.arpa", "ts.net"}

// Set is an immutable, compiled rule set.
type Set struct {
	mode  Mode
	both  map[string]bool // domain and its subdomains
	subs  map[string]bool // subdomains only
	exact map[string]bool // the domain only
	nets  []netip.Prefix
	apps  []string
}

// NormalizeSite validates a user-entered site and returns its canonical form:
//
//	example.com    the domain and all subdomains
//	*.example.com  subdomains only
//	=example.com   exactly this host
//	192.0.2.1      an IP address
//	192.0.2.0/24   an IP range
//
// A pasted URL is reduced to its host. A leading "www." is dropped, because sites
// load much of their content from other subdomains; "=www.example.com" keeps it.
func NormalizeSite(in string) (string, error) {
	s := strings.TrimSpace(in)
	if s == "" {
		return "", errors.New("empty rule")
	}
	if net, ok := parseNet(s); ok {
		if !IsPublic(net.Addr()) {
			return "", fmt.Errorf("%s is a local or tailnet address; those are not affected", in)
		}
		if net.IsSingleIP() {
			return net.Addr().String(), nil
		}
		return net.String(), nil
	}
	prefix := ""
	switch {
	case strings.HasPrefix(s, "*."):
		prefix, s = "*.", s[2:]
	case strings.HasPrefix(s, "="):
		prefix, s = "=", s[1:]
	case strings.HasPrefix(s, "."):
		s = s[1:]
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" {
			return "", fmt.Errorf("%q is not a valid URL", in)
		}
		s = u.Hostname()
	} else {
		s, _, _ = strings.Cut(s, "/")
		if h, port, ok := strings.Cut(s, ":"); ok && port != "" && strings.Trim(port, "0123456789") == "" {
			s = h
		}
	}
	if _, ok := parseNet(s); ok {
		if prefix != "" {
			return "", fmt.Errorf("%q: wildcards only work with domains", in)
		}
		return NormalizeSite(s)
	}
	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(s, "."))
	if err != nil || host == "" {
		return "", fmt.Errorf("%q is not a valid domain", in)
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return "", fmt.Errorf("%q is not a valid domain", in)
		}
	}
	if len(host) > 253 {
		return "", fmt.Errorf("%q is too long", in)
	}
	if prefix != "*." && !strings.Contains(host, ".") {
		return "", fmt.Errorf("%q has no dot; to match a whole top-level domain use *.%s", in, host)
	}
	if rest, ok := strings.CutPrefix(host, "www."); ok && prefix == "" {
		// Not for names like www.co.uk, where the rest is not one site.
		if _, err := publicsuffix.EffectiveTLDPlusOne(rest); err == nil {
			host = rest
		}
	}
	return prefix + host, nil
}

func parseNet(s string) (netip.Prefix, bool) {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	if ip, err := netip.ParseAddr(s); err == nil && ip.Zone() == "" {
		ip = ip.Unmap()
		return netip.PrefixFrom(ip, ip.BitLen()), true
	}
	return netip.Prefix{}, false
}

// NormalizeApp validates an app rule: either the absolute path of an
// executable or macOS .app bundle, or a bare program name such as "firefox".
func NormalizeApp(in string) (string, error) {
	s := strings.TrimSpace(in)
	if s == "" {
		return "", errors.New("empty rule")
	}
	if strings.ContainsFunc(s, unicode.IsControl) || len(s) > 1024 {
		return "", fmt.Errorf("%q is not a valid app", in)
	}
	if strings.HasPrefix(s, "/") {
		if s = path.Clean(s); s == "/" {
			return "", fmt.Errorf("%q is not an app", in)
		}
		return s, nil
	}
	if strings.Contains(s, "/") {
		return "", fmt.Errorf("%q: use an absolute path or just the program name", in)
	}
	return s, nil
}

// Bundle returns the outermost .app bundle containing p, or "".
func Bundle(p string) string {
	if strings.HasSuffix(p, ".app") && !strings.Contains(p, ".app/") {
		return p
	}
	if i := strings.Index(p, ".app/"); i >= 0 {
		return p[:i+len(".app")]
	}
	return ""
}

func (s *Set) matchApp(a App) (string, bool) {
	for _, rule := range s.apps {
		for _, p := range a.Paths {
			if strings.HasPrefix(rule, "/") {
				if p == rule || (strings.HasSuffix(rule, ".app") && strings.HasPrefix(p, rule+"/")) {
					return path.Base(rule), true
				}
				continue
			}
			bundle := strings.TrimSuffix(path.Base(Bundle(p)), ".app")
			if strings.EqualFold(path.Base(p), rule) || strings.EqualFold(bundle, strings.TrimSuffix(rule, ".app")) {
				return rule, true
			}
		}
	}
	return "", false
}

// Compile builds a Set. Every rule must be valid.
func Compile(mode Mode, list List) (*Set, error) {
	if !mode.Valid() {
		return nil, fmt.Errorf("unknown mode %q", mode)
	}
	s := &Set{mode: mode, both: map[string]bool{}, subs: map[string]bool{}, exact: map[string]bool{}}
	for _, r := range list.Apps {
		n, err := NormalizeApp(r)
		if err != nil {
			return nil, err
		}
		s.apps = append(s.apps, n)
	}
	for _, r := range list.Sites {
		n, err := NormalizeSite(r)
		if err != nil {
			return nil, err
		}
		if net, ok := parseNet(n); ok {
			s.nets = append(s.nets, net)
			continue
		}
		switch {
		case strings.HasPrefix(n, "*."):
			s.subs[n[2:]] = true
		case strings.HasPrefix(n, "="):
			s.exact[n[1:]] = true
		default:
			s.both[n] = true
		}
	}
	return s, nil
}

// Mode returns the mode the set was compiled with.
func (s *Set) Mode() Mode { return s.mode }

// match returns the rule that matches host, if any.
func (s *Set) match(host string) (string, bool) {
	if s.exact[host] {
		return "=" + host, true
	}
	if s.both[host] {
		return host, true
	}
	for rest := host; ; {
		_, after, ok := strings.Cut(rest, ".")
		if !ok {
			return "", false
		}
		if s.both[after] {
			return after, true
		}
		if s.subs[after] {
			return "*." + after, true
		}
		rest = after
	}
}

func hasSuffix(host string, suffixes []string) bool {
	for _, x := range suffixes {
		if host == x || strings.HasSuffix(host, "."+x) {
			return true
		}
	}
	return false
}

// CanonicalHost lower-cases host and strips brackets and the root dot, and
// converts international names to their ASCII form.
func CanonicalHost(host string) string {
	h := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	for i := 0; i < len(h); i++ {
		if h[i] >= 0x80 {
			if a, err := idna.Lookup.ToASCII(h); err == nil {
				return a
			}
			break
		}
	}
	return h
}

// Decide returns where a connection to host (a name or an IP literal) should
// go. app is called only if the answer depends on who is connecting.
func (s *Set) Decide(host string, app func() App) Decision {
	h := CanonicalHost(host)
	if ip, err := netip.ParseAddr(h); err == nil {
		if !IsPublic(ip) {
			return Decision{false, "local or tailnet address"}
		}
		for _, n := range s.nets {
			if n.Contains(ip.Unmap()) {
				return s.listed(n.String())
			}
		}
		return s.decideApp(app)
	}
	if !strings.Contains(h, ".") || hasSuffix(h, localSuffixes) {
		return Decision{false, "local or tailnet name"}
	}
	if rule, ok := s.match(h); ok {
		return s.listed(rule)
	}
	return s.decideApp(app)
}

func (s *Set) listed(rule string) Decision {
	return Decision{s.mode == Exclude, "listed: " + rule}
}

func (s *Set) decideApp(app func() App) Decision {
	if len(s.apps) > 0 && app != nil {
		a := app()
		if rule, ok := s.matchApp(a); ok {
			return s.listed(rule)
		}
		if len(a.Paths) == 0 {
			// It might be one that must not bypass the exit node.
			return Decision{false, "app could not be identified"}
		}
	}
	return Decision{s.mode == Include, "not listed"}
}

var nonPublic = func() (out []netip.Prefix) {
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/3",
		"::/127", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// IsPublic reports whether ip is reachable only over the public internet, i.e.
// is not loopback, private, link-local, multicast or a Tailscale address.
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return ip.IsValid()
}
