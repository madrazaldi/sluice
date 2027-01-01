package bypass

import "strings"

// virtual are name prefixes of macOS interfaces that VPNs create.
var virtual = []string{"utun", "ipsec", "ppp", "tun", "tap", "wg", "feth"}

// parseNWI returns the best physical interface in the output of "scutil --nwi",
// whose last line lists the connected interfaces in order of preference.
func parseNWI(out string) string {
	_, list, _ := strings.Cut(out, "Network interfaces:")
	list, _, _ = strings.Cut(list, "\n")
next:
	for _, name := range strings.Fields(list) {
		for _, v := range virtual {
			if strings.HasPrefix(name, v) {
				continue next
			}
		}
		return name
	}
	return ""
}

// parseScutilDNS returns the DNS servers that "scutil --dns" lists for queries
// scoped to the named interface.
func parseScutilDNS(out, name string) []string {
	_, scoped, _ := strings.Cut(out, "DNS configuration (for scoped queries)")
	for _, block := range strings.Split(scoped, "resolver #") {
		if !strings.Contains(block, "("+name+")") {
			continue
		}
		var servers []string
		for _, l := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(l, " : "); ok && strings.HasPrefix(strings.TrimSpace(k), "nameserver[") {
				servers = append(servers, strings.TrimSpace(v))
			}
		}
		return servers
	}
	return nil
}
