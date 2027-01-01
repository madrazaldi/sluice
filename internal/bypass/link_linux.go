package bypass

import (
	"fmt"
	"os"
	"os/exec"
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
	return describe(name, dnsServers(name))
}

// dnsServers asks whatever manages the network. /etc/resolv.conf is no help: it
// usually names a local stub or Tailscale's resolver.
func dnsServers(name string) []string {
	if out, err := exec.Command("resolvectl", "dns", name).Output(); err == nil {
		if s := parseResolvectl(string(out)); len(s) > 0 {
			return s
		}
	}
	if out, err := exec.Command("nmcli", "-g", "IP4.DNS,IP6.DNS", "device", "show", name).Output(); err == nil {
		if s := parseNmcli(string(out)); len(s) > 0 {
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
