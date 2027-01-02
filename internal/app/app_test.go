package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/madrazaldi/sluice/internal/bypass"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/helper"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/sysproxy"
	"github.com/madrazaldi/sluice/internal/tailnet"
	"golang.org/x/net/dns/dnsmessage"
)

type fakeTailscale struct {
	mu sync.Mutex
	st tailnet.Status
}

func (f *fakeTailscale) Names() []string        { return []string{"corp.example"} }
func (f *fakeTailscale) Routes() []netip.Prefix { return nil }

func (f *fakeTailscale) Run(ctx context.Context) { <-ctx.Done() }
func (f *fakeTailscale) Status() tailnet.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

type fakeBypass struct {
	mu  sync.Mutex
	net bypass.Network
}

func (*fakeBypass) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("bypass")
}
func (*fakeBypass) DialAddr(context.Context, string, netip.AddrPort) (net.Conn, error) {
	return nil, errors.New("bypass")
}
func (*fakeBypass) Exchange(context.Context, string, []byte) ([]byte, error) {
	m := dnsmessage.Message{
		Header:    dnsmessage.Header{Response: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("Site.com."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
		Answers: []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("site.com."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET},
			Body:   &dnsmessage.AResource{A: [4]byte{203, 0, 113, 9}},
		}},
	}
	return m.Pack()
}
func (*fakeBypass) Ping(_ context.Context, _ netip.Addr, direct bool, _ uint16, _ []byte) error {
	if direct {
		return errors.New("bypass")
	}
	return nil
}
func (*fakeBypass) PingAddr(context.Context, netip.Addr, bool, uint16, uint16, []byte) error {
	return errors.New("bypass")
}
func (*fakeBypass) Check() error { return errors.New("strict filtering") }
func (*fakeBypass) Info() (string, []string, bool, error) {
	return "eth0", []string{"192.0.2.53"}, false, nil
}
func (*fakeBypass) SetDNS([]string, bool)     {}
func (*fakeBypass) DNSFellBack() bool         { return false }
func (*fakeBypass) Watch(ctx context.Context) { <-ctx.Done() }
func (f *fakeBypass) Network() bypass.Network {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.net
}

// calls records the order in which the system is changed.
type calls struct {
	mu  sync.Mutex
	log []string
}

func (c *calls) add(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.log) == 0 || c.log[len(c.log)-1] != s {
		c.log = append(c.log, s)
	}
}

func (c *calls) take() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := strings.Join(c.log, " ")
	c.log = nil
	return s
}

type fakeSys struct {
	calls
	mu   sync.Mutex
	url  string
	fail bool
}

func (f *fakeSys) Engage(u string) ([]sysproxy.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("locked down")
	}
	f.add("engage")
	f.url = u
	return []sysproxy.Target{{Name: "Test"}}, nil
}
func (f *fakeSys) Restore() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.add("restore")
	f.url = ""
	return nil
}
func (f *fakeSys) get() string { f.mu.Lock(); defer f.mu.Unlock(); return f.url }

// fakeHelper reports to the fakeSys it belongs to.
type fakeHelper struct {
	mu        sync.Mutex
	installed bool
	cur       *helper.Policy
	sys       *fakeSys
}

func (f *fakeHelper) Available() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.installed }
func (f *fakeHelper) policy() *helper.Policy {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cur
}
func (f *fakeHelper) Set(p *helper.Policy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p == nil && f.cur != nil {
		f.sys.add("helper-off")
	} else if p != nil {
		f.sys.add("helper-on")
	}
	f.cur = p
	return nil
}

func start(t *testing.T, edit func(*config.Config)) (*App, *fakeTailscale, *fakeSys, *ipc.Client, func()) {
	t.Helper()
	// Not t.TempDir: macOS limits socket paths to 104 bytes.
	dir, err := os.MkdirTemp("/tmp", "sluice")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if _, err := store.Update(func(c *config.Config) error {
		c.ProxyPort = port
		if edit != nil {
			edit(c)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{store: store}
	ft, fs := &fakeTailscale{st: tailnet.Status{Phase: tailnet.NoExit}}, &fakeSys{}
	if err := a.init(ft, &fakeBypass{}, fs, &fakeHelper{sys: fs}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := a.Run(ctx); err != nil {
			t.Error(err)
		}
	}()
	stop := sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	return a, ft, fs, ipc.NewClient(store.Path(ipc.SocketName)), stop
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func fetch(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestSystemProxyLifecycle(t *testing.T) {
	a, ft, fs, c, stop := start(t, func(c *config.Config) { c.Exclude = rules.List{{Site: "first.com"}} })
	set := func(s tailnet.Status) {
		ft.mu.Lock()
		ft.st = s
		ft.mu.Unlock()
		a.kick()
	}
	time.Sleep(50 * time.Millisecond)
	if fs.get() != "" {
		t.Fatal("changed the system proxy without an exit node")
	}
	set(tailnet.Status{Phase: tailnet.Active, Exit: "x", City: "Zurich"})
	eventually(t, "proxy engaged", func() bool { return fs.get() != "" })
	first := fs.get()
	if code, body := fetch(t, first); code != 200 || !strings.Contains(body, `"first.com":1`) {
		t.Errorf("PAC: %d %s", code, body)
	}
	s, err := c.State(t.Context(), 0)
	if err != nil || !s.Splitting() || s.Problem != "strict filtering" {
		t.Errorf("state: %+v, %v", s, err)
	}

	// New rules need a new URL, or browsers keep the old file.
	if _, err := c.Do(ipc.Command{Op: ipc.OpAdd, Mode: rules.Exclude, Rules: rules.List{{Site: "https://Example.com/x"}}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "new PAC URL", func() bool { return fs.get() != first })
	if code, body := fetch(t, fs.get()); code != 200 || !strings.Contains(body, `"example.com":1`) {
		t.Errorf("PAC: %d %s", code, body)
	}
	if code, _ := fetch(t, "http://"+a.proxyLn.Addr().String()+"/pac/"+"wrong/x.pac"); code != 404 {
		t.Errorf("PAC without the token: %d", code)
	}

	// Disconnecting in Tailscale releases everything; connecting resumes.
	old := fs.get()
	set(tailnet.Status{Phase: tailnet.NoExit})
	eventually(t, "proxy released without an exit node", func() bool { return fs.get() == "" })
	if _, body := fetch(t, old); body != string(directPAC) {
		t.Errorf("PAC without an exit node: %s", body)
	}
	set(tailnet.Status{Phase: tailnet.Active, Exit: "y"})
	eventually(t, "proxy engaged again", func() bool { return fs.get() != "" })

	if _, err := c.Do(ipc.Command{Op: ipc.OpEnable}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "proxy released when switched off", func() bool { return fs.get() == "" })
	c.Do(ipc.Command{Op: ipc.OpEnable, Enabled: true})
	eventually(t, "proxy engaged again", func() bool { return fs.get() != "" })
	stop()
	if fs.get() != "" {
		t.Error("system proxy left behind on exit")
	}
}

func TestCommands(t *testing.T) {
	_, _, _, c, _ := start(t, nil)
	s, err := c.State(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan ipc.State)
	go func() { x, _ := c.State(context.Background(), s.Rev); got <- x }()
	if _, err := c.Do(ipc.Command{Op: ipc.OpMode, Mode: rules.Include}); err != nil {
		t.Fatal(err)
	}
	if x := <-got; x.Mode != rules.Include || x.Rev == s.Rev {
		t.Errorf("watcher got %+v", x)
	}
	site, app := rules.Rule{Site: "8.8.8.0/24"}, rules.Rule{App: "/usr/bin/foo"}
	for _, cmd := range []ipc.Command{
		{Op: ipc.OpAdd, Mode: rules.Exclude, Rules: rules.List{app}},
		{Op: ipc.OpAdd, Mode: rules.Exclude, Rules: rules.List{app, site}}, // no duplicate
		{Op: ipc.OpAdd, Mode: rules.Include, Rules: rules.List{{Site: "a.com"}}},
		{Op: ipc.OpPreset, Mode: rules.Exclude, Name: "slack"},
		{Op: ipc.OpGroup, Mode: rules.Exclude, Name: "Slack"},
		{Op: ipc.OpEdit, Mode: rules.Exclude, Old: &site, Rules: rules.List{{Site: "9.9.9.0/24", Note: "x"}}},
	} {
		if s, err = c.Do(cmd); err != nil {
			t.Fatalf("%+v: %v", cmd, err)
		}
	}
	if len(s.Exclude) != 6 || s.Exclude[1].Site != "9.9.9.0/24" || !s.Exclude[3].Off || len(s.Include) != 1 {
		t.Errorf("lists: %+v %+v", s.Include, s.Exclude)
	}
	for _, cmd := range []ipc.Command{
		{Op: ipc.OpRemoveGroup, Mode: rules.Exclude, Name: "Slack"},
		{Op: ipc.OpRemove, Mode: rules.Exclude, Rules: rules.List{app}},
	} {
		if s, err = c.Do(cmd); err != nil {
			t.Fatalf("%+v: %v", cmd, err)
		}
	}
	if len(s.Exclude) != 1 {
		t.Errorf("after removing: %+v", s.Exclude)
	}
	for _, cmd := range []ipc.Command{
		{Op: "x"}, {Op: ipc.OpMode, Mode: "x"},
		{Op: ipc.OpAdd, Mode: rules.Include, Rules: rules.List{{Site: "no good"}}},
		{Op: ipc.OpAdd, Mode: rules.Include},
		{Op: ipc.OpEdit, Mode: rules.Exclude, Old: &app, Rules: rules.List{site}},
		{Op: ipc.OpRemove, Mode: rules.Exclude, Rules: rules.List{app}},
		{Op: ipc.OpGroup, Mode: rules.Exclude},
		{Op: ipc.OpProfile, Name: "nope"},
		{Op: ipc.OpLaunch, Name: "/nope"},
		{Op: ipc.OpConfigure, Settings: &config.Settings{}},
	} {
		if _, err := c.Do(cmd); err == nil {
			t.Errorf("%+v: want error", cmd)
		}
	}
}

var active = tailnet.Status{Phase: tailnet.Active, Exit: "x"}

func (f *fakeTailscale) set(s tailnet.Status) { f.mu.Lock(); defer f.mu.Unlock(); f.st = s }

func TestNothingListedChangesNothing(t *testing.T) {
	a, ft, fs, c, _ := start(t, nil)
	ft.set(active)
	a.kick()
	eventually(t, "idle", func() bool { s, _ := c.State(t.Context(), 0); return s.Idle })
	c.Do(ipc.Command{Op: ipc.OpInspect, Enabled: true})
	eventually(t, "inspecting needs the proxy", func() bool { return fs.get() != "" })
	r, err := c.Test(t.Context(), "a.com", "", false)
	if err != nil || !r.Proxied || r.Bypass {
		t.Errorf("while inspecting: %+v, %v", r, err)
	}
	c.Do(ipc.Command{Op: ipc.OpInspect})
	eventually(t, "released", func() bool { return fs.get() == "" })
	// An empty Include list means that nothing uses the exit node.
	c.Do(ipc.Command{Op: ipc.OpMode, Mode: rules.Include})
	eventually(t, "engaged", func() bool { return fs.get() != "" })
}

func TestSlowReconcileKeepsNewerState(t *testing.T) {
	a, _, _, c, _ := start(t, nil)
	old := a.apply()
	if _, err := c.Do(ipc.Command{Op: ipc.OpAddProfile, Name: "New"}); err != nil {
		t.Fatal(err)
	}
	a.update(old.describe)
	if s, _ := c.State(t.Context(), 0); s.Title() != "New" {
		t.Errorf("the state went back to %s", s.Title())
	}
}

func TestPause(t *testing.T) {
	a, ft, fs, c, _ := start(t, func(c *config.Config) { c.Exclude = rules.List{{Site: "a.com"}} })
	ft.set(active)
	a.kick()
	eventually(t, "engaged", func() bool { return fs.get() != "" })
	s, err := c.Do(ipc.Command{Op: ipc.OpPause, Minutes: 5})
	if err != nil || s.PausedUntil == nil || s.Splitting() {
		t.Fatalf("%+v, %v", s, err)
	}
	eventually(t, "released", func() bool { return fs.get() == "" })
	if a.proxy.Decide("a.com", nil).Bypass {
		t.Error("the proxy still bypasses the exit node")
	}
	a.mu.Lock()
	a.pausedUntil = time.Now().Add(-time.Second)
	a.mu.Unlock()
	a.kick()
	eventually(t, "resumed", func() bool { return fs.get() != "" })
}

func TestNetworks(t *testing.T) {
	a, ft, fs, c, _ := start(t, func(c *config.Config) {
		c.Exclude = rules.List{{Site: "a.com"}}
		c.TrustedOnly = true
		c.Profiles = []config.Profile{{Name: "Work", Mode: rules.Include}}
		c.Networks = []config.Network{{ID: "home", Trusted: true}, {ID: "work", Trusted: true, Profile: "Work"}, {ID: "cafe"}}
	})
	ft.set(active)
	fb := a.bypass.(*fakeBypass)
	join := func(id string) ipc.State {
		fb.mu.Lock()
		fb.net = bypass.Network{ID: id, Name: id}
		fb.mu.Unlock()
		a.networkChanged(true)
		var s ipc.State
		eventually(t, "network "+id, func() bool {
			s, _ = c.State(t.Context(), 0)
			return s.Network.ID == id && s.Tailscale.Phase == tailnet.Active
		})
		return s
	}
	for id, want := range map[string]bool{"": true, "cafe": true, "new": true, "home": false} {
		if s := join(id); s.Untrusted != want || s.Splitting() == want {
			t.Errorf("%q: untrusted %v", id, s.Untrusted)
		}
	}
	if s := join("work"); s.Title() != "Work" || s.Mode != rules.Include {
		t.Errorf("joined work, using %s", s.Title())
	}
	// The user may choose another one while they stay.
	c.Do(ipc.Command{Op: ipc.OpProfile, Name: config.DefaultProfile})
	a.reconcileSoon(t, fs)
	if s, _ := c.State(t.Context(), 0); s.Title() != config.DefaultProfile {
		t.Errorf("switched back to %s", s.Title())
	}
}

// reconcileSoon waits until a kick was handled.
func (a *App) reconcileSoon(t *testing.T, fs *fakeSys) {
	t.Helper()
	fs.take()
	a.kick()
	eventually(t, "reconciled", func() bool { fs.calls.mu.Lock(); defer fs.calls.mu.Unlock(); return len(fs.log) > 0 })
}

func TestHelperOrder(t *testing.T) {
	a, ft, fs, c, stop := start(t, func(c *config.Config) {
		c.Exclude = rules.List{{App: "/usr/bin/foo"}, {Site: "9.9.9.9", Except: true}}
	})
	fh := a.helper.(*fakeHelper)
	fh.mu.Lock()
	fh.installed = true
	fh.mu.Unlock()
	a.reconcileSoon(t, fs)
	fs.take()
	ft.set(active)
	a.kick()
	eventually(t, "helper in use", func() bool { return fh.policy() != nil })
	if got := fs.take(); got != "engage helper-on" {
		t.Errorf("starting: %s", got)
	}
	c.Do(ipc.Command{Op: ipc.OpEnable})
	eventually(t, "released", func() bool { return fs.get() == "" })
	if got := fs.take(); got != "helper-off restore" {
		t.Errorf("stopping: %s", got)
	}
	c.Do(ipc.Command{Op: ipc.OpEnable, Enabled: true})
	eventually(t, "helper in use again", func() bool { return fh.policy() != nil })
	// The helper cannot tell when foo connects to bank.com.
	c.Do(ipc.Command{Op: ipc.OpAdd, Mode: rules.Exclude, Rules: rules.List{{Site: "bank.com", Except: true}}})
	eventually(t, "reason", func() bool { s, _ := c.State(t.Context(), 0); return s.Helper.Error != "" && !s.Helper.Active })
	if fh.policy() != nil {
		t.Error("the helper is in use although it would break an exception")
	}
	stop()
}

func TestProfilesAndImport(t *testing.T) {
	_, _, _, c, _ := start(t, func(c *config.Config) { c.Exclude = rules.List{{Site: "a.com"}} })
	s, err := c.Do(ipc.Command{Op: ipc.OpAddProfile, Name: "Travel"})
	if err != nil || s.Title() != "Travel" || len(s.Exclude) != 1 {
		t.Fatalf("%+v, %v", s, err)
	}
	backup := s.Export()
	c.Do(ipc.Command{Op: ipc.OpRemove, Mode: rules.Exclude, Rules: rules.List{{Site: "a.com"}}})
	profiles, _, err := config.ParseImport(string(backup))
	if err != nil {
		t.Fatal(err)
	}
	s, err = c.Do(ipc.Command{Op: ipc.OpImport, Profiles: profiles})
	if err != nil || s.Title() != "Travel" || len(s.Exclude) != 1 || len(s.Profiles) != 1 {
		t.Errorf("%+v, %v", s, err)
	}
	if _, list, err := config.ParseImport("a.com, b.com # both\n"); err != nil || len(list) != 2 {
		t.Errorf("plain list: %v, %v", list, err)
	}
	for _, bad := range []string{"{}", `{"version":2,"profiles":[{}]}`, "{"} {
		if _, _, err := config.ParseImport(bad); err == nil {
			t.Errorf("%s: want error", bad)
		}
	}
}

func TestRoute(t *testing.T) {
	a, ft, fs, c, _ := start(t, func(c *config.Config) {
		c.Exclude = rules.List{{Site: "a.com"}, {Site: "b.com", App: "foo"}}
	})
	ft.set(active)
	a.kick()
	eventually(t, "engaged", func() bool { return fs.get() != "" })
	for _, tt := range []struct {
		target, app              string
		bypass, proxied, depends bool
	}{
		{"https://x.a.com:8443/y", "", true, true, false},
		{"a.com:80", "", true, true, false},
		{"c.com", "", false, false, false},
		{"b.com", "", false, true, true},
		{"b.com", "foo", true, true, false},
		{"host.corp.example", "", false, false, false},
	} {
		r, err := c.Test(t.Context(), tt.target, tt.app, false)
		if err != nil || r.Bypass != tt.bypass || r.Proxied != tt.proxied || r.DependsOnApp != tt.depends {
			t.Errorf("%s %s: %+v, %v", tt.target, tt.app, r, err)
		}
	}
	if r, err := c.Test(t.Context(), "a.com", "", true); err != nil || r.Error != "bypass" {
		t.Errorf("trying: %+v, %v", r, err)
	}
	for _, bad := range []string{"", "http://", "a b"} {
		if _, err := c.Test(t.Context(), bad, "", false); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestSandboxFollowsRules(t *testing.T) {
	a, ft, fs, _, _ := start(t, func(c *config.Config) { c.Exclude = rules.List{{Site: "site.com"}} })
	ft.set(active)
	a.kick()
	eventually(t, "engaged", func() bool { return fs.get() != "" })
	n := a.sandboxNetwork(sandbox.Program{Path: "/bin/x", FollowRules: true})
	ip := netip.MustParseAddr("203.0.113.9")
	if err := n.Ping(t.Context(), ip, false, 1, 1, nil); err != nil {
		t.Errorf("an address of no known site uses the exit node, got: %v", err)
	}
	q := dnsmessage.Message{Questions: []dnsmessage.Question{{
		Name: dnsmessage.MustNewName("Site.com."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
	}}}
	b, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := n.Dial(t.Context(), "udp", bypass.DNSAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write(b)
	if _, err := conn.Read(make([]byte, 1500)); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Dial(t.Context(), "tcp", netip.AddrPortFrom(ip, 443)); err == nil || err.Error() != "bypass" {
		t.Errorf("site.com by its address: %v", err)
	}
	if err := n.Ping(t.Context(), ip, false, 1, 1, nil); err == nil {
		t.Error("ping to site.com used the exit node")
	}
	for _, local := range []string{"127.0.0.1:80", "[::1]:80", "0.0.0.0:80"} {
		if _, err := n.Dial(t.Context(), "tcp", netip.MustParseAddrPort(local)); !errors.Is(err, errLocal) {
			t.Errorf("%s: %v", local, err)
		}
	}
	e := a.proxy.History.Entries()
	if len(e) != 1 || e[0].Host != "site.com" || !e[0].Bypass || e[0].Error == "" {
		t.Errorf("history: %+v", e)
	}
}

// Sites share addresses. What may be meant for the exit node must use it.
func TestSandboxSharedAddress(t *testing.T) {
	for _, mode := range []rules.Mode{rules.Exclude, rules.Include} {
		a, ft, _, _, stop := start(t, func(c *config.Config) {
			c.Mode = mode
			*c.List(mode) = rules.List{{Site: "listed.example"}}
		})
		ft.set(active)
		a.apply()
		around, through := "listed.example", "other.example"
		if mode == rules.Include {
			around, through = through, around
		}
		ip := netip.MustParseAddr("203.0.113.9")
		for _, order := range [][]string{{around, through}, {through, around}} {
			s := &session{app: a, who: rules.App{Paths: []string{"/bin/x"}}, follow: true, names: map[netip.Addr][]string{}}
			s.learn(around, []netip.Addr{ip})
			if !s.bypasses(s.host(ip)) {
				t.Errorf("%s: %s does not go around", mode, around)
			}
			for _, n := range order {
				s.learn(n, []netip.Addr{ip})
			}
			if got := s.host(ip); got != through {
				t.Errorf("%s %v: treated as %s", mode, order, got)
			}
		}
		stop()
	}
}

// A connection to an address must end when it may be meant for the exit node,
// because of another site there or of a changed rule.
func TestSandboxRecheck(t *testing.T) {
	a, ft, _, c, stop := start(t, func(c *config.Config) {
		c.Exclude = rules.List{{Site: "a.example"}, {Site: "b.example"}}
	})
	defer stop()
	ft.set(active)
	a.apply()
	ip := netip.MustParseAddr("203.0.113.9")
	for _, change := range []func(*session){
		func(s *session) { s.learn("other.example", []netip.Addr{ip}) },
		func(*session) {
			if _, err := c.Do(ipc.Command{Op: ipc.OpRemove, Mode: rules.Exclude, Rules: rules.List{{Site: "a.example"}}}); err != nil {
				t.Error(err)
			}
		},
	} {
		s := &session{app: a, who: rules.App{Paths: []string{"/bin/x"}}, follow: true, names: map[netip.Addr][]string{}}
		s.learn("a.example", []netip.Addr{ip})
		s.learn("b.example", []netip.Addr{ip})
		up, far := net.Pipe()
		conn, err := a.proxy.Connect(t.Context(), proxy.Request{
			Network: "udp", Host: func() string { return s.host(ip) }, Address: "203.0.113.9:443", App: s.who,
			Bypass: func(context.Context, string, string) (net.Conn, error) { return up, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		change(s)
		far.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := far.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("still open: %v", err)
		}
		conn.Close()
	}
}

// A rule for an address holds whatever names the address is known by.
func TestSandboxAddressRules(t *testing.T) {
	site := rules.Rule{Site: "203.0.113.0/24"}
	except := site
	except.Except = true
	for _, cfg := range []func(*config.Config){
		func(c *config.Config) { c.Mode, c.Include = rules.Include, rules.List{site} },
		func(c *config.Config) { c.Exclude = rules.List{except, {Site: "cdn.example"}} },
	} {
		a, ft, _, _, stop := start(t, cfg)
		ft.set(active)
		a.apply()
		s := &session{app: a, who: rules.App{Paths: []string{"/bin/x"}}, follow: true, names: map[netip.Addr][]string{}}
		ip := netip.MustParseAddr("203.0.113.9")
		s.learn("cdn.example", []netip.Addr{ip})
		if s.bypasses(s.host(ip)) {
			t.Error("the address leaves the exit node once it has a name")
		}
		stop()
	}
}
