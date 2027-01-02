package bypass

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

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
		ip := [4]byte{203, 0, 113, 1}
		q := m.Questions[0]
		if strings.HasPrefix(q.Name.String(), "intranet.") {
			ip = [4]byte{127, 0, 0, 1}
		}
		switch {
		case strings.HasPrefix(q.Name.String(), "missing."):
			m.RCode = dnsmessage.RCodeNameError
		case q.Type == dnsmessage.TypeA && !tcp:
			m.Truncated = true
		case q.Type == dnsmessage.TypeA:
			m.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 60},
				Body:   &dnsmessage.AResource{A: ip},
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
	servers := []server{{addr: dnsServer(t, &queries)}}
	r := &resolver{dial: func(ctx context.Context, network string, a netip.AddrPort) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, a.String())
	}}
	ips, err := r.lookup(t.Context(), "example.com", servers, false)
	if err != nil || len(ips) != 1 || ips[0].String() != "203.0.113.1" {
		t.Fatalf("lookup: %v, %v", ips, err)
	}
	n := queries.Load()
	if _, err := r.lookup(t.Context(), "example.com", servers, false); err != nil || queries.Load() != n {
		t.Errorf("second lookup was not cached: %v", err)
	}
	r.flush()
	if r.lookup(t.Context(), "example.com", servers, false); queries.Load() == n {
		t.Error("flush did not clear the cache")
	}
	if _, err := r.lookup(t.Context(), "missing.example", servers, false); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Errorf("missing name: %v", err)
	}
}

var errTied = errors.New("tied to the interface")

// tied returns a Dialer on a fake interface. Its connections fail with errTied,
// which tells them apart from the system's, except those to the DNS server.
func tied(dns netip.AddrPort) *Dialer {
	d := New(func(h string) (bool, error) { return h == "corp.example", nil }, nil, nil)
	d.find = func() (link, error) { return link{name: "fake0", index: 1, dns: []netip.AddrPort{dns}}, nil }
	d.bind = func(_ link, nd *net.Dialer) {
		nd.Control = func(_, address string, _ syscall.RawConn) error {
			if address == dns.String() {
				return nil
			}
			return errTied
		}
	}
	return d
}

func TestDial(t *testing.T) {
	var queries atomic.Int32
	d := tied(dnsServer(t, &queries))
	web, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer web.Close()
	_, port, _ := net.SplitHostPort(web.Addr().String())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, host := range []string{"example.com", "203.0.113.9", "[2001:db8::1]"} {
		if _, err := d.Dial(ctx, "tcp", host+":443"); !errors.Is(err, errTied) {
			t.Errorf("%s: %v; want a connection tied to the interface", host, err)
		}
	}
	// Local addresses, and names that lead to one, use the system's routes.
	for _, host := range []string{"127.0.0.1", "intranet.example"} {
		c, err := d.Dial(ctx, "tcp", host+":"+port)
		if err != nil {
			t.Errorf("%s: %v", host, err)
			continue
		}
		c.Close()
	}
	n := queries.Load()
	if _, err := d.Dial(ctx, "tcp", "corp.example:443"); errors.Is(err, errTied) || queries.Load() != n {
		t.Errorf("asked the wrong DNS server for an internal name: %v", err)
	}
	unknown := errors.New("unknown")
	known := d.InternalName
	d.InternalName = func(string) (bool, error) { return false, unknown }
	if _, err := d.Dial(ctx, "tcp", "maybe.corp.example:443"); !errors.Is(err, unknown) || queries.Load() != n {
		t.Errorf("went on without knowing the internal names: %v", err)
	}
	d.InternalName = known
	d.InternalAddr = func(ip netip.Addr) bool { return ip.String() == "127.0.0.2" }
	if _, err := d.Dial(ctx, "tcp", "127.0.0.2:1"); errors.Is(err, errTied) {
		t.Error("tailnet subnet was not left to the system")
	}
}

func TestDialAddr(t *testing.T) {
	var queries atomic.Int32
	d := tied(dnsServer(t, &queries))
	c, err := d.DialAddr(t.Context(), "udp", DNSAddr)
	if err != nil {
		t.Fatalf("DNS: %v", err)
	}
	c.Close()
	for _, a := range []string{"203.0.113.9:443", "192.168.1.5:80"} {
		if _, err := d.DialAddr(t.Context(), "tcp", netip.MustParseAddrPort(a)); !errors.Is(err, errTied) {
			t.Errorf("%s: %v", a, err)
		}
	}
	for _, a := range []string{"127.0.0.1:80", "100.100.100.100:53", "169.254.169.254:80"} {
		if _, err := d.DialAddr(t.Context(), "tcp", netip.MustParseAddrPort(a)); err == nil || errors.Is(err, errTied) {
			t.Errorf("%s must be refused: %v", a, err)
		}
	}
}

func TestNetworkChange(t *testing.T) {
	changed := make(chan struct{}, 4)
	d := New(nil, nil, func(moved bool) {
		if moved {
			changed <- struct{}{}
		}
	})
	cur, err := link{name: "a"}, error(nil)
	d.find = func() (link, error) { return cur, err }
	next := func() { d.checked = time.Time{}; d.link() }
	next()
	next()
	err = errOffline
	next()
	if d.Check() == nil {
		t.Error("no error while offline")
	}
	cur, err = link{name: "b"}, nil
	next()
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("change was not reported")
	}
	time.Sleep(20 * time.Millisecond)
	if len(changed) != 0 {
		t.Error("reported more than one change")
	}
}

func TestParseScutil(t *testing.T) {
	nwi := `Network information

IPv4 network interface information
   utun4 : flags      : 0x5 (IPv4,DNS)
     en0 : flags      : 0x5 (IPv4,DNS)

Network interfaces: utun4 en0 en7
`
	if got := parseNWI(nwi); got != "en0" {
		t.Errorf("interface: %q", got)
	}
	if got := parseNWI("Network interfaces: utun4\n"); got != "" {
		t.Errorf("interface: %q", got)
	}
	dns := `DNS configuration

resolver #1
  nameserver[0] : 100.100.100.100
  if_index : 22 (utun4)

DNS configuration (for scoped queries)

resolver #1
  search domain[0] : lan
  nameserver[0] : 192.0.2.1
  nameserver[1] : 2001:db8::53
  if_index : 14 (en0)
  flags    : Scoped, Request A records

resolver #2
  nameserver[0] : 100.100.100.100
  if_index : 22 (utun4)
`
	if got := parseScutilDNS(dns, "en0"); !slices.Equal(got, []string{"192.0.2.1", "2001:db8::53"}) {
		t.Errorf("DNS: %v", got)
	}
}

func TestUsableDNS(t *testing.T) {
	got := usableDNS([]string{"127.0.0.53", "100.100.100.100", "192.0.2.1", "192.0.2.1", "x", "fe80::1%3"})
	if len(got) != 2 || got[0].String() != "192.0.2.1:53" || got[1].String() != "[fe80::1%3]:53" {
		t.Errorf("got %v", got)
	}
}

// TestLive uses the real network interface and the internet.
func TestLive(t *testing.T) {
	if os.Getenv("SLUICE_TEST_LIVE_BYPASS") == "" {
		t.Skip("set SLUICE_TEST_LIVE_BYPASS=1 to run")
	}
	l, err := findLink()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("interface %s, %d DNS servers, IPv6 %v, router known: %v", l.name, len(l.dns), l.ipv6, l.net.ID != "")
	d := New(nil, nil, nil)
	if err := d.Check(); err != nil {
		t.Logf("check: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c, err := d.Dial(ctx, "tcp", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if len(l.dns) == 0 {
		t.Error("no DNS servers found")
	} else if _, err := d.res.lookup(ctx, "example.com", d.dnsServers(l), l.ipv6); err != nil {
		t.Errorf("asking them: %v", err)
	}
}

// stubDNS answers A queries after a delay, and never AAAA queries.
type stubDNS struct {
	queries, aaaa atomic.Int32
	delay         time.Duration
	rcode         dnsmessage.RCode
	dead          bool
}

func (s *stubDNS) dial(_ context.Context, network string, _ netip.AddrPort) (net.Conn, error) {
	s.queries.Add(1)
	if s.dead {
		return nil, errors.New("unreachable")
	}
	return DNSConn(network, func(ctx context.Context, _ string, q []byte) ([]byte, error) {
		var m dnsmessage.Message
		if err := m.Unpack(q); err != nil {
			return nil, err
		}
		if m.Questions[0].Type == dnsmessage.TypeAAAA {
			s.aaaa.Add(1)
			return nil, errors.New("dropped")
		}
		time.Sleep(s.delay)
		m.Response, m.RCode = true, s.rcode
		if s.rcode == dnsmessage.RCodeSuccess {
			m.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: m.Questions[0].Name, Class: dnsmessage.ClassINET, TTL: 60},
				Body:   &dnsmessage.AResource{A: [4]byte{203, 0, 113, 1}},
			}}
		}
		return m.Pack()
	}), nil
}

var anyServer = []server{{addr: netip.MustParseAddrPort("192.0.2.1:53")}}

func TestLookupDoesNotWaitForAAAA(t *testing.T) {
	stub := &stubDNS{}
	r := &resolver{dial: stub.dial}
	start := time.Now()
	if ips, err := r.lookup(t.Context(), "a.com", anyServer, true); err != nil || len(ips) != 1 {
		t.Fatalf("%v, %v", ips, err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("waited %v for a server that drops AAAA queries", took)
	}
	r.flush()
	asked := stub.aaaa.Load()
	if _, err := r.lookup(t.Context(), "a.com", anyServer, false); err != nil || stub.aaaa.Load() != asked {
		t.Errorf("asked for IPv6 addresses without IPv6: %v", err)
	}
}

func TestLookupsAreShared(t *testing.T) {
	stub := &stubDNS{delay: 50 * time.Millisecond}
	r := &resolver{dial: stub.dial}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := r.lookup(t.Context(), "a.com", anyServer, false); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := stub.queries.Load(); n != 1 {
		t.Errorf("20 simultaneous lookups sent %d queries", n)
	}
}

func TestCacheEviction(t *testing.T) {
	r := &resolver{}
	for i := range maxCache {
		expires := time.Now().Add(time.Hour)
		if i%2 == 0 {
			expires = time.Now().Add(-time.Hour)
		}
		r.store(0, fmt.Sprint(i), cached{expires: expires})
	}
	r.store(0, "new", cached{expires: time.Now().Add(time.Hour)})
	if len(r.cache) != maxCache/2+1 {
		t.Errorf("%d entries left; want those that have not expired", len(r.cache))
	}
	r.flush()
	if r.store(0, "stale", cached{}); len(r.cache) != 0 {
		t.Error("stored an answer from the previous network")
	}
}

// Another router is another network, and an unknown one is never taken for the
// last: its rules could apply to a network that the user does not trust.
func TestRouter(t *testing.T) {
	var moves atomic.Int32
	d := tied(anyServer[0].addr)
	d.OnChange = func(moved bool) {
		if moved {
			moves.Add(1)
		}
	}
	for i, c := range []struct {
		id    string
		err   error
		want  string
		moves int32
	}{
		{"", nil, "", 0}, {"home", nil, "home", 0}, {"", nil, "", 0}, {"home", nil, "home", 0},
		{"", errors.New("offline"), "", 0}, {"", nil, "", 0}, {"cafe", nil, "cafe", 1},
	} {
		d.find = func() (link, error) {
			if c.err != nil {
				return link{}, c.err
			}
			return link{name: "fake0", index: 1, net: Network{ID: c.id, Name: "same"}}, nil
		}
		d.refresh()
		time.Sleep(10 * time.Millisecond)
		if got := d.Network().ID; got != c.want || moves.Load() != c.moves {
			t.Errorf("step %d: %q, moved %d times; want %+v", i, got, moves.Load(), c)
		}
	}
}

// Names that do not exist must not be asked again through the exit node. Dead
// servers must be reported, and only replaced if the user allows it.
func TestDNSFallback(t *testing.T) {
	for _, c := range []struct {
		stub     *stubDNS
		fallback bool
		fellBack bool
	}{
		{&stubDNS{rcode: dnsmessage.RCodeNameError}, true, false},
		{&stubDNS{dead: true}, true, true},
		{&stubDNS{dead: true}, false, false},
	} {
		d := tied(anyServer[0].addr)
		d.res.dial = c.stub.dial
		d.SetDNS(nil, c.fallback)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		_, err := d.lookup(ctx, "missing.invalid")
		cancel()
		if err == nil || d.DNSFellBack() != c.fellBack {
			t.Errorf("%+v: fell back: %v, %v", c, d.DNSFellBack(), err)
		}

		// The same for programs started with "sluice run".
		asked := false
		d.system = func(context.Context, string, []byte) ([]byte, error) { asked = true; return []byte("x"), nil }
		d.setFellBack(!c.fellBack)
		q, _ := (&dnsmessage.Message{Questions: []dnsmessage.Question{{
			Name: dnsmessage.MustNewName("missing.invalid."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
		}}}).Pack()
		ctx, cancel = context.WithTimeout(t.Context(), 8*time.Second)
		_, err = d.Exchange(ctx, "udp", q)
		cancel()
		failed := c.stub.dead && !c.fallback
		if asked != c.fellBack || (err != nil) != failed || (!failed && d.DNSFellBack() != c.fellBack) {
			t.Errorf("%+v: exchange asked the system: %v; fell back: %v, %v", c, asked, d.DNSFellBack(), err)
		}
	}
}

func TestSilentDNS(t *testing.T) {
	d := tied(anyServer[0].addr)
	d.res.dial = (&stubDNS{delay: time.Minute}).dial
	d.SetDNS(nil, true)
	d.system = func(ctx context.Context, _ string, _ []byte) ([]byte, error) { return []byte("x"), ctx.Err() }
	q, _ := (&dnsmessage.Message{Questions: []dnsmessage.Question{{
		Name: dnsmessage.MustNewName("a.com."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
	}}}).Pack()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := d.Exchange(ctx, "udp", q); err != nil || !d.DNSFellBack() {
		t.Errorf("fell back: %v, %v", d.DNSFellBack(), err)
	}

	// Switching the fallback off also counts for queries that are on their way.
	time.AfterFunc(100*time.Millisecond, func() { d.SetDNS(nil, false) })
	d.system = func(context.Context, string, []byte) ([]byte, error) { t.Error("asked the system"); return nil, nil }
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := d.Exchange(ctx, "udp", q); err == nil {
		t.Error("want an error")
	}
}

func TestExchangeFailsOver(t *testing.T) {
	stub := &stubDNS{}
	first := netip.MustParseAddrPort("192.0.2.1:53")
	r := &resolver{dial: func(ctx context.Context, network string, a netip.AddrPort) (net.Conn, error) {
		if a == first {
			return nil, errors.New("down")
		}
		return stub.dial(ctx, network, a)
	}}
	servers := []server{{addr: first}, {addr: netip.MustParseAddrPort("192.0.2.2:53")}}
	if ips, err := r.lookup(t.Context(), "a.com", servers, false); err != nil || len(ips) != 1 {
		t.Errorf("%v, %v", ips, err)
	}
}

func TestRace(t *testing.T) {
	ips := []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.3")}
	var closed atomic.Int32
	dial := func(ctx context.Context, ip netip.Addr) (net.Conn, error) {
		switch ip {
		case ips[0]: // a black hole
			<-ctx.Done()
			return nil, ctx.Err()
		case ips[1]:
			return nil, errors.New("refused")
		}
		c, _ := net.Pipe()
		return countClose{c, &closed}, nil
	}
	start := time.Now()
	c, err := race(t.Context(), ips, 20*time.Millisecond, dial)
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	if closed.Load() != 0 {
		t.Error("closed the winner")
	}
	c.Close()
	if _, err := race(t.Context(), ips[1:2], time.Millisecond, dial); err == nil || err.Error() != "refused" {
		t.Errorf("want the error of the only address, got %v", err)
	}
	// Giving up closes what connects too late.
	ctx, cancel := context.WithCancel(t.Context())
	closed.Store(0)
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if _, err := race(ctx, ips[:2], time.Millisecond, func(ctx context.Context, ip netip.Addr) (net.Conn, error) {
		<-ctx.Done()
		if ip == ips[0] {
			return nil, ctx.Err()
		}
		time.Sleep(50 * time.Millisecond)
		c, _ := net.Pipe()
		return countClose{c, &closed}, nil
	}); err == nil {
		t.Error("connected after giving up")
	}
	for range 100 {
		if closed.Load() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if closed.Load() != 1 {
		t.Error("a late connection stays open")
	}
	a, b := netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("2001:db8::2")
	if got := alternate([]netip.Addr{ips[0], ips[1], a, b}); !slices.Equal(got, []netip.Addr{ips[0], a, ips[1], b}) {
		t.Errorf("order: %v", got)
	}
}

type countClose struct {
	net.Conn
	n *atomic.Int32
}

func (c countClose) Close() error { c.n.Add(1); return c.Conn.Close() }

// A program that hangs while the interface is checked must not hold up
// connections.
func TestLinkDoesNotBlock(t *testing.T) {
	d := New(nil, nil, nil)
	hang := make(chan struct{})
	first := true
	d.find = func() (link, error) {
		if !first {
			<-hang
		}
		first = false
		return link{name: "a"}, nil
	}
	d.link()
	d.checked = time.Now().Add(-10 * time.Second)
	done := make(chan struct{})
	go func() {
		for range 5 {
			if l, err := d.link(); err != nil || l.name != "a" {
				t.Errorf("%+v, %v", l, err)
			}
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("blocked")
	}
	close(hang)
}

func TestParseNetwork(t *testing.T) {
	if got := parseSSID("<dictionary> {\n  BSSID : <redacted>\n  SSID : Home : 5G\n}"); got != "Home : 5G" {
		t.Errorf("SSID: %q", got)
	}
	if got := parseRouteGet("   route to: default\n    gateway: 192.0.2.1\n  interface: en0\n"); got != "192.0.2.1" {
		t.Errorf("gateway: %q", got)
	}
	if got := parseARP("? (192.0.2.1) at 0:1b:2c:3:4:5 on en0 ifscope [ethernet]\n"); got != "00:1b:2c:03:04:05" {
		t.Errorf("address: %q", got)
	}
	if got := parseARP("? (192.0.2.1) at (incomplete) on en0\n"); got != "" {
		t.Errorf("address: %q", got)
	}
}

func BenchmarkLookup(b *testing.B) {
	stub := &stubDNS{}
	r := &resolver{dial: stub.dial}
	b.Run("cached", func(b *testing.B) {
		for b.Loop() {
			r.lookup(b.Context(), "a.com", anyServer, false)
		}
	})
	b.Run("uncached", func(b *testing.B) {
		for b.Loop() {
			r.flush()
			r.lookup(b.Context(), "a.com", anyServer, false)
		}
	})
}

func BenchmarkDial(b *testing.B) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	d := New(nil, nil, nil)
	d.find = func() (link, error) { return link{name: "fake0"}, nil }
	for b.Loop() {
		c, err := d.Dial(b.Context(), "tcp", ln.Addr().String())
		if err != nil {
			b.Fatal(err)
		}
		c.Close()
	}
}
