package tunnel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
)

func TestPick(t *testing.T) {
	zrh, sto, mma := position{47.4, 8.5}, position{59.3, 18.1}, position{55.6, 13.0}
	exits := []Exit{
		{ID: "zrh1", CountryCode: "CH", CityCode: "ZRH", Position: zrh, Priority: 50, Online: true},
		{ID: "zrh2", CountryCode: "CH", CityCode: "ZRH", Position: zrh, Priority: 10, Online: true},
		{ID: "sto1", CountryCode: "SE", CityCode: "STO", Position: sto, Priority: 100, Online: true},
		{ID: "mma1", CountryCode: "SE", CityCode: "MMA", Position: mma, Priority: 5, Online: true},
		{ID: "got1", CountryCode: "SE", CityCode: "GOT", Priority: 200, Online: false},
	}
	milan := &position{45.5, 9.2}
	type ids = map[tailcfg.StableNodeID]bool
	for _, c := range []struct {
		name    string
		sel     Selection
		current tailcfg.StableNodeID
		home    *position
		avoid   ids
		want    tailcfg.StableNodeID
	}{
		{"highest priority", Selection{}, "", nil, nil, "sto1"},
		{"nearest wins over priority", Selection{}, "", milan, nil, "zrh1"},
		{"nearest city of a country", Selection{CountryCode: "SE"}, "", milan, nil, "mma1"},
		{"country", Selection{CountryCode: "CH"}, "", nil, nil, "zrh1"},
		{"keeps current", Selection{CountryCode: "CH"}, "zrh2", milan, nil, "zrh2"},
		{"leaves current if it no longer fits", Selection{CountryCode: "SE"}, "zrh2", nil, nil, "sto1"},
		{"avoids broken", Selection{CountryCode: "CH"}, "", nil, ids{"zrh1": true}, "zrh2"},
		{"unless all are", Selection{"SE", "STO"}, "", nil, ids{"sto1": true}, "sto1"},
		{"offline", Selection{"SE", "GOT"}, "", nil, nil, ""},
	} {
		got, ok := pick(exits, c.sel, c.current, c.home, c.avoid)
		if got.ID != c.want || ok != (c.want != "") {
			t.Errorf("%s: got %q, %v; want %q", c.name, got.ID, ok, c.want)
		}
	}
}

// dnsServer answers A queries over UDP with TC set and over TCP with the data.
func dnsServer(t *testing.T, queries *atomic.Int32) netip.AddrPort {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp", ln.Addr().String())
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { ln.Close(); pc.Close() })
	answer := func(b []byte, tcp bool) []byte {
		queries.Add(1)
		var m dnsmessage.Message
		if m.Unpack(b) != nil {
			return nil
		}
		m.Response = true
		q := m.Questions[0]
		switch {
		case strings.HasPrefix(q.Name.String(), "missing."):
			m.RCode = dnsmessage.RCodeNameError
		case q.Type == dnsmessage.TypeA && !tcp:
			m.Truncated = true
		case q.Type == dnsmessage.TypeA:
			m.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 60},
				Body:   &dnsmessage.AResource{A: [4]byte{203, 0, 113, 1}},
			}}
		}
		out, _ := m.Pack()
		return out
	}
	go func() {
		b := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			pc.WriteTo([]byte("garbage"), from) // must be ignored
			pc.WriteTo(answer(b[:n], false), from)
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b := make([]byte, 1500)
			n, _ := c.Read(b)
			out := answer(b[2:n], true)
			c.Write(append([]byte{byte(len(out) >> 8), byte(len(out))}, out...))
			c.Close()
		}
	}()
	return netip.MustParseAddrPort(ln.Addr().String())
}

func TestResolver(t *testing.T) {
	var queries atomic.Int32
	r := &resolver{server: dnsServer(t, &queries), dial: func(ctx context.Context, network string, a netip.AddrPort) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, a.String())
	}}
	ips, err := r.lookup(t.Context(), "example.com")
	if err != nil || len(ips) != 1 || ips[0].String() != "203.0.113.1" {
		t.Fatalf("lookup: %v, %v", ips, err)
	}
	n := queries.Load()
	if _, err := r.lookup(t.Context(), "example.com"); err != nil || queries.Load() != n {
		t.Errorf("second lookup was not cached: %v", err)
	}
	r.flush()
	if r.lookup(t.Context(), "example.com"); queries.Load() == n {
		t.Error("flush did not clear the cache")
	}
	if _, err := r.lookup(t.Context(), "missing.example"); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Errorf("missing name: %v", err)
	}
}

// Names must not lead into the tailnet, however their DNS is set up.
func TestDialRefusesNonPublicAddresses(t *testing.T) {
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("100.101.102.103"), netip.MustParseAddr("::ffff:10.0.0.1")}, nil
	}
	dial := func(context.Context, string, netip.AddrPort) (net.Conn, error) {
		t.Error("dialed")
		return nil, errors.New("x")
	}
	if _, err := dialResolved(t.Context(), "tcp", "rebind.example:80", lookup, dial); err == nil {
		t.Error("want error")
	}
}

// With no exit in place, connections must fail rather than use the host's
// network, which is what tsnet.Server.Dial does.
func TestNoFallbackToHostNetwork(t *testing.T) {
	web := httptest.NewServer(http.NotFoundHandler())
	defer web.Close()
	control := httptest.NewServer(http.NotFoundHandler()) // never lets the node in
	defer control.Close()
	tun := &Tunnel{srv: &tsnet.Server{
		Dir: t.TempDir(), Hostname: "test", ControlURL: control.URL, Ephemeral: true,
		Logf: func(string, ...any) {}, UserLogf: func(string, ...any) {},
	}}
	if err := tun.srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer tun.srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	c, err := tun.dialNetstack(ctx, "tcp", netip.MustParseAddrPort(web.Listener.Addr().String()))
	if err == nil {
		c.Close()
		t.Fatal("reached a host address without a tunnel")
	}
	tun.status = Status{Phase: NeedsLogin}
	if _, err := tun.Dial(t.Context(), "tcp", "example.com:80"); !errors.Is(err, ErrNotReady) {
		t.Errorf("Dial while logged out: %v", err)
	}
}
