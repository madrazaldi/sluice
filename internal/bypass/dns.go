package bypass

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sync/singleflight"
)

type dialFunc func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)

// resolver is a small stub resolver that talks only through dial. The standard
// library's resolver always asks the servers the system is configured with.
type resolver struct {
	dial dialFunc

	asking singleflight.Group

	mu    sync.Mutex
	gen   int // changes when the cache is flushed
	cache map[string]cached
}

type cached struct {
	ips     []netip.Addr
	err     error
	expires time.Time
}

// server is a DNS server, asked over TLS if secure.
type server struct {
	addr   netip.AddrPort
	secure bool
}

func (s server) String() string {
	if s.secure {
		return "tls://" + s.addr.Addr().String()
	}
	return s.addr.Addr().String()
}

// errNoHost means that the DNS servers did answer: there is no such name, or it
// has no address. Asking others would not help.
var errNoHost = errors.New("no such host")

const (
	maxCache = 2048
	// lookupTimeout applies to a lookup that several connections may share.
	lookupTimeout = 12 * time.Second
	// aaaaDelay is how long to wait for IPv6 addresses once the IPv4 ones are
	// there. Some routers never answer queries for them.
	aaaaDelay = 100 * time.Millisecond
)

func (r *resolver) flush() {
	r.mu.Lock()
	r.cache = nil
	r.gen++
	r.mu.Unlock()
}

// lookup asks servers for the addresses of host and returns them, IPv4 first.
// Without ipv6 it does not ask for IPv6 addresses. Simultaneous lookups of the
// same name share the queries.
func (r *resolver) lookup(ctx context.Context, host string, servers []server, ipv6 bool) ([]netip.Addr, error) {
	r.mu.Lock()
	c, ok := r.cache[host]
	gen := r.gen
	r.mu.Unlock()
	if ok && time.Now().Before(c.expires) {
		return c.ips, c.err
	}
	done := r.asking.DoChan(fmt.Sprint(gen, " ", host), func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
		defer cancel()
		ips, ttl, err := r.ask(ctx, host, servers, ipv6)
		if err == nil || errors.Is(err, errNoHost) {
			r.store(gen, host, cached{ips, err, time.Now().Add(max(ttl, 5*time.Second))})
		}
		return ips, err
	})
	select {
	case x := <-done:
		ips, _ := x.Val.([]netip.Addr)
		return ips, x.Err
	case <-ctx.Done():
		return nil, fmt.Errorf("resolving %s: %w", host, ctx.Err())
	}
}

func (r *resolver) store(gen int, host string, c cached) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen != gen {
		return // it is from another network
	}
	if r.cache == nil {
		r.cache = map[string]cached{}
	}
	if len(r.cache) >= maxCache {
		now := time.Now()
		for k, old := range r.cache {
			if now.After(old.expires) {
				delete(r.cache, k)
			}
		}
		for k := range r.cache { // in random order
			if len(r.cache) < maxCache*3/4 {
				break
			}
			delete(r.cache, k)
		}
	}
	r.cache[host] = c
}

func (r *resolver) ask(ctx context.Context, host string, servers []server, ipv6 bool) ([]netip.Addr, time.Duration, error) {
	type result struct {
		ips []netip.Addr
		ttl time.Duration
		err error
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	query := func(t dnsmessage.Type) chan result {
		ch := make(chan result, 1)
		go func() {
			var x result
			x.ips, x.ttl, x.err = r.query(ctx, host, t, servers)
			ch <- x
		}()
		return ch
	}
	var aaaa chan result
	if ipv6 {
		aaaa = query(dnsmessage.TypeAAAA)
	}
	v4 := <-query(dnsmessage.TypeA)
	v6 := result{ttl: 5 * time.Minute}
	if aaaa != nil && !errors.Is(v4.err, errNoHost) {
		var late <-chan time.Time
		if len(v4.ips) > 0 {
			late = time.After(aaaaDelay)
		}
		select {
		case v6 = <-aaaa:
		case <-late:
			v6.err = errors.New("no answer yet")
		}
	}
	ips := append(slices.Clone(v4.ips), v6.ips...)
	if len(ips) == 0 {
		err := errors.Join(v4.err, v6.err)
		if err == nil {
			err = errNoHost
		}
		return nil, 10 * time.Second, fmt.Errorf("resolving %s: %w", host, err)
	}
	// A failed half is not cached for long, so that it is retried soon.
	ttl := 5 * time.Minute
	for _, x := range []result{v4, v6} {
		if x.err != nil {
			ttl = min(ttl, 30*time.Second)
		} else if len(x.ips) > 0 {
			ttl = min(ttl, x.ttl)
		}
	}
	return ips, ttl, nil
}

func (r *resolver) query(ctx context.Context, host string, t dnsmessage.Type, servers []server) ([]netip.Addr, time.Duration, error) {
	name, err := dnsmessage.NewName(host + ".")
	if err != nil {
		return nil, 0, err
	}
	msg, err := (&dnsmessage.Message{
		Header:    dnsmessage.Header{ID: uint16(rand.Uint32()), RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: name, Type: t, Class: dnsmessage.ClassINET}},
	}).Pack()
	if err != nil {
		return nil, 0, err
	}
	_, resp, err := r.exchange(ctx, "udp", msg, servers)
	if err == nil && resp.Truncated {
		_, resp, err = r.exchange(ctx, "tcp", msg, servers)
	}
	if err != nil {
		return nil, 0, err
	}
	return answers(resp, t)
}

// exchange sends a query to the servers in turn until one answers it.
func (r *resolver) exchange(ctx context.Context, network string, msg []byte, servers []server) ([]byte, *dnsmessage.Message, error) {
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil {
		return nil, nil, err
	}
	q, err := p.Question()
	if err != nil {
		return nil, nil, err
	}
	err = errors.New("the network's DNS servers are unknown")
	for i := range max(3, len(servers)) {
		if len(servers) == 0 || ctx.Err() != nil {
			break
		}
		s := servers[i%len(servers)]
		ask := r.udp
		if s.secure || network == "tcp" {
			ask = r.tcp
		}
		b, xerr := ask(ctx, s, msg, h.ID, q)
		if xerr != nil {
			err = xerr
			continue
		}
		m := parse(b, h.ID, q)
		if i+1 < len(servers) && m.RCode != dnsmessage.RCodeSuccess && m.RCode != dnsmessage.RCodeNameError {
			continue // this one is broken; another may not be
		}
		return b, m, nil
	}
	return nil, nil, errors.Join(err, ctx.Err())
}

// Exchange answers a DNS query of a program started with "sluice run" the way
// bypassed names are looked up, including the fallback.
func (d *Dialer) Exchange(ctx context.Context, network string, query []byte) ([]byte, error) {
	l, err := d.link()
	if err != nil {
		return nil, err
	}
	var m dnsmessage.Message
	if err := m.Unpack(query); err != nil {
		return nil, err
	}
	if !l.ipv6 && len(m.Questions) == 1 && m.Questions[0].Type == dnsmessage.TypeAAAA {
		// Programs would try the addresses first, in vain.
		m.Response, m.RecursionAvailable, m.Additionals = true, true, nil
		return m.Pack()
	}
	d.mu.Lock()
	strict := d.strict
	d.mu.Unlock()
	// Silent servers must leave time for the fallback.
	first, cancel := ctx, context.CancelFunc(func() {})
	if t, ok := ctx.Deadline(); ok && !strict {
		first, cancel = context.WithTimeout(ctx, time.Until(t)/2)
	}
	defer cancel()
	b, resp, err := d.res.exchange(first, network, query, d.dnsServers(l))
	if err == nil && (resp.RCode == dnsmessage.RCodeSuccess || resp.RCode == dnsmessage.RCodeNameError) {
		d.setFellBack(false)
		return b, nil
	}
	d.mu.Lock()
	strict = d.strict // the user may have changed it meanwhile
	d.mu.Unlock()
	if strict || ctx.Err() != nil {
		return b, err
	}
	d.setFellBack(true)
	return d.system(ctx, network, query)
}

// SystemExchange passes a DNS query on to the servers that the system uses, in
// the way that any program would.
func SystemExchange(ctx context.Context, network string, query []byte) ([]byte, error) {
	b, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return nil, err
	}
	var servers []server
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "nameserver" {
			if ip, err := netip.ParseAddr(f[1]); err == nil {
				servers = append(servers, server{addr: netip.AddrPortFrom(ip, 53)})
			}
		}
	}
	r := resolver{dial: func(ctx context.Context, network string, a netip.AddrPort) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, a.String())
	}}
	resp, _, err := r.exchange(ctx, network, query, servers)
	return resp, err
}

// Question returns the name that a DNS query asks for.
func Question(query []byte) string {
	var p dnsmessage.Parser
	if _, err := p.Start(query); err != nil {
		return ""
	}
	q, err := p.Question()
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))
}

// DNSConn returns a connection to a DNS server whose answers come from exchange.
func DNSConn(network string, exchange func(ctx context.Context, network string, query []byte) ([]byte, error)) net.Conn {
	client, srv := net.Pipe()
	stream := strings.HasPrefix(network, "tcp")
	go func() {
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		busy := make(chan struct{}, 64)
		buf := make([]byte, 64<<10)
		for {
			var q []byte
			if stream {
				if _, err := io.ReadFull(srv, buf[:2]); err != nil {
					return
				}
				q = make([]byte, binary.BigEndian.Uint16(buf))
				if _, err := io.ReadFull(srv, q); err != nil {
					return
				}
			} else {
				n, err := srv.Read(buf)
				if err != nil {
					return
				}
				q = bytes.Clone(buf[:n])
			}
			busy <- struct{}{}
			go func() {
				defer func() { <-busy }()
				ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
				defer cancel()
				b, err := exchange(ctx, network, q)
				if err != nil {
					return // the program retries
				}
				if stream {
					b = append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...)
				}
				srv.Write(b)
			}()
		}
	}()
	return client
}

// Addresses returns the name that a DNS response is about, and its addresses.
func Addresses(response []byte) (host string, ips []netip.Addr) {
	var m dnsmessage.Message
	if m.Unpack(response) != nil || len(m.Questions) != 1 {
		return "", nil
	}
	q := m.Questions[0]
	ips, _, _ = answers(&m, q.Type)
	return strings.ToLower(strings.TrimSuffix(q.Name.String(), ".")), ips
}

func (r *resolver) udp(ctx context.Context, s server, msg []byte, id uint16, q dnsmessage.Question) ([]byte, error) {
	c, err := r.dial(ctx, "udp", s.addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(deadline(ctx, 2*time.Second))
	if _, err := c.Write(msg); err != nil {
		return nil, err
	}
	buf := make([]byte, 64<<10)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		if parse(buf[:n], id, q) != nil {
			return buf[:n], nil
		}
	}
}

func (r *resolver) tcp(ctx context.Context, s server, msg []byte, id uint16, q dnsmessage.Question) ([]byte, error) {
	c, err := r.dial(ctx, "tcp", s.addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(deadline(ctx, 5*time.Second))
	if s.secure {
		c = tls.Client(c, &tls.Config{ServerName: s.addr.Addr().String()})
	}
	if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(msg))), msg...)); err != nil {
		return nil, err
	}
	var size [2]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(c, buf); err != nil {
		return nil, err
	}
	if parse(buf, id, q) != nil {
		return buf, nil
	}
	return nil, errors.New("malformed DNS response")
}

func deadline(ctx context.Context, d time.Duration) time.Time {
	t := time.Now().Add(d)
	if c, ok := ctx.Deadline(); ok && c.Before(t) {
		return c
	}
	return t
}

// parse returns nil unless b is a response to the given question.
func parse(b []byte, id uint16, q dnsmessage.Question) *dnsmessage.Message {
	var m dnsmessage.Message
	if m.Unpack(b) != nil || m.ID != id || !m.Response || len(m.Questions) != 1 || m.Questions[0].Type != q.Type {
		return nil
	}
	return &m
}

func answers(m *dnsmessage.Message, t dnsmessage.Type) ([]netip.Addr, time.Duration, error) {
	switch m.RCode {
	case dnsmessage.RCodeSuccess:
	case dnsmessage.RCodeNameError:
		return nil, 0, errNoHost
	default:
		return nil, 0, fmt.Errorf("DNS server answered %v", m.RCode)
	}
	var ips []netip.Addr
	ttl := uint32(300)
	for _, a := range m.Answers {
		ttl = min(ttl, a.Header.TTL)
		switch b := a.Body.(type) {
		case *dnsmessage.AResource:
			if t == dnsmessage.TypeA {
				ips = append(ips, netip.AddrFrom4(b.A))
			}
		case *dnsmessage.AAAAResource:
			if t == dnsmessage.TypeAAAA {
				ips = append(ips, netip.AddrFrom16(b.AAAA))
			}
		}
	}
	return ips, time.Duration(ttl) * time.Second, nil
}
