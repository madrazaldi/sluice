package bypass

import (
	"strings"

	"golang.org/x/sys/unix"
)

func bindSocket(fd int, network string, l link) error {
	if strings.HasSuffix(network, "6") {
		return unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, l.index)
	}
	return unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_BOUND_IF, l.index)
}

func findLink() (link, error) {
	out, err := output("/usr/sbin/scutil", "--nwi")
	if err != nil {
		return link{}, err
	}
	name := parseNWI(out)
	if name == "" {
		return link{}, errOffline
	}
	dns, _ := output("/usr/sbin/scutil", "--dns")
	l, err := describe(name, parseScutilDNS(dns, name))
	l.net = network(name)
	return l, err
}

func network(name string) (n Network) {
	// macOS hides the name from programs without access to the location.
	if out, err := output("/usr/sbin/ipconfig", "getsummary", name); err == nil {
		n.Name = parseSSID(out)
	}
	route, _ := output("/sbin/route", "-n", "get", "-ifscope", name, "default")
	if gw := parseRouteGet(route); gw != "" {
		arp, _ := output("/usr/sbin/arp", "-n", gw)
		n.ID = parseARP(arp)
	}
	return n
}

func checkLink(link) error { return nil }
