package bypass

import (
	"net"
	"strings"
)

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

// parseSSID returns the Wi-Fi network in the output of "ipconfig getsummary".
func parseSSID(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), " : "); ok && k == "SSID" && v != "<redacted>" {
			return v
		}
	}
	return ""
}

// parseRouteGet returns the gateway in the output of "route get".
func parseRouteGet(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), ": "); ok && k == "gateway" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// parseARP returns the hardware address in "? (192.0.2.1) at 0:1b:2c:3:4:5 on
// en0 ifscope [ethernet]", with leading zeros.
func parseARP(out string) string {
	_, rest, _ := strings.Cut(out, ") at ")
	addr, _, _ := strings.Cut(rest, " ")
	parts := strings.Split(addr, ":")
	for i, p := range parts {
		if len(p) == 1 {
			parts[i] = "0" + p
		}
	}
	mac, err := net.ParseMAC(strings.Join(parts, ":"))
	if err != nil {
		return ""
	}
	return mac.String()
}
