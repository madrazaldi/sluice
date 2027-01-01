// Package app is the main process: it ties the config, the state of Tailscale, the proxy
// and the system settings together and serves the user interfaces.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/madrazaldi/sluice/internal/bypass"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/proc"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/sysproxy"
	"github.com/madrazaldi/sluice/internal/tailnet"
	"golang.org/x/sys/unix"
)

// ErrRunning is returned by New if another instance uses the same directory.
var ErrRunning = errors.New("sluice is already running")

type watcher interface {
	Run(context.Context)
	Status() tailnet.Status
}

type bypasser interface {
	Dial(ctx context.Context, network, address string) (net.Conn, error)
	DialAddr(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)
	Check() error
}

type systemProxy interface {
	Engage(url string) error
	Restore() error
}

// App is the running application.
type App struct {
	store  *config.Store
	lock   *os.File
	tail   watcher
	bypass bypasser
	proxy  *proxy.Server
	sys    systemProxy
	quit   context.CancelFunc

	proxyLn net.Listener
	ipcLn   net.Listener

	sync chan struct{}

	applyMu sync.Mutex
	applied *tailnet.Status // what the proxy was last set up for

	mu      sync.Mutex
	state   ipc.State
	changed chan struct{} // closed and replaced on every change
	pac     []byte

	windowMu sync.Mutex
	window   *exec.Cmd
}

// New prepares the application in dir and claims its ports and sockets.
func New(dir string) (*App, error) {
	store, err := config.Open(dir)
	if err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(store.Path("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, ErrRunning
	}
	a := &App{store: store, lock: lock}
	w := tailnet.New(a.kick)
	d := bypass.New(w.InternalName, w.InternalAddr, func() { a.proxy.CloseAll(true); a.kick() })
	if err := a.init(w, d, nil); err != nil {
		lock.Close()
		return nil, err
	}
	return a, nil
}

func (a *App) init(w watcher, d bypasser, sys systemProxy) (err error) {
	cfg := a.store.Get()
	a.tail, a.bypass = w, d
	a.sync = make(chan struct{}, 1)
	a.changed = make(chan struct{})
	a.pac = directPAC
	a.proxy = &proxy.Server{
		Bypass: d.Dial,
		System: (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		Lookup: proc.Lookup,
		Token:  a.store.Token("proxy"),
		PAC:    http.HandlerFunc(a.servePAC),
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.ProxyPort))
	if a.proxyLn, err = net.Listen("tcp", addr); err != nil {
		return fmt.Errorf("%w (change proxy_port in %s)", err, a.store.Path("config.json"))
	}
	if sys == nil {
		sys = sysproxy.New(a.store.Path("system-proxy-backup.json"), a.pacDir())
	}
	a.sys = sys
	sock := a.store.Path(ipc.SocketName)
	os.Remove(sock) // stale: we hold the lock
	if a.ipcLn, err = net.Listen("unix", sock); err != nil {
		a.proxyLn.Close()
		return err
	}
	a.apply(cfg)
	return os.Chmod(sock, 0o600)
}

// Run serves until ctx is done, then restores the system settings.
func (a *App) Run(ctx context.Context) error {
	ctx, a.quit = context.WithCancel(ctx)
	defer a.quit()
	defer a.lock.Close()
	errs := make(chan error, 4)
	srv := &http.Server{Handler: a.handler()}
	go func() { errs <- a.proxy.Serve(a.proxyLn) }()
	go func() { errs <- srv.Serve(a.ipcLn) }()
	go a.tail.Run(ctx)
	if sandbox.Supported {
		go func() {
			if err := sandbox.Serve(ctx, a.store.Path(sandbox.SocketName), a.bypass.DialAddr, log.Printf); err != nil {
				log.Printf("\"sluice run\" is unavailable: %v", err)
			}
		}()
	}

	a.kick()
	tick := time.NewTicker(15 * time.Second) // new network services
	defer tick.Stop()
	var err error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err = <-errs:
			break loop
		case <-tick.C:
		case <-a.sync:
		}
		a.reconcile()
	}
	// Restore first: programs should find working settings again before the
	// proxy disappears.
	if rerr := a.sys.Restore(); rerr != nil {
		err = errors.Join(err, fmt.Errorf("restoring the system proxy settings: %w", rerr))
	}
	a.closeWindow()
	a.quit()
	a.proxyLn.Close()
	srv.Close()
	return err
}

// Quit makes Run return.
func (a *App) Quit() { a.quit() }

func (a *App) kick() {
	select {
	case a.sync <- struct{}{}:
	default:
	}
}

// apply sets up the proxy for cfg and the current state of Tailscale, which it
// returns. Without an exit node there is nothing to go around.
func (a *App) apply(cfg config.Config) tailnet.Status {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	ts := a.tail.Status()
	var set *rules.Set
	pac := directPAC
	if cfg.Enabled && ts.Phase == tailnet.Active {
		var err error
		if set, err = rules.Compile(cfg.Mode, *cfg.List(cfg.Mode)); err != nil {
			log.Panicf("config was validated: %v", err)
		}
		pac = set.PAC(a.proxyLn.Addr().String())
	}
	a.mu.Lock()
	a.pac = pac
	a.mu.Unlock()
	a.proxy.SetRules(set)
	if p := a.applied; p != nil && (p.Phase != ts.Phase || p.Exit != ts.Exit) {
		a.proxy.CloseAll(false) // these were opened by way of the previous exit
	}
	a.applied = &ts
	return ts
}

// reconcile brings the system proxy settings and the published state in line
// with the config and Tailscale. Only Run calls it.
func (a *App) reconcile() {
	cfg := a.store.Get()
	ts := a.apply(cfg)
	sp := ipc.SystemProxy{Managed: cfg.ManageSystemProxy}
	if cfg.Enabled && cfg.ManageSystemProxy && ts.Phase == tailnet.Active {
		if err := a.sys.Engage(a.pacURL()); err != nil {
			sp.Error = err.Error()
			log.Printf("system proxy: %v", err)
		} else {
			sp.Active = true
		}
	} else if err := a.sys.Restore(); err != nil {
		sp.Error = err.Error()
		log.Printf("system proxy: %v", err)
	}
	problem := ""
	if cfg.Enabled && ts.Phase == tailnet.Active {
		if err := a.bypass.Check(); err != nil {
			problem = err.Error()
		} else {
			problem = ts.Error
		}
	}
	a.publish(cfg, ts, sp, problem)
}

func (a *App) publish(cfg config.Config, ts tailnet.Status, sp ipc.SystemProxy, problem string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := ipc.State{
		Rev: a.state.Rev, Enabled: cfg.Enabled, Mode: cfg.Mode, Include: cfg.Include, Exclude: cfg.Exclude,
		Tailscale: ts, Problem: problem, SystemProxy: sp,
		ProxyAddr: a.proxyLn.Addr().String(),
	}
	if a.state.Rev != 0 && reflect.DeepEqual(a.state, next) {
		return
	}
	next.Rev++
	a.state = next
	close(a.changed)
	a.changed = make(chan struct{})
}

// State returns the state as soon as its Rev differs from rev, or when ctx is
// done.
func (a *App) State(ctx context.Context, rev uint64) ipc.State {
	for {
		a.mu.Lock()
		s, ch := a.state, a.changed
		a.mu.Unlock()
		if s.Rev != rev && s.Rev != 0 {
			return s
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return s
		}
	}
}

// Do executes a command from a user interface.
func (a *App) Do(c ipc.Command) error {
	var change func(*config.Config) error
	switch c.Op {
	case ipc.OpEnable:
		change = func(cfg *config.Config) error { cfg.Enabled = c.Enabled; return nil }
	case ipc.OpMode:
		change = func(cfg *config.Config) error { cfg.Mode = c.Mode; return nil }
	case ipc.OpAdd, ipc.OpRemove:
		change = func(cfg *config.Config) error { return editList(cfg, c) }
	case ipc.OpSettings:
		return a.OpenSettings()
	case ipc.OpQuit:
		a.Quit()
		return nil
	default:
		return fmt.Errorf("unknown command %q", c.Op)
	}
	cfg, err := a.store.Update(change)
	if err != nil {
		return err
	}
	ts := a.apply(cfg)
	// Show the new settings at once; changing the system proxy takes a while.
	a.mu.Lock()
	sp, problem := a.state.SystemProxy, a.state.Problem
	a.mu.Unlock()
	a.publish(cfg, ts, sp, problem)
	a.kick()
	return nil
}

func editList(cfg *config.Config, c ipc.Command) error {
	if !c.Mode.Valid() {
		return fmt.Errorf("unknown mode %q", c.Mode)
	}
	list, normalize := &cfg.List(c.Mode).Sites, rules.NormalizeSite
	switch c.Kind {
	case ipc.KindSite:
	case ipc.KindApp:
		list, normalize = &cfg.List(c.Mode).Apps, rules.NormalizeApp
	default:
		return fmt.Errorf("unknown kind %q", c.Kind)
	}
	v, err := normalize(c.Value)
	if err != nil {
		return err
	}
	i := slices.Index(*list, v)
	switch {
	case c.Op == ipc.OpRemove && i >= 0:
		*list = slices.Delete(*list, i, i+1)
	case c.Op == ipc.OpRemove:
		return fmt.Errorf("%s is not in the list", v)
	case i < 0:
		*list = append(*list, v)
	}
	return nil
}

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		rev, _ := strconv.ParseUint(r.FormValue("rev"), 10, 64)
		reply(w, a.State(ctx, rev))
	})
	mux.HandleFunc("POST /do", func(w http.ResponseWriter, r *http.Request) {
		var c ipc.Command
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := a.Do(c); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, a.State(r.Context(), 0))
	})
	mux.HandleFunc("GET /apps", func(w http.ResponseWriter, r *http.Request) {
		self, _ := os.Executable()
		if b := rules.Bundle(self); b != "" {
			self = b
		}
		reply(w, slices.DeleteFunc(proc.Running(), func(p string) bool { return p == self }))
	})
	return mux
}

// directPAC is served while there is nothing to split.
var directPAC = []byte("function FindProxyForURL() { return \"DIRECT\"; }\n")

// pacDir contains a secret, because any website can make a browser request the
// PAC file. It also identifies the URL as ours.
func (a *App) pacDir() string { return "/pac/" + a.store.Token("pac") + "/" }

// pacURL changes with the content, because browsers cache PAC files by URL.
func (a *App) pacURL() string {
	a.mu.Lock()
	sum := sha256.Sum256(a.pac)
	a.mu.Unlock()
	return fmt.Sprintf("http://%s%s%x.pac", a.proxyLn.Addr(), a.pacDir(), sum[:4])
}

func (a *App) servePAC(w http.ResponseWriter, r *http.Request) {
	dir, _ := filepath.Split(r.URL.Path)
	if r.Host != a.proxyLn.Addr().String() || dir != a.pacDir() {
		http.Error(w, "This is sluice's proxy port, not a website.", http.StatusNotFound)
		return
	}
	a.mu.Lock()
	pac := a.pac
	a.mu.Unlock()
	h := w.Header()
	h.Set("Content-Type", "application/x-ns-proxy-autoconfig")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.Write(pac)
}

// OpenSettings shows the settings window. It is a separate process, because the
// window and the tray icon both need the process's main thread. An open window
// is replaced, which reliably brings it to the front.
func (a *App) OpenSettings() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	a.closeWindow()
	cmd := exec.Command(self, "settings")
	cmd.Env = append(os.Environ(), "SLUICE_DIR="+filepath.Dir(a.store.Path("x")))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	a.windowMu.Lock()
	defer a.windowMu.Unlock()
	if err := cmd.Start(); err != nil {
		return err
	}
	a.window = cmd
	go func() {
		cmd.Wait()
		a.windowMu.Lock()
		if a.window == cmd {
			a.window = nil
		}
		a.windowMu.Unlock()
	}()
	return nil
}

func (a *App) closeWindow() {
	a.windowMu.Lock()
	defer a.windowMu.Unlock()
	if a.window != nil {
		a.window.Process.Signal(os.Interrupt)
		a.window = nil
	}
}
