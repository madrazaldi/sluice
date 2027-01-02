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
	"log"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
	"golang.org/x/sync/singleflight"
	"tailscale.com/net/netmon"
	"tailscale.com/types/logger"
	"tailscale.com/util/eventbus"
)

const (
	// linkTTL is how long the interface is taken for granted. Without a monitor
	// that reports changes, it is checked more often.
	linkTTL      = 30 * time.Second
	linkTTLAlone = 3 * time.Second
	// linkStale is how long an older one is used while it is being checked.
	linkStale = 2 * time.Minute

	attemptTimeout = 10 * time.Second
	// attemptDelay is the head start of each address of a host over the next one
	// (RFC 8305).
	attemptDelay = 250 * time.Millisecond
)

// link is the physical interface that leads to the internet.
type link struct {
	name  string
	index int
	dns   []netip.AddrPort // the network's own DNS servers
	ipv6  bool             // has a public IPv6 address
	net   Network
}

// Network identifies the network the computer is in.
type Network struct {
	ID   string `json:"id"`   // the router's hardware address; "" if unknown
	Name string `json:"name"` // of the Wi-Fi network or connection, if known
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
	// OnChange is called when something about the network changed. moved is set
	// if existing connections are stale, because it is a different network.
	OnChange func(moved bool)

	find func() (link, error) // replaced by tests
	bind func(link, *net.Dialer)
	// system asks the system's DNS servers.
	system func(ctx context.Context, network string, query []byte) ([]byte, error)

	finding singleflight.Group

	mu       sync.Mutex
	cur      link
	err      error
	checked  time.Time
	watched  bool
	servers  []server // instead of the network's own
	strict   bool     // never ask the system's resolver
	router   string   // ID of the last known network
	fellBack bool     // had to ask it last time
	res      resolver
}

// New returns a Dialer.
func New(internalName func(string) (bool, error), internalAddr func(netip.Addr) bool, onChange func(moved bool)) *Dialer {
	d := &Dialer{InternalName: internalName, InternalAddr: internalAddr, OnChange: onChange, find: findLink, bind: bindTo, system: SystemExchange}
	d.res.dial = d.dialBound
	return d
}

// SetDNS selects the DNS servers for bypassed names: IP addresses, or "tls://"
// and one. Without any, the network's own are used. If fallback is false, the
// system's resolver is not asked when they fail.
func (d *Dialer) SetDNS(servers []string, fallback bool) {
	var list []server
	for _, s := range servers {
		addr, secure := strings.CutPrefix(s, "tls://")
		ip, err := netip.ParseAddr(addr)
		if err != nil {
			continue // rejected by the config
		}
		list = append(list, server{netip.AddrPortFrom(ip.Unmap(), map[bool]uint16{false: 53, true: 853}[secure]), secure})
	}
	d.mu.Lock()
	same := slices.Equal(d.servers, list)
	d.servers, d.strict = list, !fallback
	d.mu.Unlock()
	if !same {
		d.res.flush()
	}
}

// Watch follows changes of the network until ctx is done.
func (d *Dialer) Watch(ctx context.Context) {
	bus := eventbus.New()
	defer bus.Close()
	mon, err := netmon.New(bus, logger.Discard)
	if err != nil {
		log.Printf("network changes are noticed late: %v", err)
		return
	}
	defer mon.Close()
	changed := make(chan struct{}, 1)
	mon.RegisterChangeCallback(func(*netmon.ChangeDelta) {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	mon.Start()
	d.mu.Lock()
	d.watched = true
	d.mu.Unlock()
	d.link()
	// DNS servers and the router's address become known a little later than the
	// interface.
	again, tries := time.NewTimer(time.Second), 0
	defer again.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			again.Reset(3 * time.Second)
			tries = 0
		case <-again.C:
		}
		if l, err := d.refresh(); err == nil && l.net.ID == "" && tries < 5 {
			tries++
			again.Reset(5 * time.Second)
		}
		d.notify(false)
	}
}

func (d *Dialer) notify(moved bool) {
	if d.OnChange != nil {
		go d.OnChange(moved)
	}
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

// link returns the current interface. Finding it runs other programs, so
// connections do not wait for that if the last result is recent.
func (d *Dialer) link() (link, error) {
	d.mu.Lock()
	cur, err, age := d.cur, d.err, time.Since(d.checked)
	ttl := linkTTLAlone
	if d.watched && err == nil {
		ttl = linkTTL
	}
	d.mu.Unlock()
	switch {
	case age < ttl:
		return cur, err
	case err == nil && age < linkStale:
		go d.refresh()
		return cur, nil
	}
	return d.refresh()
}

func (d *Dialer) refresh() (link, error) {
	v, err, _ := d.finding.Do("", func() (any, error) {
		l, err := d.find()
		d.mu.Lock()
		old := d.cur
		if err == nil {
			d.cur = l
		}
		recovered := d.err != nil && err == nil
		moved := err == nil && old.name != "" && !old.equal(l)
		if err == nil && l.net.ID != "" {
			moved = moved || (d.router != "" && d.router != l.net.ID)
			d.router = l.net.ID
		}
		d.err, d.checked = err, time.Now()
		d.mu.Unlock()
		if moved {
			d.res.flush()
			d.notify(true)
		} else if recovered || (err == nil && old.net != l.net) {
			d.notify(false)
		}
		return l, err
	})
	return v.(link), err
}

// Network returns the network the computer is in, as far as it is known.
func (d *Dialer) Network() Network {
	l, err := d.link()
	if err != nil {
		return Network{}
	}
	return l.net
}

// Info describes the connection that bypassed traffic uses, for diagnostics.
func (d *Dialer) Info() (iface string, dns []string, ipv6 bool, err error) {
	l, err := d.link()
	for _, s := range d.dnsServers(l) {
		dns = append(dns, s.String())
	}
	return l.name, dns, l.ipv6, err
}

func (d *Dialer) dnsServers(l link) []server {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.servers) > 0 {
		return d.servers
	}
	var out []server
	for _, a := range l.dns {
		out = append(out, server{addr: a})
	}
	return out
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
	if l, err := d.link(); err == nil && !l.ipv6 && len(ips) > 1 {
		ips = slices.DeleteFunc(slices.Clone(ips), func(ip netip.Addr) bool { return ip.Is6() && !d.internal(ip) })
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no usable address for %s", host)
	}
	return race(ctx, alternate(ips), attemptDelay, func(ctx context.Context, ip netip.Addr) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
		defer cancel()
		a := netip.AddrPortFrom(ip, uint16(port))
		if d.internal(ip) {
			return system.DialContext(ctx, network, a.String())
		}
		return d.dialBound(ctx, network, a)
	})
}

// alternate mixes the address families, starting with the first address's.
func alternate(ips []netip.Addr) []netip.Addr {
	var fam [2][]netip.Addr
	for _, ip := range ips {
		i := 0
		if ip.Is4() != ips[0].Is4() {
			i = 1
		}
		fam[i] = append(fam[i], ip)
	}
	var out []netip.Addr
	for i := range max(len(fam[0]), len(fam[1])) {
		for _, f := range fam {
			if i < len(f) {
				out = append(out, f[i])
			}
		}
	}
	return out
}

// race connects to the addresses in order and returns the first connection made.
// An attempt starts when the one before it fails, or delay after it started.
func race(ctx context.Context, ips []netip.Addr, delay time.Duration, dial func(context.Context, netip.Addr) (net.Conn, error)) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		c   net.Conn
		err error
	}
	results := make(chan result, len(ips))
	started, pending := 0, 0
	timer := time.NewTimer(0)
	defer timer.Stop()
	start := func() {
		ip := ips[started]
		started++
		pending++
		go func() {
			c, err := dial(ctx, ip)
			results <- result{c, err}
		}()
		timer.Reset(delay)
	}
	start()
	drain := func(n int) {
		for range n {
			if late := <-results; late.c != nil {
				late.c.Close()
			}
		}
	}
	var errs []error
	for {
		next := timer.C
		if started == len(ips) {
			next = nil
		}
		select {
		case <-next:
			start()
		case r := <-results:
			pending--
			if r.err == nil {
				go drain(pending)
				return r.c, nil
			}
			errs = append(errs, r.err)
			switch {
			case ctx.Err() != nil:
				go drain(pending)
				return nil, errors.Join(errs...)
			case started < len(ips):
				start()
			case pending == 0:
				return nil, errors.Join(errs...)
			}
		}
	}
}

// lookup asks the network's own DNS servers, or those the user chose. The
// system's resolver would ask through the exit node, and get servers that are
// near the exit node. It is the fallback if the others are unknown or do not
// answer, unless the user does not want that.
func (d *Dialer) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	l, err := d.link()
	if err != nil {
		return nil, err
	}
	err = errors.New("the network's DNS servers are unknown")
	if servers := d.dnsServers(l); len(servers) > 0 {
		var ips []netip.Addr
		ips, err = d.res.lookup(ctx, host, servers, l.ipv6)
		if err == nil || errors.Is(err, errNoHost) {
			d.setFellBack(false)
			return ips, err
		}
	}
	d.mu.Lock()
	strict := d.strict
	d.mu.Unlock()
	if strict || ctx.Err() != nil {
		return nil, err
	}
	d.setFellBack(true)
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	for i := range ips {
		ips[i] = ips[i].Unmap()
	}
	slices.SortStableFunc(ips, func(a, b netip.Addr) int { return a.BitLen() - b.BitLen() })
	return ips, err
}

func (d *Dialer) setFellBack(on bool) {
	d.mu.Lock()
	changed := d.fellBack != on
	d.fellBack = on
	d.mu.Unlock()
	if changed {
		d.notify(false)
	}
}

// DNSFellBack reports whether the last bypassed name had to be looked up through
// the exit node, because the network's DNS servers did not answer.
func (d *Dialer) DNSFellBack() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fellBack
}

// DNSAddr is where programs started with "sluice run" send DNS queries.
var DNSAddr = netip.MustParseAddrPort("10.111.0.1:53")

// DialAddr connects a program started with "sluice run". The local network is
// reachable; this computer and the tailnet are not.
func (d *Dialer) DialAddr(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
	ip := addr.Addr().Unmap()
	if addr == DNSAddr {
		return DNSConn(network, d.Exchange), nil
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

// output runs a command that reports on the network. One that hangs must not
// block every connection.
func output(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return string(out), err
}

var errOffline = errors.New("no network connection")
