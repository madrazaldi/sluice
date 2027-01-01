package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tunnel"
)

type fakeTunnel struct {
	mu  sync.Mutex
	st  tunnel.Status
	sel tunnel.Selection
}

func (f *fakeTunnel) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (f *fakeTunnel) Status() tunnel.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}
func (f *fakeTunnel) Locations() []tunnel.Location { return nil }
func (f *fakeTunnel) Select(s tunnel.Selection) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sel = s
}
func (f *fakeTunnel) Dial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("tunnel")
}

type fakeSys struct {
	mu  sync.Mutex
	url string
}

func (f *fakeSys) Engage(u string) error { f.mu.Lock(); defer f.mu.Unlock(); f.url = u; return nil }
func (f *fakeSys) Restore() error        { return f.Engage("") }
func (f *fakeSys) get() string           { f.mu.Lock(); defer f.mu.Unlock(); return f.url }

func start(t *testing.T, edit func(*config.Config)) (*App, *fakeTunnel, *fakeSys, *ipc.Client, func()) {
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
	ft, fs := &fakeTunnel{st: tunnel.Status{Phase: tunnel.NeedsLogin}}, &fakeSys{}
	if err := a.init(ft, fs); err != nil {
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
	a, ft, fs, c, stop := start(t, nil)
	if _, err := c.Do(ipc.Command{Op: ipc.OpEnable, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if fs.get() != "" {
		t.Fatal("captured traffic before the tunnel ever worked; the user could not sign in")
	}
	set := func(p tunnel.Phase) {
		ft.mu.Lock()
		ft.st.Phase = p
		ft.mu.Unlock()
		a.kick()
	}
	set(tunnel.Connected)
	eventually(t, "proxy engaged", func() bool { return fs.get() != "" })
	first := fs.get()

	// Fail closed: a broken tunnel keeps traffic captured.
	set(tunnel.Connecting)
	time.Sleep(50 * time.Millisecond)
	if fs.get() != first {
		t.Error("released traffic while the tunnel was down")
	}

	// New rules need a new URL, or browsers keep the old file.
	if _, err := c.Do(ipc.Command{Op: ipc.OpAdd, Mode: rules.Include, Kind: ipc.KindSite, Value: "https://Example.com/x"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "new PAC URL", func() bool { return fs.get() != first })
	if code, body := fetch(t, fs.get()); code != 200 || !strings.Contains(body, `"example.com":true`) {
		t.Errorf("PAC: %d %s", code, body)
	}
	if code, _ := fetch(t, a.pacPrefix()+"wrong/x.pac"); code != 404 {
		t.Errorf("PAC without the token: %d", code)
	}

	if _, err := c.Do(ipc.Command{Op: ipc.OpEnable}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "proxy released", func() bool { return fs.get() == "" })
	c.Do(ipc.Command{Op: ipc.OpEnable, Enabled: true})
	eventually(t, "proxy engaged again", func() bool { return fs.get() != "" })
	stop()
	if fs.get() != "" {
		t.Error("system proxy left behind on exit")
	}
}

func TestCapturesAtLaunchOnceOnboarded(t *testing.T) {
	_, _, fs, _, _ := start(t, func(c *config.Config) { c.Enabled, c.Onboarded = true, true })
	eventually(t, "proxy engaged without waiting for the tunnel", func() bool { return fs.get() != "" })
}

func TestCommands(t *testing.T) {
	_, ft, _, c, _ := start(t, nil)
	s, err := c.State(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan ipc.State)
	go func() { x, _ := c.State(context.Background(), s.Rev); got <- x }()
	if _, err := c.Do(ipc.Command{Op: ipc.OpMode, Mode: rules.Exclude}); err != nil {
		t.Fatal(err)
	}
	if x := <-got; x.Mode != rules.Exclude || x.Rev == s.Rev {
		t.Errorf("watcher got %+v", x)
	}
	for _, cmd := range []ipc.Command{
		{Op: ipc.OpAdd, Mode: rules.Exclude, Kind: ipc.KindApp, Value: "/usr/bin/foo"},
		{Op: ipc.OpAdd, Mode: rules.Exclude, Kind: ipc.KindApp, Value: "/usr/bin/foo"}, // no duplicate
		{Op: ipc.OpAdd, Mode: rules.Exclude, Kind: ipc.KindSite, Value: "8.8.8.0/24"},
		{Op: ipc.OpAdd, Mode: rules.Include, Kind: ipc.KindSite, Value: "a.com"},
		{Op: ipc.OpExit, Exit: config.Exit{Country: "CH", City: "ZRH"}},
	} {
		if s, err = c.Do(cmd); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.Exclude.Apps) != 1 || len(s.Exclude.Sites) != 1 || len(s.Include.Sites) != 1 || len(s.Include.Apps) != 0 {
		t.Errorf("lists: %+v %+v", s.Include, s.Exclude)
	}
	if ft.sel != (tunnel.Selection{CountryCode: "CH", CityCode: "ZRH"}) {
		t.Errorf("selection: %+v", ft.sel)
	}
	if s, err = c.Do(ipc.Command{Op: ipc.OpRemove, Mode: rules.Exclude, Kind: ipc.KindApp, Value: "/usr/bin/foo"}); err != nil || len(s.Exclude.Apps) != 0 {
		t.Errorf("remove: %+v, %v", s.Exclude, err)
	}
	for _, cmd := range []ipc.Command{
		{Op: "x"}, {Op: ipc.OpMode, Mode: "x"},
		{Op: ipc.OpAdd, Mode: rules.Include, Kind: ipc.KindSite, Value: "no good"},
		{Op: ipc.OpAdd, Mode: rules.Include, Kind: "x", Value: "a.com"},
	} {
		if _, err := c.Do(cmd); err == nil {
			t.Errorf("%+v: want error", cmd)
		}
	}
}
