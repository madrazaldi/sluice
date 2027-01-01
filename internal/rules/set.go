package rules

import (
	"cmp"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"
)

// target holds the rules for one site.
type target struct {
	apps []Rule // only in these apps; exceptions first
	any  *Rule  // in every app
}

type network struct {
	prefix netip.Prefix
	target
}

// Set is an immutable, compiled rule set.
type Set struct {
	mode  Mode
	both  map[string]*target // domain and its subdomains
	subs  map[string]*target // subdomains only
	exact map[string]*target // the domain only
	nets  []network          // longest prefix first
	apps  []Rule             // every site; exceptions first
	local []string           // names left to the system
	all   bool
}

// Options adjusts how a Set is applied.
type Options struct {
	// Local are more domains that are left to the system, like those of the
	// tailnet's own DNS servers.
	Local []string
	// All makes the PAC file send everything to the proxy, which then sees and
	// decides on every connection.
	All bool
}

// Compile builds a Set. Every rule must be valid.
func Compile(mode Mode, list List) (*Set, error) { return CompileWith(mode, list, Options{}) }

// CompileWith is Compile with options.
func CompileWith(mode Mode, list List, o Options) (*Set, error) {
	if !mode.Valid() {
		return nil, fmt.Errorf("unknown mode %q", mode)
	}
	s := &Set{
		mode: mode, all: o.All, local: append(slices.Clone(localSuffixes), o.Local...),
		both: map[string]*target{}, subs: map[string]*target{}, exact: map[string]*target{},
	}
	for _, r := range list {
		r, err := r.Normalize()
		if err != nil {
			return nil, err
		}
		switch {
		case r.Off:
		case r.Site == "":
			s.apps = addApp(s.apps, r)
		default:
			s.target(r.Site).add(r)
		}
	}
	slices.SortStableFunc(s.nets, func(a, b network) int { return cmp.Compare(b.prefix.Bits(), a.prefix.Bits()) })
	return s, nil
}

// target returns the entry for a normalized site.
func (s *Set) target(site string) *target {
	if p, ok := parseNet(site); ok {
		i := slices.IndexFunc(s.nets, func(n network) bool { return n.prefix == p })
		if i < 0 {
			i = len(s.nets)
			s.nets = append(s.nets, network{prefix: p})
		}
		return &s.nets[i].target
	}
	m, name := s.both, site
	if n, ok := strings.CutPrefix(site, "*."); ok {
		m, name = s.subs, n
	} else if n, ok := strings.CutPrefix(site, "="); ok {
		m, name = s.exact, n
	}
	if m[name] == nil {
		m[name] = &target{}
	}
	return m[name]
}

func (t *target) add(r Rule) {
	if r.App != "" {
		t.apps = addApp(t.apps, r)
	} else {
		t.any = &r
	}
}

func addApp(list []Rule, r Rule) []Rule {
	if r.Except {
		return append([]Rule{r}, list...)
	}
	return append(list, r)
}

// Mode returns the mode the set was compiled with.
func (s *Set) Mode() Mode { return s.mode }

// Idle reports whether the set sends everything through the exit node, so that
// there is nothing to do.
func (s *Set) Idle() bool {
	listed := func(r Rule) bool { return !r.Except }
	if s.mode == Include || s.all || slices.ContainsFunc(s.apps, listed) {
		return false
	}
	some := func(t *target) bool { return (t.any != nil && !t.any.Except) || slices.ContainsFunc(t.apps, listed) }
	for _, m := range []map[string]*target{s.both, s.subs, s.exact} {
		for _, t := range m {
			if some(t) {
				return false
			}
		}
	}
	return !slices.ContainsFunc(s.nets, func(n network) bool { return some(&n.target) })
}

// MatchApp reports whether an app rule names the program a.
func MatchApp(rule string, a App) bool {
	for _, p := range a.Paths {
		if strings.HasPrefix(rule, "/") {
			if p == rule || (strings.HasSuffix(rule, ".app") && strings.HasPrefix(p, rule+"/")) {
				return true
			}
			continue
		}
		bundle := strings.TrimSuffix(path.Base(Bundle(p)), ".app")
		if strings.EqualFold(path.Base(p), rule) || strings.EqualFold(bundle, strings.TrimSuffix(rule, ".app")) {
			return true
		}
	}
	return false
}

// targets calls fn with the entries that match host, most specific first, until
// it returns false.
func (s *Set) targets(host string, fn func(*target) bool) {
	if t := s.exact[host]; t != nil && !fn(t) {
		return
	}
	if t := s.both[host]; t != nil && !fn(t) {
		return
	}
	for {
		_, parent, ok := strings.Cut(host, ".")
		if !ok {
			return
		}
		if t := s.subs[parent]; t != nil && !fn(t) {
			return
		}
		if t := s.both[parent]; t != nil && !fn(t) {
			return
		}
		host = parent
	}
}

// Decide returns where a connection to host (a name or an IP literal) should
// go. app is called only if the answer depends on who is connecting.
func (s *Set) Decide(host string, app func() App) Decision {
	h := CanonicalHost(host)
	var match *Rule
	unknown := false
	// byApp finds the rule that names the program. An unidentified one might be
	// a program that must not go around the exit node.
	byApp := func(list []Rule) *Rule {
		if len(list) == 0 || app == nil {
			return nil
		}
		a := app()
		if len(a.Paths) == 0 {
			unknown = true
			return nil
		}
		for i, r := range list {
			if MatchApp(r.App, a) {
				return &list[i]
			}
		}
		return nil
	}
	try := func(t *target) bool {
		if match = byApp(t.apps); match == nil && !unknown {
			match = t.any
		}
		return match == nil && !unknown
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if !IsPublic(ip) {
			return Decision{Reason: "local or tailnet address"}
		}
		for i := range s.nets {
			if s.nets[i].prefix.Contains(ip.Unmap()) && !try(&s.nets[i].target) {
				break
			}
		}
	} else if !strings.Contains(h, ".") || hasSuffix(h, s.local) {
		return Decision{Reason: "local or tailnet name"}
	} else {
		s.targets(h, try)
	}
	if match == nil && !unknown {
		match = byApp(s.apps)
	}
	switch {
	case unknown:
		return Decision{Reason: "app could not be identified"}
	case match == nil:
		return Decision{Bypass: s.mode == Include, Reason: "not listed"}
	case match.Except:
		return Decision{Bypass: s.mode == Include, Reason: "exception: " + match.Title(), Rule: match}
	}
	return Decision{Bypass: s.mode == Exclude, Reason: "listed: " + match.Title(), Rule: match}
}

// Proxied reports what the PAC file answers for host: whether programs that
// follow it connect through the proxy.
func (s *Set) Proxied(host string) bool {
	h := CanonicalHost(host)
	ip, err := netip.ParseAddr(h)
	isIP := err == nil
	if (isIP && !IsPublic(ip)) || (!isIP && (!strings.Contains(h, ".") || hasSuffix(h, s.local))) {
		return false
	}
	known := 0
	if isIP && len(s.nets) > 0 {
		known = pacUnknown
	} else if !isIP {
		s.targets(h, func(t *target) bool { known = t.pac(); return false })
	}
	switch {
	case s.all, known == pacUnknown:
		return true
	case known == pacListed:
		return s.mode == Exclude
	case known == pacExcept:
		return s.mode == Include
	}
	return s.mode == Include || len(s.apps) > 0
}
