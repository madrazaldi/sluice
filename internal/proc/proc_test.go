package proc

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLookupSelf(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		t.Fatal(err)
	}
	for _, network := range []string{"tcp4", "tcp6"} {
		addr := "127.0.0.1:0"
		if network == "tcp6" {
			addr = "[::1]:0"
		}
		ln, err := net.Listen(network, addr)
		if err != nil {
			t.Logf("skipping %s: %v", network, err)
			continue
		}
		defer ln.Close()
		c, err := net.Dial(network, ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		client := c.LocalAddr().(*net.TCPAddr).AddrPort()
		server := ln.Addr().(*net.TCPAddr).AddrPort()
		if got := Lookup(client, server); !slices.Contains(got.Paths, self) {
			t.Errorf("%s: Lookup = %q; want to contain %q", network, got.Paths, self)
		}
		if got := Lookup(client, netip.AddrPortFrom(server.Addr(), 1)); len(got.Paths) != 0 {
			t.Errorf("%s: wrong server port matched %q", network, got.Paths)
		}
		if other := netip.MustParseAddrPort("127.0.0.9:80"); len(Lookup(client, netip.AddrPortFrom(other.Addr(), server.Port())).Paths) != 0 {
			t.Errorf("%s: wrong server address matched", network)
		}
		if got := Running(); len(got) == 0 {
			t.Errorf("%s: Running is empty", network)
		}
	}
}

func BenchmarkLookup(b *testing.B) {
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	defer ln.Close()
	c, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	for b.Loop() {
		Lookup(c.LocalAddr().(*net.TCPAddr).AddrPort(), ln.Addr().(*net.TCPAddr).AddrPort())
	}
}
