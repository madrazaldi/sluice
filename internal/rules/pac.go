package rules

import (
	"bytes"
	_ "embed"
	"encoding/json"
)

//go:embed proxy.pac.js
var pacTemplate []byte

// PAC renders the rule set as a proxy auto-config script. It sends hosts that
// bypass the exit node to proxyAddr (host:port). For everything else it answers
// DIRECT, which leads to the exit node like any other connection.
//
// A PAC file sees neither the app nor IP ranges, so connections that depend on
// those are sent to the proxy, which then decides with [Set.Decide]. The script
// may therefore answer PROXY for hosts that do not bypass the exit node, but
// never the reverse.
func (s *Set) PAC(proxyAddr string) []byte {
	data, err := json.Marshal(map[string]any{
		"proxy":   "PROXY " + proxyAddr,
		"exclude": s.mode == Exclude,
		"all":     s.all,
		"apps":    len(s.apps) > 0,
		"nets":    len(s.nets) > 0,
		"both":    pacSites(s.both),
		"subs":    pacSites(s.subs),
		"exact":   pacSites(s.exact),
		"local":   s.local,
	})
	if err != nil {
		panic(err) // only strings, numbers and bools; cannot fail
	}
	return bytes.Replace(pacTemplate, []byte("/*DATA*/{}"), data, 1)
}

// What the PAC file knows about a site.
const (
	pacListed  = 1
	pacExcept  = 2
	pacUnknown = 3 // depends on the app
)

func (t *target) pac() int {
	switch {
	case len(t.apps) > 0:
		return pacUnknown
	case t.any.Except:
		return pacExcept
	}
	return pacListed
}

func pacSites(m map[string]*target) map[string]int {
	out := map[string]int{}
	for name, t := range m {
		out[name] = t.pac()
	}
	return out
}
