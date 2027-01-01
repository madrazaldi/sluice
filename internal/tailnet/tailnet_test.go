package tailnet

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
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
	using := &ipn.Prefs{ExitNodeID: "exit", ExitNodeAllowLANAccess: true}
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
		"by address": {sample(), &ipn.Prefs{ExitNodeIP: netip.MustParseAddr("100.64.0.9"), ExitNodeAllowLANAccess: true}, zurich},
		"no LAN":     {unresolved, &ipn.Prefs{ExitNodeID: "exit"}, Status{Phase: Active, Exit: "exit node", Offline: true, NoLAN: true}},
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
	if _, err := w.InternalName("example.com"); err == nil {
		t.Error("claims to know the names before reading them")
	}
	w.namesErr = nil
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

// While the split DNS names cannot be read, neither none nor the previous ones
// may be assumed.
func TestDNSConfigFailure(t *testing.T) {
	st := sample()
	const noStatus, stopped = -1, -2
	code, name := http.StatusOK, ""
	mux := http.NewServeMux()
	reply := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(v) }
	}
	mux.HandleFunc("/localapi/v0/status", func(w http.ResponseWriter, r *http.Request) {
		if code == noStatus {
			http.Error(w, "failed", 500)
			return
		}
		json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("/localapi/v0/prefs", reply(&ipn.Prefs{ExitNodeID: "exit", CorpDNS: true}))
	mux.HandleFunc("/localapi/v0/dns-config", func(w http.ResponseWriter, r *http.Request) {
		if code != http.StatusOK {
			http.Error(w, "failed", code)
			return
		}
		json.NewEncoder(w).Encode(&tailcfg.DNSConfig{Routes: map[string][]*dnstype.Resolver{name: nil}})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.SetKeepAlivesEnabled(false)
	srv.Start()
	defer srv.Close()
	w := New(func() {})
	w.client.OmitAuth = true
	w.client.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		if code == stopped { // nothing listens on the socket
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(t.TempDir(), "sock"))
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	for _, c := range []struct {
		name, split           string
		code                  int
		ok, internal, unknown bool
	}{
		{"unknown at first", "corp.example", 503, false, false, true},
		{"read", "other.example", 200, true, false, false},
		{"changed but unreadable", "corp.example", 503, false, false, true},
		{"then no status either", "corp.example", noStatus, false, false, true},
		{"not running", "corp.example", stopped, false, false, false},
		{"read again", "corp.example", 200, true, true, false},
		{"older client", "corp.example", 404, true, false, false},
	} {
		name, code = c.split, c.code
		ok := w.update(t.Context())
		internal, err := w.InternalName("a.corp.example")
		if ok != c.ok || internal != c.internal || (err != nil) != c.unknown || (c.unknown && w.Status().Error == "") {
			t.Errorf("%s: update %v, internal %v, %v; status %+v", c.name, ok, internal, err, w.Status())
		}
		want := Active
		if c.code < 0 {
			want = Unavailable
		}
		if p := w.Status().Phase; p != want {
			t.Errorf("%s: phase %s", c.name, p)
		}
	}
}

// The real client library must report a missing socket in a recognizable way.
func TestNotRunning(t *testing.T) {
	w := New(func() {})
	w.client.Socket, w.client.UseSocketOnly = filepath.Join(t.TempDir(), "sock"), true
	if _, err := w.client.Status(t.Context()); err == nil || !notRunning(err) {
		t.Errorf("not recognized: %v", err)
	}
}
