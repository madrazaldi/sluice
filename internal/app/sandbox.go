package app

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"

	"github.com/madrazaldi/sluice/internal/bypass"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
)

// session is the network of a program started with "sluice run". Its DNS
// queries tell which names the addresses it connects to stand for.
type session struct {
	app    *App
	who    rules.App
	follow bool

	mu sync.Mutex
	// names has all names that had each address, the latest one last. They are
	// kept, because programs may use an address longer than DNS says.
	names map[netip.Addr][]string
}

func (a *App) sandboxNetwork(p sandbox.Program) sandbox.Network {
	s := &session{app: a, who: rules.App{Paths: []string{p.Path}}, follow: p.FollowRules, names: map[netip.Addr][]string{}}
	return sandbox.Network{Dial: s.dial, Ping: s.ping}
}

// host returns the name that the rules are applied to for an address. Sites
// often share addresses. If one of the names belongs on the exit node, that one
// counts, because nothing tells which of them the program wants. The same goes
// for the address itself, if a rule for addresses keeps it on the exit node.
func (s *session) host(ip netip.Addr) string {
	s.mu.Lock()
	names := s.names[ip.Unmap()]
	s.mu.Unlock()
	if len(names) == 0 {
		return ip.Unmap().String()
	}
	for _, n := range names {
		if !s.bypasses(n) {
			return n
		}
	}
	if s.follow {
		d := s.app.proxy.Decide(ip.Unmap().String(), func() rules.App { return s.who })
		if d.Rule != nil && !d.Bypass {
			if _, ok := rules.Network(d.Rule.Site); ok {
				return ip.Unmap().String()
			}
		}
	}
	return names[len(names)-1]
}

// bypasses reports whether traffic for host goes around the exit node.
func (s *session) bypasses(host string) bool {
	return !s.follow || s.app.proxy.Decide(host, func() rules.App { return s.who }).Bypass
}

func (s *session) exchange(ctx context.Context, network string, query []byte) ([]byte, error) {
	ask := bypass.SystemExchange
	if s.bypasses(rules.CanonicalHost(bypass.Question(query))) {
		ask = s.app.bypass.Exchange
	}
	b, err := ask(ctx, network, query)
	if err != nil {
		return nil, err
	}
	if name, ips := bypass.Addresses(b); name != "" {
		s.learn(rules.CanonicalHost(name), ips)
	}
	return b, nil
}

func (s *session) learn(name string, ips []netip.Addr) {
	added := false
	s.mu.Lock()
	for _, ip := range ips {
		ip = ip.Unmap()
		added = added || !slices.Contains(s.names[ip], name)
		// A new slice, because host reads the old one without the lock.
		names := slices.DeleteFunc(slices.Clone(s.names[ip]), func(n string) bool { return n == name })
		s.names[ip] = append(names, name)
	}
	s.mu.Unlock()
	if added {
		s.app.proxy.Recheck()
	}
}

var errLocal = errors.New("this computer is not reachable from here")

func (s *session) dial(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
	if addr == bypass.DNSAddr {
		return bypass.DNSConn(network, s.exchange), nil
	}
	ip := addr.Addr().Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() {
		return nil, errLocal
	}
	return s.app.proxy.Connect(ctx, proxy.Request{
		Network: network, Host: func() string { return s.host(ip) }, Address: netip.AddrPortFrom(ip, addr.Port()).String(), App: s.who, Forced: !s.follow,
		Bypass: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return s.app.bypass.DialAddr(ctx, network, addr)
		},
	})
}

func (s *session) ping(ctx context.Context, ip netip.Addr, v6 bool, id, seq uint16, data []byte) error {
	if !s.follow {
		return s.app.bypass.PingAddr(ctx, ip, v6, id, seq, data)
	}
	if ip = ip.Unmap(); ip.IsLoopback() || ip.IsUnspecified() {
		return errLocal
	}
	return s.app.bypass.Ping(ctx, ip, s.bypasses(s.host(ip)), seq, data)
}
