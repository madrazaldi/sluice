// Package tunnel carries traffic to Mullvad through sluice's own Tailscale node.
//
// The node is a tsnet server: a complete Tailscale client with a userspace
// network stack, running inside this process next to the system's Tailscale
// app. It has its own identity, key and exit node setting, and never touches
// the host's routes, DNS or firewall.
package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
)

// Phase is the coarse connection state.
type Phase string

const (
	Starting      Phase = "starting"
	NeedsLogin    Phase = "needs-login"    // AuthURL must be opened
	NeedsApproval Phase = "needs-approval" // an admin must approve the device
	NoMullvad     Phase = "no-mullvad"     // the node has no access to the add-on
	NoExit        Phase = "no-exit"        // no online server in the chosen location
	Connecting    Phase = "connecting"
	Connected     Phase = "connected" // verified by traffic through the exit
)

// Status is a snapshot of the tunnel.
type Status struct {
	Phase   Phase  `json:"phase"`
	AuthURL string `json:"auth_url,omitempty"`
	Node    string `json:"node,omitempty"` // this node's name in the tailnet
	Server  string `json:"server,omitempty"`
	Country string `json:"country,omitempty"`
	City    string `json:"city,omitempty"`
	ExitIP  string `json:"exit_ip,omitempty"` // as seen by am.i.mullvad.net
	Error   string `json:"error,omitempty"`
}

// ErrNotReady is returned by dials while there is no usable exit.
var ErrNotReady = errors.New("the Mullvad tunnel is not connected")

const (
	pollInterval   = 2 * time.Second
	exitsInterval  = time.Minute
	probeInterval  = 30 * time.Second
	probeTimeout   = 8 * time.Second
	ipInterval     = 15 * time.Minute
	maxProbeErrors = 3
	avoidFor       = 10 * time.Minute
	loginInterval  = 30 * time.Second
	homeTimeout    = 15 * time.Second
)

// Options configures a Tunnel.
type Options struct {
	Dir      string // private state directory
	Hostname string // empty derives one from the host's name
	Logf     func(format string, args ...any)
	// OnChange is called, without locks held, after the status changed.
	OnChange func()
	// OnExitChange is called when connections through the old exit are dead.
	OnExitChange func()
}

// Tunnel is sluice's Tailscale node.
type Tunnel struct {
	opts Options
	srv  *tsnet.Server
	lc   *local.Client
	dns  *resolver
	kick chan struct{}

	mu        sync.Mutex
	status    Status
	sel       Selection
	exits     []Exit
	locations []Location

	// Owned by Run.
	current    Exit
	usedSel    Selection // that current was picked for
	hardened   bool
	exitsAt    time.Time
	loginAt    time.Time
	probeAt    time.Time
	ipAt       time.Time
	probeFails int
	avoid      map[tailcfg.StableNodeID]time.Time
	home       *position // of the nearest DERP region
	homeSince  time.Time // when Run started looking for it
}

// New prepares a tunnel; Run starts it.
func New(o Options) *Tunnel {
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	if o.Hostname == "" {
		o.Hostname = "sluice"
		if h, err := os.Hostname(); err == nil && h != "" {
			h, _, _ = strings.Cut(h, ".")
			o.Hostname = "sluice-" + strings.ToLower(h)
		}
	}
	t := &Tunnel{
		opts:   o,
		kick:   make(chan struct{}, 1),
		avoid:  map[tailcfg.StableNodeID]time.Time{},
		status: Status{Phase: Starting},
		srv: &tsnet.Server{
			Dir:      o.Dir,
			Hostname: o.Hostname,
			UserLogf: o.Logf,
			Logf:     debugLog(o.Dir),
		},
	}
	t.dns = &resolver{dial: t.dialNetstack, server: Resolver}
	return t
}

// debugLog sends the verbose tsnet log to a file in dir if SLUICE_DEBUG is set.
func debugLog(dir string) func(string, ...any) {
	if os.Getenv("SLUICE_DEBUG") == "" {
		return func(string, ...any) {}
	}
	os.MkdirAll(dir, 0o700)
	f, err := os.OpenFile(filepath.Join(dir, "debug.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return log.Printf
	}
	return log.New(f, "", log.LstdFlags).Printf
}

// Status returns the current state.
func (t *Tunnel) Status() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Locations returns the selectable exit locations.
func (t *Tunnel) Locations() []Location {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.locations
}

// Select changes the preferred exit location.
func (t *Tunnel) Select(s Selection) {
	t.mu.Lock()
	t.sel = s
	t.mu.Unlock()
	t.Refresh()
}

// Refresh makes Run re-evaluate the state now.
func (t *Tunnel) Refresh() {
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

func (t *Tunnel) setStatus(s Status) {
	t.mu.Lock()
	changed := s != t.status
	t.status = s
	t.mu.Unlock()
	if changed && t.opts.OnChange != nil {
		t.opts.OnChange()
	}
}

// Run starts the node and supervises it until ctx is done.
func (t *Tunnel) Run(ctx context.Context) error {
	if err := os.MkdirAll(t.opts.Dir, 0o700); err != nil {
		return err
	}
	if err := t.srv.Start(); err != nil {
		return fmt.Errorf("starting the Tailscale node: %w", err)
	}
	defer t.srv.Close()
	lc, err := t.srv.LocalClient()
	if err != nil {
		return err
	}
	t.lc = lc
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		t.step(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-t.kick:
		}
	}
}

func (t *Tunnel) step(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	st, err := t.lc.StatusWithoutPeers(ctx)
	if err != nil {
		if ctx.Err() == nil {
			t.setStatus(Status{Phase: Starting, Error: err.Error()})
		}
		return
	}
	next := Status{Phase: Starting, AuthURL: st.AuthURL}
	if st.Self != nil {
		next.Node = st.Self.HostName
	}
	switch st.BackendState {
	case ipn.Running.String():
		next.AuthURL = ""
	case ipn.NeedsLogin.String():
		next.Phase = NeedsLogin
		// No URL is pending if the node key expired while running.
		if st.AuthURL == "" && time.Since(t.loginAt) > loginInterval {
			t.loginAt = time.Now()
			if err := t.lc.StartLoginInteractive(ctx); err != nil {
				next.Error = err.Error()
			}
		}
		t.setStatus(next)
		return
	case ipn.NeedsMachineAuth.String():
		next.Phase = NeedsApproval
		t.setStatus(next)
		return
	default:
		// Starting, or stopped by the admin.
		t.setStatus(next)
		return
	}

	if !t.hardened {
		if err := t.harden(ctx); err != nil {
			next.Error = err.Error()
			t.setStatus(next)
			return
		}
		t.hardened = true
	}
	if err := t.refreshExits(ctx); err != nil {
		next.Error = err.Error()
		t.setStatus(next)
		return
	}

	t.mu.Lock()
	exits, sel := t.exits, t.sel
	t.mu.Unlock()
	if len(exits) == 0 {
		next.Phase = NoMullvad
		t.setStatus(next)
		return
	}
	keep := t.current.ID
	if sel != t.usedSel {
		keep = "" // "automatic" should mean nearest, not wherever we are
	}
	if sel.CityCode == "" && keep == "" && !t.findHome(ctx, st) {
		next.Phase = Connecting
		t.setStatus(next)
		return
	}
	exit, ok := pick(exits, sel, keep, t.home, t.avoided())
	if !ok {
		next.Phase = NoExit
		t.setStatus(next)
		return
	}
	t.usedSel = sel
	if exit.ID != t.current.ID {
		if err := t.use(ctx, exit); err != nil {
			next.Error = err.Error()
			t.setStatus(next)
			return
		}
	}
	t.probe(ctx, next)
}

// harden makes the node a pure client: nothing in the tailnet can connect to
// it, and no peer's advertised subnet can capture traffic meant for the exit.
func (t *Tunnel) harden(ctx context.Context) error {
	_, err := t.lc.EditPrefs(ctx, &ipn.MaskedPrefs{
		Prefs:        ipn.Prefs{ShieldsUp: true, RouteAll: false},
		ShieldsUpSet: true,
		RouteAllSet:  true,
	})
	return err
}

func (t *Tunnel) refreshExits(ctx context.Context) error {
	t.mu.Lock()
	n := len(t.exits)
	t.mu.Unlock()
	if n > 0 && time.Since(t.exitsAt) < exitsInterval {
		return nil
	}
	st, err := t.lc.Status(ctx)
	if err != nil {
		return err
	}
	t.exitsAt = time.Now()
	exits := mullvadExits(st)
	t.mu.Lock()
	t.exits = exits
	t.locations = locations(exits)
	t.mu.Unlock()
	return nil
}

// findHome locates the DERP region that Tailscale measured as the nearest. It
// reports whether to go ahead, with or without a result: the measurement takes a
// few seconds after startup, and may never succeed.
func (t *Tunnel) findHome(ctx context.Context, st *ipnstate.Status) bool {
	if t.home != nil {
		return true
	}
	if t.homeSince.IsZero() {
		t.homeSince = time.Now()
	}
	if st.Self != nil && st.Self.Relay != "" {
		if dm, err := t.lc.CurrentDERPMap(ctx); err == nil && dm != nil {
			for _, r := range dm.Regions {
				if r.RegionCode == st.Self.Relay && (r.Latitude != 0 || r.Longitude != 0) {
					t.home = &position{r.Latitude, r.Longitude}
					return true
				}
			}
		}
	}
	return time.Since(t.homeSince) > homeTimeout
}

func (t *Tunnel) avoided() map[tailcfg.StableNodeID]bool {
	out := map[tailcfg.StableNodeID]bool{}
	for id, since := range t.avoid {
		if time.Since(since) < avoidFor {
			out[id] = true
		} else {
			delete(t.avoid, id)
		}
	}
	return out
}

func (t *Tunnel) use(ctx context.Context, e Exit) error {
	if _, err := t.lc.EditPrefs(ctx, &ipn.MaskedPrefs{
		Prefs:         ipn.Prefs{ExitNodeID: e.ID},
		ExitNodeIDSet: true,
	}); err != nil {
		return err
	}
	t.current = e
	t.probeAt, t.ipAt, t.probeFails = time.Time{}, time.Time{}, 0
	t.dns.flush()
	t.setStatus(Status{Phase: Connecting, Node: t.Status().Node, Server: e.Name, Country: e.Country, City: e.City})
	if t.opts.OnExitChange != nil {
		t.opts.OnExitChange()
	}
	return nil
}

// probe verifies the exit with real traffic and fails over within the chosen
// location after repeated errors.
func (t *Tunnel) probe(ctx context.Context, next Status) {
	prev := t.Status()
	next.Server, next.Country, next.City = t.current.Name, t.current.Country, t.current.City
	next.Phase, next.ExitIP, next.Error = prev.Phase, prev.ExitIP, prev.Error
	if next.Phase != Connected {
		next.Phase = Connecting
	}
	interval := probeInterval
	if next.Phase != Connected || t.probeFails > 0 {
		interval = pollInterval
	}
	if time.Since(t.probeAt) < interval {
		t.setStatus(next)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	// Answered by Mullvad itself, so this tests exactly the tunnel.
	_, _, err := t.dns.query(ctx, "am.i.mullvad.net", 1 /* A */)
	if err == nil && time.Since(t.ipAt) > ipInterval {
		ip, ipErr := t.checkIP(ctx)
		switch {
		case errors.Is(ipErr, errNotMullvad):
			err = ipErr
		case ipErr != nil:
			// The website being down says nothing about the tunnel.
			t.opts.Logf("checking the exit address: %v", ipErr)
			t.ipAt = time.Now().Add(time.Minute - ipInterval)
		default:
			t.ipAt = time.Now()
			next.ExitIP = ip
		}
	}
	t.probeAt = time.Now()
	if err == nil {
		t.probeFails = 0
		next.Phase, next.Error = Connected, ""
		t.setStatus(next)
		return
	}
	t.probeFails++
	next.Error = err.Error()
	if t.probeFails >= maxProbeErrors {
		t.opts.Logf("exit %s is not responding: %v", t.current.Name, err)
		next.Phase, next.ExitIP = Connecting, ""
		t.avoid[t.current.ID] = time.Now()
		t.current = Exit{} // pick another one in the next step
		t.Refresh()
	}
	t.setStatus(next)
}

var errNotMullvad = errors.New("the exit address does not belong to Mullvad")

// checkIP asks Mullvad which address the tunnel's traffic comes from.
func (t *Tunnel) checkIP(ctx context.Context) (string, error) {
	tr := &http.Transport{DialContext: t.dialHost, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://am.i.mullvad.net/json", nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		IP      string `json:"ip"`
		Mullvad bool   `json:"mullvad_exit_ip"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&v); err != nil {
		return "", err
	}
	if !v.Mullvad {
		return "", errNotMullvad
	}
	return v.IP, nil
}

// dialNetstack connects through the node's userspace network stack.
//
// tsnet.Server.Dial must not be used for tunneled traffic: whenever no peer
// routes the destination, e.g. during a reconnect, it silently falls back to
// the host's network. Packets sent through netstack are encrypted for a peer or
// dropped.
func (t *Tunnel) dialNetstack(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
	sys := t.srv.Sys()
	if sys == nil {
		return nil, ErrNotReady
	}
	d, ok := sys.Dialer.GetOK()
	if !ok || d.NetstackDialTCP == nil || d.NetstackDialUDP == nil {
		return nil, ErrNotReady
	}
	if network == "udp" {
		return d.NetstackDialUDP(ctx, addr)
	}
	return d.NetstackDialTCP(ctx, addr)
}

func (t *Tunnel) ready() error {
	switch s := t.Status(); s.Phase {
	case Connected:
		return nil
	case Connecting:
		if s.Server != "" {
			return nil // very likely to work; otherwise the dial times out
		}
	}
	return ErrNotReady
}

// Dial connects to host (a name or public IP address) through Mullvad,
// resolving names with Mullvad's in-tunnel DNS.
func (t *Tunnel) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	if err := t.ready(); err != nil {
		return nil, err
	}
	return t.dialHost(ctx, network, address)
}

func (t *Tunnel) dialHost(ctx context.Context, network, address string) (net.Conn, error) {
	return dialResolved(ctx, network, address, t.dns.lookup, t.dialNetstack)
}

// DialAddr connects to an address through Mullvad. Besides public addresses it
// allows Mullvad's own resolver.
func (t *Tunnel) DialAddr(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
	if err := t.ready(); err != nil {
		return nil, err
	}
	if addr != Resolver && !rules.IsPublic(addr.Addr()) {
		return nil, fmt.Errorf("%s is not a public address", addr.Addr())
	}
	return t.dialNetstack(ctx, network, addr)
}

const attemptTimeout = 10 * time.Second

func dialResolved(ctx context.Context, network, address string, lookup func(context.Context, string) ([]netip.Addr, error), dial dialFunc) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := net.LookupPort(network, portStr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip.Unmap()}
	} else if ips, err = lookup(ctx, rules.CanonicalHost(host)); err != nil {
		return nil, err
	}
	var errs []error
	for _, ip := range ips {
		// A public name must not lead to our tailnet or to hosts inside
		// Mullvad's network.
		if !rules.IsPublic(ip) {
			errs = append(errs, fmt.Errorf("%s resolves to non-public address %s", host, ip))
			continue
		}
		actx, cancel := context.WithTimeout(ctx, attemptTimeout)
		c, err := dial(actx, network, netip.AddrPortFrom(ip, uint16(port)))
		cancel()
		if err == nil {
			return c, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", ip, err))
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}
