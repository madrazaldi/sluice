package bypass

import (
	"fmt"
	"net/netip"
	"os"
	"strings"

	"golang.org/x/sys/unix"
	"tailscale.com/net/netmon"
)

func bindSocket(fd int, _ string, l link) error { return unix.BindToDevice(fd, l.name) }

// findLink returns the interface of the main routing table's default route.
// Tailscale keeps its routes in a table of its own.
func findLink() (link, error) {
	name, err := netmon.DefaultRouteInterface()
	if err != nil || name == "" {
		return link{}, errOffline
	}
	l, err := describe(name, dnsServers(name))
	l.net = network(name)
	return l, err
}

func network(name string) (n Network) {
	if out, err := output("nmcli", "-g", "GENERAL.CONNECTION", "device", "show", name); err == nil {
		n.Name = strings.ReplaceAll(strings.TrimSpace(out), `\:`, ":")
	}
	routes, _ := os.ReadFile("/proc/net/route")
	arp, _ := os.ReadFile("/proc/net/arp")
	n.ID = parseNeighbor(string(arp), name, parseGateway(string(routes), name))
	return n
}

// parseGateway finds the default route of an interface in /proc/net/route.
func parseGateway(routes, name string) netip.Addr {
	for _, l := range strings.Split(routes, "\n") {
		f := strings.Fields(l)
		if len(f) < 8 || f[0] != name || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		var v uint32
		if _, err := fmt.Sscanf(f[2], "%X", &v); err == nil && v != 0 {
			return netip.AddrFrom4([4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)})
		}
	}
	return netip.Addr{}
}

// parseNeighbor finds the hardware address of ip in /proc/net/arp.
func parseNeighbor(arp, name string, ip netip.Addr) string {
	for _, l := range strings.Split(arp, "\n") {
		f := strings.Fields(l)
		if len(f) == 6 && f[0] == ip.String() && f[5] == name && f[3] != "00:00:00:00:00:00" {
			return strings.ToLower(f[3])
		}
	}
	return ""
}

// dnsServers asks whatever manages the network. /etc/resolv.conf is no help: it
// usually names a local stub or Tailscale's resolver.
func dnsServers(name string) []string {
	if out, err := output("resolvectl", "dns", name); err == nil {
		if s := parseResolvectl(out); len(s) > 0 {
			return s
		}
	}
	if out, err := output("nmcli", "-g", "IP4.DNS,IP6.DNS", "device", "show", name); err == nil {
		if s := parseNmcli(out); len(s) > 0 {
			return s
		}
	}
	// Tailscale keeps the original when it replaces the file.
	for _, f := range []string{"/etc/resolv.pre-tailscale-backup.conf", "/etc/resolv.conf"} {
		b, _ := os.ReadFile(f)
		if s := parseResolvConf(string(b)); len(usableDNS(s)) > 0 {
			return s
		}
	}
	return nil
}

// parseResolvectl parses "Link 3 (wlan0): 192.0.2.1 2001:db8::1%3#name".
func parseResolvectl(out string) (servers []string) {
	_, list, _ := strings.Cut(out, "): ")
	for _, s := range strings.Fields(list) {
		s, _, _ = strings.Cut(s, "#")
		servers = append(servers, s)
	}
	return servers
}

// parseNmcli parses lists separated by " | " and newlines, in which colons are
// escaped.
func parseNmcli(out string) []string {
	out = strings.NewReplacer(`\:`, ":", "|", " ").Replace(out)
	return strings.Fields(out)
}

func parseResolvConf(text string) (servers []string) {
	for _, l := range strings.Split(text, "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "nameserver" {
			servers = append(servers, f[1])
		}
	}
	return servers
}

// checkLink detects strict reverse path filtering. The kernel then drops every
// reply to a bypassed connection, because its own route to the sender leads
// through Tailscale.
func checkLink(l link) error {
	strict := 0
	for _, i := range []string{"all", l.name} {
		b, _ := os.ReadFile("/proc/sys/net/ipv4/conf/" + i + "/rp_filter")
		var v int
		fmt.Sscan(string(b), &v)
		strict = max(strict, v) // the kernel uses the higher of the two
	}
	if strict == 1 {
		return fmt.Errorf("strict reverse path filtering blocks direct connections; "+
			"run: sudo sysctl net.ipv4.conf.%s.rp_filter=2", l.name)
	}
	return nil
}
