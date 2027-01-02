package bypass

import (
	"slices"
	"testing"
)

func TestParseDNSTools(t *testing.T) {
	want := []string{"192.0.2.1", "2001:db8::1"}
	for name, got := range map[string][]string{
		"resolvectl": parseResolvectl("Link 3 (wlan0): 192.0.2.1 2001:db8::1#dns.example\n"),
		"nmcli":      parseNmcli("192.0.2.1\n2001\\:db8\\:\\:1\n"),
		"file":       parseResolvConf("# x\nsearch lan\nnameserver 192.0.2.1\nnameserver 2001:db8::1\n"),
	} {
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := parseResolvectl("Link 3 (wlan0):\n"); len(got) != 0 {
		t.Errorf("none: %v", got)
	}
}

func TestParseRouter(t *testing.T) {
	routes := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0100000A\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"wlan0\t00000000\t0101A8C0\t0003\t0\t0\t600\t00000000\t0\t0\t0\n"
	arp := "IP address       HW type     Flags       HW address            Mask     Device\n" +
		"192.168.1.1      0x1         0x2         AA:bb:cc:dd:ee:ff     *        wlan0\n" +
		"10.0.0.1         0x1         0x0         00:00:00:00:00:00     *        eth0\n"
	if gw := parseGateway(routes, "wlan0"); gw.String() != "192.168.1.1" || parseNeighbor(arp, "wlan0", gw) != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("router: %v", gw)
	}
	if gw := parseGateway(routes, "eth0"); parseNeighbor(arp, "eth0", gw) != "" {
		t.Error("incomplete entry was used")
	}
}
