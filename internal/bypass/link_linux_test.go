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
