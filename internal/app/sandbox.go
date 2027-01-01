package app

import (
	"context"
	"errors"
	"net"
	"net/netip"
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

	mu    sync.Mutex
	names map[netip.Addr]string
}

func (a *App) sandboxNetwork(p sandbox.Program) sandbox.Network {
	s := &session{app: a, who: rules.App{Paths: []string{p.Path}}, follow: p.FollowRules, names: map[netip.Addr]string{}}
	return sandbox.Network{Dial: s.dial, Ping: s.ping}
}

func (s *session) host(ip netip.Addr) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.names[ip.Unmap()]; n != "" {
		return n
	}
	return ip.Unmap().String()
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
		s.mu.Lock()
		if len(s.names) > 10_000 {
			clear(s.names)
		}
		for _, ip := range ips {
			s.names[ip.Unmap()] = rules.CanonicalHost(name)
		}
		s.mu.Unlock()
	}
	return b, nil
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
		Network: network, Host: s.host(ip), Address: netip.AddrPortFrom(ip, addr.Port()).String(), App: s.who, Forced: !s.follow,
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
