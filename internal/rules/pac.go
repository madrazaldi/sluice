package rules

import (
	"bytes"
	_ "embed"
	"encoding/json"
)

//go:embed proxy.pac.js
var pacTemplate []byte

// PAC renders the rule set as a proxy auto-config script that sends tunneled
// hosts to proxyAddr (host:port) and everything else direct.
//
// A PAC file sees neither the app nor IP ranges, so connections that depend on
// those are sent to the proxy, which then decides with [Set.Decide]. The script
// may therefore answer PROXY for direct traffic, but never the reverse.
//
// There is deliberately no "; DIRECT" fallback on the proxy branch: if the
// proxy is unavailable, tunneled hosts must fail rather than leak.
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
		"control": controlSuffixes,
	})
	if err != nil {
		panic(err) // only strings and bools; cannot fail
	}
	return bytes.Replace(pacTemplate, []byte("/*DATA*/{}"), data, 1)
}
