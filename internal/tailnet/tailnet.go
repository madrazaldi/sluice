// Package tailnet watches the Tailscale client that runs on this computer. It
// only ever reads: connecting and choosing an exit node stay with Tailscale.
package tailnet

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
)

// Phase is what Tailscale is doing, as far as sluice cares.
type Phase string

const (
	Unavailable  Phase = "unavailable"  // not installed or not running
	Disconnected Phase = "disconnected" // running, but switched off or signed out
	NoExit       Phase = "no-exit"      // connected without an exit node
	Active       Phase = "active"       // all traffic goes to an exit node
)

// Status describes the Tailscale client.
type Status struct {
	Phase Phase  `json:"phase"`
	Error string `json:"error,omitempty"` // why it is unavailable, or what could not be read

	// The exit node, while Active.
	Exit    string `json:"exit,omitempty"` // name of the node
	Country string `json:"country,omitempty"`
	City    string `json:"city,omitempty"`
	Offline bool   `json:"offline,omitempty"` // it does not respond

	// OffersExit is set if this computer offers itself as an exit node.
	// Tailscale does not let it use another one at the same time.
	OffersExit bool `json:"offers_exit,omitempty"`
}

// Place is a short name for where the traffic leaves.
func (s Status) Place() string {
	if s.City != "" {
		return s.City
	}
	return s.Exit
}

// Watcher keeps track of the local Tailscale client.
type Watcher struct {
	client   local.Client
	onChange func()

	mu     sync.Mutex
	status Status
	routes []netip.Prefix // subnets reached through the tailnet
	names  []string       // domains resolved by the tailnet's own DNS servers
	// namesOf is the tailnet that names belongs to, and namesErr is set while
	// the names are unknown.
	namesOf  string
	namesErr error
}

// New returns a Watcher that calls onChange whenever Status changes.
func New(onChange func()) *Watcher {
	return &Watcher{onChange: onChange, status: Status{Phase: Unavailable}}
}

// Status returns the latest known status.
func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

// InternalName reports whether the tailnet has its own DNS servers for host. It
// fails while that is unknown; other DNS servers must not be asked then.
func (w *Watcher) InternalName(host string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.namesErr != nil {
		return false, w.namesErr
	}
	return slices.ContainsFunc(w.names, func(n string) bool { return host == n || strings.HasSuffix(host, "."+n) }), nil
}

// InternalAddr reports whether ip belongs to a subnet behind a tailnet device.
func (w *Watcher) InternalAddr(ip netip.Addr) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.routes, func(p netip.Prefix) bool { return p.Contains(ip) })
}

const (
	settle  = 150 * time.Millisecond // changes come in bursts
	refresh = 30 * time.Second
	retry   = 3 * time.Second
	// timeout is short because a client that is shutting down may never answer.
	timeout = 2 * time.Second
)

// Run follows the client until ctx is done.
func (w *Watcher) Run(ctx context.Context) {
	wake := make(chan struct{}, 1)
	go w.listen(ctx, wake)
	for {
		next := refresh
		if !w.update(ctx) {
			next = retry
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		case <-wake:
			time.Sleep(settle)
			select {
			case <-wake:
			default:
			}
		}
	}
}

// listen signals wake on every notification, and whenever the connection to the
// client is lost or cannot be made.
func (w *Watcher) listen(ctx context.Context, wake chan<- struct{}) {
	const mask = ipn.NotifyInitialState | ipn.NotifyInitialPrefs | ipn.NotifyNoNetMap
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	for ctx.Err() == nil {
		bus, err := w.client.WatchIPNBus(ctx, mask)
		if err == nil {
			for err == nil {
				_, err = bus.Next()
				signal()
			}
			bus.Close()
		}
		signal()
		select {
		case <-ctx.Done():
		case <-time.After(retry):
		}
	}
}

// update reads the client's state and reports whether all of it could be read.
func (w *Watcher) update(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var next Status
	w.mu.Lock()
	routes, names, namesOf, namesErr := w.routes, w.names, w.namesOf, w.namesErr
	w.mu.Unlock()
	st, err := w.client.Status(ctx)
	var prefs *ipn.Prefs
	if err == nil {
		prefs, err = w.client.GetPrefs(ctx)
	}
	if err != nil {
		next = Status{Phase: Unavailable, Error: err.Error()}
	} else {
		next = describe(st, prefs)
		routes = subnets(st, prefs)
		if next.Phase == Disconnected || !prefs.CorpDNS {
			names, namesOf, namesErr = nil, "", nil
		} else if c, derr := w.client.DNSConfig(ctx); derr == nil {
			names, namesOf, namesErr = splitNames(c), tailnetOf(st), nil
		} else if strings.HasPrefix(derr.Error(), "404 ") {
			// Older clients lack this call. Their split DNS names then only
			// work where a rule or the exit node does not get in the way.
			names, namesOf, namesErr = nil, "", nil
		} else {
			err = derr // try again soon; until then the last known names will do
			if of := tailnetOf(st); of == "" || of != namesOf {
				names, namesOf = nil, ""
				namesErr = fmt.Errorf("cannot read Tailscale's DNS settings: %w", derr)
				next.Error = namesErr.Error()
			}
		}
	}
	w.mu.Lock()
	changed := w.status != next
	w.status, w.routes = next, routes
	w.names, w.namesOf, w.namesErr = names, namesOf, namesErr
	w.mu.Unlock()
	if changed {
		w.onChange()
	}
	return err == nil
}

// tailnetOf identifies the tailnet and this device's place in it.
func tailnetOf(st *ipnstate.Status) string {
	if st.CurrentTailnet == nil || st.Self == nil {
		return ""
	}
	return st.CurrentTailnet.Name + " " + string(st.Self.ID)
}

func describe(st *ipnstate.Status, prefs *ipn.Prefs) Status {
	s := Status{Phase: Disconnected, OffersExit: prefs.AdvertisesExitNode()}
	if st.BackendState != ipn.Running.String() && st.BackendState != ipn.Starting.String() {
		return s
	}
	if prefs.ExitNodeID == "" && !prefs.ExitNodeIP.IsValid() {
		s.Phase = NoExit
		return s
	}
	s.Phase, s.Exit = Active, "exit node"
	if st.ExitNodeStatus == nil { // not resolved yet
		s.Offline = true
		return s
	}
	s.Offline = !st.ExitNodeStatus.Online
	for _, p := range st.Peer {
		if p.ID != st.ExitNodeStatus.ID {
			continue
		}
		s.Exit = p.HostName
		if name, _, _ := strings.Cut(p.DNSName, "."); name != "" {
			s.Exit = name
		}
		if p.Location != nil { // only Mullvad's servers have one
			s.Country, s.City = p.Location.Country, p.Location.City
		}
	}
	return s
}

func subnets(st *ipnstate.Status, prefs *ipn.Prefs) (out []netip.Prefix) {
	if !prefs.RouteAll {
		return nil
	}
	for _, p := range st.Peer {
		if p.PrimaryRoutes == nil {
			continue
		}
		for _, r := range p.PrimaryRoutes.All() {
			if r.Bits() > 0 {
				out = append(out, r)
			}
		}
	}
	return out
}

func splitNames(c *tailcfg.DNSConfig) (out []string) {
	for name := range c.Routes {
		if name = strings.ToLower(strings.Trim(name, ".")); name != "" {
			out = append(out, name)
		}
	}
	return out
}
