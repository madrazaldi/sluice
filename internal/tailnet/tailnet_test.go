package tailnet

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/dnstype"
	"tailscale.com/types/key"
	"tailscale.com/types/views"
)

func sample() *ipnstate.Status {
	routes := views.SliceOf([]netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("0.0.0.0/0")})
	return &ipnstate.Status{
		BackendState:   ipn.Running.String(),
		ExitNodeStatus: &ipnstate.ExitNodeStatus{ID: "exit", Online: true},
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{
			key.NewNode().Public(): {ID: "router", HostName: "router", PrimaryRoutes: &routes},
			key.NewNode().Public(): {
				ID: "exit", HostName: "ch-zrh-wg-001", DNSName: "ch-zrh-wg-001.mullvad.ts.net.",
				Location: &tailcfg.Location{Country: "Switzerland", City: "Zurich"},
			},
		},
	}
}

func TestDescribe(t *testing.T) {
	using := &ipn.Prefs{ExitNodeID: "exit"}
	offering := &ipn.Prefs{AdvertiseRoutes: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}}
	state := func(s ipn.State) *ipnstate.Status { st := sample(); st.BackendState = s.String(); return st }
	unresolved := sample()
	unresolved.ExitNodeStatus = nil
	zurich := Status{Phase: Active, Exit: "ch-zrh-wg-001", Country: "Switzerland", City: "Zurich"}
	for name, c := range map[string]struct {
		st    *ipnstate.Status
		prefs *ipn.Prefs
		want  Status
	}{
		"active":     {sample(), using, zurich},
		"connecting": {state(ipn.Starting), using, zurich},
		"by address": {sample(), &ipn.Prefs{ExitNodeIP: netip.MustParseAddr("100.64.0.9")}, zurich},
		"no exit":    {sample(), &ipn.Prefs{}, Status{Phase: NoExit}},
		"offering":   {sample(), offering, Status{Phase: NoExit, OffersExit: true}},
		"off":        {state(ipn.Stopped), using, Status{Phase: Disconnected}},
		"signed out": {state(ipn.NeedsLogin), using, Status{Phase: Disconnected}},
		"unresolved": {unresolved, using, Status{Phase: Active, Exit: "exit node", Offline: true}},
	} {
		if got := describe(c.st, c.prefs); got != c.want {
			t.Errorf("%s: got %+v; want %+v", name, got, c.want)
		}
	}
}

func TestInternal(t *testing.T) {
	w := New(nil)
	w.routes = subnets(sample(), &ipn.Prefs{RouteAll: true})
	w.names = splitNames(&tailcfg.DNSConfig{Routes: map[string][]*dnstype.Resolver{"Corp.example.": nil, ".": nil}})
	for ip, want := range map[string]bool{"203.0.113.5": true, "8.8.8.8": false} { // never the default route
		if got := w.InternalAddr(netip.MustParseAddr(ip)); got != want {
			t.Errorf("InternalAddr(%s) = %v", ip, got)
		}
	}
	for name, want := range map[string]bool{"corp.example": true, "a.corp.example": true, "notcorp.example": false, "example.com": false} {
		if got, err := w.InternalName(name); got != want || err != nil {
			t.Errorf("InternalName(%s) = %v, %v", name, got, err)
		}
	}
	if got := subnets(sample(), &ipn.Prefs{}); got != nil {
		t.Errorf("subnets that are not accepted: %v", got)
	}
}

// Split DNS names must not be forgotten, or carried over to another tailnet,
// when reading them fails.
func TestDNSConfigFailure(t *testing.T) {
	st := sample()
	st.Self = &ipnstate.PeerStatus{ID: "self"}
	st.CurrentTailnet = &ipnstate.TailnetStatus{Name: "one"}
	code := http.StatusOK
	mux := http.NewServeMux()
	reply := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(v) }
	}
	mux.HandleFunc("/localapi/v0/status", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(st) })
	mux.HandleFunc("/localapi/v0/prefs", reply(&ipn.Prefs{ExitNodeID: "exit", CorpDNS: true}))
	mux.HandleFunc("/localapi/v0/dns-config", func(w http.ResponseWriter, r *http.Request) {
		if code != http.StatusOK {
			http.Error(w, "failed", code)
			return
		}
		json.NewEncoder(w).Encode(&tailcfg.DNSConfig{Routes: map[string][]*dnstype.Resolver{"corp.example": nil}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	w := New(func() {})
	w.client.OmitAuth = true
	w.client.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	for _, c := range []struct {
		name, tailnet         string
		code                  int
		ok, internal, unknown bool
	}{
		{"unknown at first", "one", 503, false, false, true},
		{"read", "one", 200, true, true, false},
		{"kept", "one", 503, false, true, false},
		{"other tailnet", "two", 503, false, false, true},
		{"read again", "two", 200, true, true, false},
		{"older client", "two", 404, true, false, false},
	} {
		st.CurrentTailnet.Name, code = c.tailnet, c.code
		ok := w.update(t.Context())
		internal, err := w.InternalName("a.corp.example")
		if ok != c.ok || internal != c.internal || (err != nil) != c.unknown || (w.Status().Error != "") != c.unknown {
			t.Errorf("%s: update %v, internal %v, %v; status %+v", c.name, ok, internal, err, w.Status())
		}
		if p := w.Status().Phase; p != Active {
			t.Errorf("%s: phase %s", c.name, p)
		}
	}
}
