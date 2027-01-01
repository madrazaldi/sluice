// Package bypass connects around Tailscale's exit node.
//
// An exit node works by routing everything into Tailscale's interface. A socket
// that is tied to the physical network interface ignores those routes, and both
// Linux and macOS let any program tie its own sockets. Nothing about the
// system's or Tailscale's configuration changes.
package bypass

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

const (
	// linkTTL is how long the interface is remembered, and so how soon a change
	// of networks is noticed.
	linkTTL        = 3 * time.Second
	attemptTimeout = 10 * time.Second
)

// link is the physical interface that leads to the internet.
type link struct {
	name  string
	index int
	dns   []netip.AddrPort // the network's own DNS servers
	ipv6  bool             // has a public IPv6 address
}

func (l link) equal(m link) bool {
	return l.name == m.name && l.index == m.index && l.ipv6 == m.ipv6 && slices.Equal(l.dns, m.dns)
}

// Dialer makes connections through the physical interface.
type Dialer struct {
	// InternalName and InternalAddr identify what is only reachable through the
	// tailnet. It is left to the system, like local addresses.
	InternalName func(host string) (bool, error)
	InternalAddr func(netip.Addr) bool
	// OnChange is called after the computer moved to another network.
	OnChange func()

	find func() (link, error) // replaced by tests
	bind func(link, *net.Dialer)

	mu      sync.Mutex
	cur     link
	err     error
	checked time.Time
	res     resolver
}

// New returns a Dialer.
func New(internalName func(string) (bool, error), internalAddr func(netip.Addr) bool, onChange func()) *Dialer {
	d := &Dialer{InternalName: internalName, InternalAddr: internalAddr, OnChange: onChange, find: findLink, bind: bindTo}
	d.res.dial = d.dialBound
	return d
}

func bindTo(l link, d *net.Dialer) {
	d.Control = func(network, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) { err = bindSocket(int(fd), network, l) }); cerr != nil {
			return cerr
		}
		if err != nil {
			// Never continue: the connection would use the exit node.
			return fmt.Errorf("using %s directly: %w", l.name, err)
		}
		return nil
	}
}

func (d *Dialer) link() (link, error) {
	d.mu.Lock()
	if time.Since(d.checked) < linkTTL {
		defer d.mu.Unlock()
		return d.cur, d.err
	}
	l, err := d.find()
	moved := err == nil && d.cur.name != "" && !d.cur.equal(l)
	if err == nil {
		d.cur = l
	}
	d.err, d.checked = err, time.Now()
	d.mu.Unlock()
	if moved {
		d.res.flush()
		if d.OnChange != nil {
			go d.OnChange()
		}
	}
	return l, err
}

// Check returns why bypassing cannot work at the moment, or nil.
func (d *Dialer) Check() error {
	l, err := d.link()
	if err != nil {
		return err
	}
	return checkLink(l)
}

// dialBound connects to addr through the physical interface.
func (d *Dialer) dialBound(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
	l, err := d.link()
	if err != nil {
		return nil, err
	}
	nd := &net.Dialer{}
	d.bind(l, nd)
	return nd.DialContext(ctx, network, addr.String())
}

func (d *Dialer) internal(ip netip.Addr) bool {
	return !rules.IsPublic(ip) || (d.InternalAddr != nil && d.InternalAddr(ip))
}

// Dial connects to address ("host:port") around the exit node. Destinations in
// the local network or the tailnet are connected the system's way.
func (d *Dialer) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := net.LookupPort(network, portStr)
	if err != nil {
		return nil, err
	}
	internalName := func(host string) (bool, error) {
		if d.InternalName == nil {
			return false, nil
		}
		return d.InternalName(host)
	}
	var system net.Dialer
	host = rules.CanonicalHost(host)
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip.Unmap()}
	} else if internal, err := internalName(host); err != nil {
		return nil, err
	} else if internal {
		return system.DialContext(ctx, network, address)
	} else if ips, err = d.lookup(ctx, host); err != nil {
		return nil, err
	}
	var errs []error
	for _, ip := range ips {
		dial := d.dialBound
		if d.internal(ip) {
			dial = func(ctx context.Context, network string, a netip.AddrPort) (net.Conn, error) {
				return system.DialContext(ctx, network, a.String())
			}
		} else if ip.Is6() && len(ips) > 1 {
			if l, err := d.link(); err == nil && !l.ipv6 {
				continue
			}
		}
		actx, cancel := context.WithTimeout(ctx, attemptTimeout)
		c, err := dial(actx, network, netip.AddrPortFrom(ip, uint16(port)))
		cancel()
		if err == nil {
			return c, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) == 0 {
		return nil, fmt.Errorf("no usable address for %s", host)
	}
	return nil, errors.Join(errs...)
}

// lookup asks the network's own DNS servers. The system's resolver would ask
// through the exit node, and get servers that are near the exit node. It is the
// fallback for networks whose DNS servers are unknown or do not know the name.
func (d *Dialer) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	l, err := d.link()
	if err != nil {
		return nil, err
	}
	if len(l.dns) > 0 {
		if ips, err := d.res.lookup(ctx, host, l.dns); err == nil {
			return ips, nil
		}
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	for i := range ips {
		ips[i] = ips[i].Unmap()
	}
	slices.SortStableFunc(ips, func(a, b netip.Addr) int { return a.BitLen() - b.BitLen() })
	return ips, err
}

// DNSAddr is where programs started with "sluice run" send DNS queries. DialAddr
// passes them on to the network's DNS servers.
var DNSAddr = netip.MustParseAddrPort("10.111.0.1:53")

// DialAddr connects a program started with "sluice run". The local network is
// reachable; this computer and the tailnet are not.
func (d *Dialer) DialAddr(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
	ip := addr.Addr().Unmap()
	if addr == DNSAddr {
		l, err := d.link()
		if err != nil {
			return nil, err
		}
		if len(l.dns) == 0 {
			return nil, errors.New("the network's DNS servers are unknown")
		}
		return d.dialBound(ctx, network, l.dns[0])
	}
	if !rules.IsPublic(ip) && !ip.IsPrivate() {
		return nil, fmt.Errorf("%s is not reachable from here", ip)
	}
	return d.dialBound(ctx, network, netip.AddrPortFrom(ip, addr.Port()))
}

// usableDNS keeps servers that can be asked through a physical interface, which
// excludes local stubs and Tailscale's own resolver.
func usableDNS(servers []string) (out []netip.AddrPort) {
	tailscale := netip.MustParsePrefix("100.64.0.0/10")
	for _, s := range servers {
		ip, err := netip.ParseAddr(s)
		if err != nil || ip.IsLoopback() || ip.IsUnspecified() || tailscale.Contains(ip) {
			continue
		}
		if a := netip.AddrPortFrom(ip.Unmap(), 53); !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// describe fills in what is known about the interface called name.
func describe(name string, dns []string) (link, error) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return link{}, err
	}
	l := link{name: name, index: ifi.Index, dns: usableDNS(dns)}
	addrs, _ := ifi.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap().Is6() && rules.IsPublic(ip) {
				l.ipv6 = true
			}
		}
	}
	return l, nil
}

var errOffline = errors.New("no network connection")
