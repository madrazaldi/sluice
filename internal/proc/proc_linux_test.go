package proc

import (
	"net/netip"
	"testing"
)

func TestParseSockets(t *testing.T) {
	v4 := "sl  local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n" +
		"0: 0100007F:4D80 08080808:01BB 01 00000000:00000000 00:00000000 00000000 1000 0 4242 1\n" +
		"1: 0100007F:4D81 00000000:0000 06 00000000:00000000 00:00000000 00000000 1000 0 0 1\n"
	got := parseSockets([]byte(v4))
	if len(got) != 1 || got[0].local != netip.MustParseAddrPort("127.0.0.1:19840") || got[0].remote != netip.MustParseAddrPort("8.8.8.8:443") || got[0].uid != 1000 || got[0].inode != "4242" {
		t.Errorf("got %+v", got)
	}
	if a, ok := parseAddr("0000000000000000FFFF00000100007F:0050"); !ok || a != netip.MustParseAddrPort("127.0.0.1:80") {
		t.Errorf("mapped address: %v", a)
	}
}

func TestUnitApp(t *testing.T) {
	for in, want := range map[string]string{
		`0::/user.slice/app.slice/app-google\x2dchrome@0a1b.service`:        "google-chrome",
		`0::/user.slice/app.slice/app-gnome-firefox-1234.scope`:             "firefox",
		`0::/user.slice/app.slice/app-org.kde.konsole-1234.scope`:           "org.kde.konsole",
		`0::/user.slice/app.slice/app-com.rtosta.zapzap@autostart.service`:  "com.rtosta.zapzap",
		`0::/user.slice/app.slice/app-flatpak-org.mozilla.firefox-12.scope`: "org.mozilla.firefox",
		`0::/user.slice/user-1000.slice/session-2.scope`:                    "",
		`0::/system.slice/sshd.service`:                                     "",
		`0::/user.slice/app.slice/app-x.slice`:                              "",
	} {
		if got := unitApp(in); got != want {
			t.Errorf("%s: %q; want %q", in, got, want)
		}
	}
	if got := flatpakID("[Application]\nname=org.mozilla.firefox\nruntime=x\n\n[Instance]\nname=no\n"); got != "org.mozilla.firefox" {
		t.Errorf("flatpak: %q", got)
	}
}
