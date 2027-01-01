package bypass

import (
	"os/exec"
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
	out, err := exec.Command("/usr/sbin/scutil", "--nwi").Output()
	if err != nil {
		return link{}, err
	}
	name := parseNWI(string(out))
	if name == "" {
		return link{}, errOffline
	}
	dns, _ := exec.Command("/usr/sbin/scutil", "--dns").Output()
	return describe(name, parseScutilDNS(string(dns), name))
}

func checkLink(link) error { return nil }
