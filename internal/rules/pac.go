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
		"apps":    len(s.apps) > 0,
		"nets":    len(s.nets) > 0,
		"both":    s.both,
		"subs":    s.subs,
		"exact":   s.exact,
		"local":   localSuffixes,
	})
	if err != nil {
		panic(err) // only strings and bools; cannot fail
	}
	return bytes.Replace(pacTemplate, []byte("/*DATA*/{}"), data, 1)
}
