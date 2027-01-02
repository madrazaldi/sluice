// Package app is the main process: it ties the config, the state of Tailscale, the proxy
// and the system settings together and serves the user interfaces.
package app

import (
	"context"
	"crypto/sha256"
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

	"github.com/madrazaldi/sluice/internal/autostart"
	"github.com/madrazaldi/sluice/internal/bypass"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/helper"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/logfile"
	"github.com/madrazaldi/sluice/internal/proc"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/sysproxy"
	"github.com/madrazaldi/sluice/internal/tailnet"
	"github.com/madrazaldi/sluice/internal/update"
	"github.com/madrazaldi/sluice/internal/version"
	"golang.org/x/sys/unix"
)

// ErrRunning is returned by New if another instance uses the same directory.
var ErrRunning = errors.New("sluice is already running")

type watcher interface {
	Run(context.Context)
	Status() tailnet.Status
	Names() []string
	Routes() []netip.Prefix
}

type bypasser interface {
	Dial(ctx context.Context, network, address string) (net.Conn, error)
	DialAddr(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)
	Exchange(ctx context.Context, network string, query []byte) ([]byte, error)
	Ping(ctx context.Context, ip netip.Addr, direct bool, seq uint16, data []byte) error
	PingAddr(ctx context.Context, ip netip.Addr, v6 bool, id, seq uint16, data []byte) error
	Check() error
	Info() (iface string, dns []string, ipv6 bool, err error)
	Network() bypass.Network
	SetDNS(servers []string, fallback bool)
	DNSFellBack() bool
	Watch(context.Context)
}

type systemProxy interface {
	Engage(url string) ([]sysproxy.Target, error)
	Restore() error
}

type rootHelper interface {
	Available() bool
	Set(*helper.Policy) error
}

// App is the running application.
type App struct {
	store  *config.Store
	lock   *os.File
	tail   watcher
	bypass bypasser
	proxy  *proxy.Server
	sys    systemProxy
	helper rootHelper
	helped bool // the helper was in use; only reconcile uses this
	quit   context.CancelFunc

	proxyLn net.Listener
	ipcLn   net.Listener

	sync chan struct{}

	applyMu sync.Mutex
	applied *tailnet.Status // what the proxy was last set up for
	set     *rules.Set      // the rules in effect, or nil
	plans   uint64          // number of calls of apply

	mu          sync.Mutex
	state       ipc.State
	described   uint64        // the latest plan in state
	changed     chan struct{} // closed and replaced on every change
	pac         []byte
	pausedUntil time.Time
	inspect     bool
	network     string   // ID of the network that was last joined
	ineffective []string // listed apps that ignore the proxy settings

	windowMu sync.Mutex
	window   *exec.Cmd
}

// New prepares the application in dir and claims its ports and sockets.
func New(dir string) (*App, error) {
	store, lock, err := claim(dir)
	if err != nil {
		return nil, err
	}
	a := &App{store: store, lock: lock}
	w := tailnet.New(a.kick)
	d := bypass.New(w.InternalName, w.InternalAddr, a.networkChanged)
	h := &helper.Client{Path: helper.Socket}
	h.OnLost(a.kick)
	if err := a.init(w, d, nil, h); err != nil {
		lock.Close()
		return nil, err
	}
	return a, nil
}

// CrashName is the file, in the config directory, that gets the details of a
// crash.
const CrashName = "crash.log"

// Files are all files that sluice creates in the config directory.
var Files = []string{
	"config.json", "local.key", "lock", backupName, ipc.SocketName, sandbox.SocketName,
	logfile.Name, logfile.Name + ".old", CrashName,
}

const backupName = "system-proxy-backup.json"

func pacDir(s *config.Store) string { return "/pac/" + s.Token("pac") + "/" }

// Restore puts back the system proxy settings that a crashed process using dir
// left behind. It returns the names of those that are out of reach now, like a
// network service that is disabled; their backup is kept.
func Restore(dir string) (left []string, err error) {
	store, lock, err := claim(dir)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	m := sysproxy.New(store.Path(backupName), pacDir(store))
	if err := m.Restore(); err != nil {
		return nil, err
	}
	return m.Left()
}

// claim opens dir for this process alone.
func claim(dir string) (*config.Store, *os.File, error) {
	store, err := config.Open(dir)
	if err != nil {
		return nil, nil, err
	}
	lock, err := os.OpenFile(store.Path("lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, nil, ErrRunning
	}
	return store, lock, nil
}

func (a *App) init(w watcher, d bypasser, sys systemProxy, h rootHelper) (err error) {
	a.sync = make(chan struct{}, 1)
	a.tail, a.bypass, a.helper = w, d, h
	a.joinNetwork()
	cfg := a.store.Get()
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
		sys = sysproxy.New(a.store.Path(backupName), pacDir(a.store))
	}
	a.sys = sys
	sock := a.store.Path(ipc.SocketName)
	os.Remove(sock) // stale: we hold the lock
	if a.ipcLn, err = net.Listen("unix", sock); err != nil {
		a.proxyLn.Close()
		return err
	}
	a.state.Version = version.String()
	a.state.ProxyAddr = a.proxyLn.Addr().String()
	a.state.Autostart = autostart.Enabled()
	a.apply()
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
	go a.bypass.Watch(ctx)
	go a.checkUpdates(ctx)
	if sandbox.Supported {
		go func() {
			if err := sandbox.Serve(ctx, a.store.Path(sandbox.SocketName), a.sandboxNetwork, log.Printf); err != nil {
				log.Printf("\"sluice run\" is unavailable: %v", err)
			}
		}()
	}

	a.kick()
	// Events cover almost everything. The rest, like new network services on
	// macOS, can wait, so that the computer can sleep.
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	look := time.NewTicker(time.Minute)
	defer look.Stop()
	hadHelper := a.helper.Available()
	var err error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err = <-errs:
			break loop
		case <-look.C:
			has := a.helper.Available()
			if !a.findIneffective() && has == hadHelper {
				continue
			}
			hadHelper = has
		case <-tick.C:
		case <-a.sync:
		}
		a.reconcile()
	}
	a.helper.Set(nil)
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

// networkChanged is called when the computer's network changed. moved is set if
// it is another one.
func (a *App) networkChanged(moved bool) {
	if moved {
		a.proxy.CloseAll(true)
	}
	a.kick()
}

// joinNetwork activates the profile that the user chose for the network, once
// after joining it.
func (a *App) joinNetwork() {
	id := a.bypass.Network().ID
	a.mu.Lock()
	joined := id != "" && id != a.network
	if joined {
		a.network = id
	}
	a.mu.Unlock()
	if !joined {
		return
	}
	cfg := a.store.Get()
	if n := cfg.Network(id); n != nil && n.Profile != "" && n.Profile != cfg.Title() {
		if _, err := a.store.Update(func(c *config.Config) error { return c.Use(n.Profile) }); err != nil {
			log.Printf("profile for %s: %v", n.Name, err)
		} else {
			log.Printf("joined %s; using profile %s", n.Name, n.Profile)
		}
	}
}

// plan is what should be in effect.
type plan struct {
	cfg    config.Config
	ts     tailnet.Status
	set    *rules.Set // nil if there is nothing to split
	engage bool       // the system proxy
	policy *helper.Policy
	// current reports whether no newer plan was made.
	current func() bool
	// unhelpful is why the helper cannot be used.
	unhelpful error
	// describe puts all of this into the published state, unless a newer plan
	// is there already. Pass it to update.
	describe func(*ipc.State)
}

// apply sets up the proxy for the config and the current state of Tailscale.
// Without an exit node there is nothing to go around.
func (a *App) apply() plan {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	p := plan{cfg: a.store.Get(), ts: a.tail.Status()}
	network := a.bypass.Network()
	known := p.cfg.Network(network.ID)
	untrusted := p.cfg.TrustedOnly && (network.ID == "" || known == nil || !known.Trusted)
	a.bypass.SetDNS(p.cfg.DNSServers, p.cfg.DNSFallback)
	a.proxy.History.Enable(p.cfg.History)

	a.mu.Lock()
	var paused *time.Time
	if time.Now().Round(0).Before(a.pausedUntil) { // the clock on the wall, which sleep does not stop
		t := a.pausedUntil
		paused = &t
	}
	inspect := a.inspect
	a.mu.Unlock()

	pac := directPAC
	idle := false
	if p.cfg.Enabled && p.ts.Phase == tailnet.Active && paused == nil && !untrusted {
		list := *p.cfg.List(p.cfg.Mode)
		if p.cfg.UseHelper && a.helper.Available() {
			p.policy, p.unhelpful = helper.NewPolicy(p.cfg.Mode, list, a.tail.Routes())
		}
		var err error
		if p.set, err = rules.CompileWith(p.cfg.Mode, list, rules.Options{
			Local: a.tail.Names(),
			All:   inspect,
		}); err != nil {
			log.Panicf("config was validated: %v", err)
		}
		if idle = p.set.Idle(); !idle || inspect {
			p.engage = p.cfg.ManageSystemProxy
			pac = p.set.PAC(a.proxyLn.Addr().String())
		}
	}
	a.mu.Lock()
	a.pac = pac
	a.mu.Unlock()
	a.set = p.set
	a.proxy.SetRules(p.set)
	moved := false
	if last := a.applied; last != nil && (last.Phase != p.ts.Phase || last.Exit != p.ts.Exit) {
		a.proxy.CloseAll(false) // these were opened by way of the previous exit
		moved = true
	}
	a.applied = &p.ts
	a.plans++
	number := a.plans
	p.current = func() bool {
		a.applyMu.Lock()
		defer a.applyMu.Unlock()
		return number == a.plans
	}
	p.describe = func(s *ipc.State) {
		if number < a.described {
			return // the user changed something in the meantime
		}
		a.described = number
		if moved || network != s.Network {
			s.Verified = nil
		}
		s.Config, s.Tailscale, s.Network = p.cfg, p.ts, network
		s.PausedUntil, s.Untrusted, s.Idle, s.Inspect = paused, untrusted, idle, inspect
		if p.set == nil {
			s.Problem = ""
		}
	}
	return p
}

// reconcile brings the system proxy settings, the helper and the published
// state in line with the config and Tailscale. Only Run calls it.
func (a *App) reconcile() {
	a.joinNetwork()
	p := a.apply()
	h := ipc.Helper{Supported: helper.Supported, Running: a.helper.Available()}
	if p.policy == nil {
		if err := a.helper.Set(nil); err != nil {
			h.Error = err.Error()
			log.Printf("helper: %v", err)
		}
	}
	sp := ipc.SystemProxy{Managed: p.cfg.ManageSystemProxy}
	var err error
	if p.engage {
		sp.Targets, err = a.sys.Engage(a.pacURL())
		sp.Active = err == nil
	} else {
		err = a.sys.Restore()
	}
	if err != nil {
		sp.Error = err.Error()
		log.Printf("system proxy: %v", err)
	}
	if p.unhelpful != nil && h.Error == "" {
		h.Error = p.unhelpful.Error()
	} else if p.policy != nil && p.current() {
		err := a.helper.Set(p.policy)
		if err == nil && !p.current() {
			// The user changed something meanwhile. The next reconcile, which
			// is due already, sets the helper up again if it is still wanted.
			err = a.helper.Set(nil)
			if err == nil {
				err = errors.New("the settings have just changed")
			}
		}
		if err != nil {
			h.Error = err.Error()
			log.Printf("helper: %v", err)
		} else {
			h.Active = true
			if !a.helped {
				// The helper's client has cut these off.
				a.helped = true
				a.proxy.CloseAll(false)
			}
		}
	}
	problem := ""
	if p.set != nil {
		if err := a.bypass.Check(); err != nil {
			problem = err.Error()
		} else {
			problem = p.ts.Error
		}
	}
	a.update(func(s *ipc.State) {
		p.describe(s)
		s.SystemProxy, s.Helper, s.Problem = sp, h, problem
	})
}

// update changes the published state and tells everyone who waits for it.
func (a *App) update(fn func(*ipc.State)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.state
	fn(&next)
	next.Warnings = a.warnings(&next)
	if a.state.Rev != 0 && reflect.DeepEqual(a.state, next) {
		return
	}
	next.Rev++
	a.state = next
	close(a.changed)
	a.changed = make(chan struct{})
}

// warnings lists what works only in part. The caller holds a.mu.
func (a *App) warnings(s *ipc.State) (out []ipc.Warning) {
	add := func(title, text string) { out = append(out, ipc.Warning{Title: title, Text: text}) }
	if s.Tailscale.NoLAN {
		add("The exit node cuts off your local network",
			"Printers, file shares and local containers may be unreachable. To allow them, run: tailscale set --exit-node-allow-lan-access")
	}
	if !s.Splitting() {
		return out
	}
	if a.bypass.DNSFellBack() {
		add("Names were looked up through the exit node",
			"The DNS servers of your network did not answer for a site that goes around the exit node. Other servers can be chosen in the settings.")
	}
	for _, t := range s.SystemProxy.Targets {
		if t.Error != "" && s.SystemProxy.Active {
			add("Proxy settings of "+t.Name+" could not be changed", t.Error)
		}
	}
	if s.Helper.Error != "" {
		add("The helper is not in use", s.Helper.Error)
	}
	if s.Mode == rules.Exclude && !s.Helper.Active {
		list := s.List()
		for _, name := range a.ineffective {
			if !slices.ContainsFunc(list, func(r rules.Rule) bool { return r.App == name && r.Site == "" && !r.Off && !r.Except }) {
				continue
			}
			title := rules.AppName(name) + " seems to ignore the proxy settings"
			if sandbox.Supported {
				add(title, "Its connections still use the exit node. Start it with \"sluice run\", or install the helper, to go around it.")
			} else {
				add(title, "Its connections still use the exit node. If it has a proxy setting of its own, use "+s.ProxyAddr+".")
			}
		}
	}
	return out
}

// findIneffective looks for listed apps that connect to the internet by
// themselves and never came to the proxy. It reports whether that changed.
func (a *App) findIneffective() bool {
	a.mu.Lock()
	s := a.state
	a.mu.Unlock()
	var listed, found []string
	if s.Splitting() && s.Mode == rules.Exclude && !s.Helper.Active {
		for _, r := range s.List() {
			if r.Site == "" && !r.Off && !r.Except {
				listed = append(listed, r.App)
			}
		}
	}
	if len(listed) > 0 {
		online := proc.Online()
		for _, l := range listed {
			if !a.proxy.Used(l) && slices.ContainsFunc(online, func(p rules.App) bool { return rules.MatchApp(l, p) }) {
				found = append(found, l)
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := !slices.Equal(found, a.ineffective)
	a.ineffective = found
	return changed
}

// checkUpdates looks for a newer release once a day.
func (a *App) checkUpdates(ctx context.Context) {
	if version.Release() == "" {
		return
	}
	var last time.Time
	wait := time.Minute // until the network is probably there
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Hour
		if !a.store.Get().CheckUpdates {
			a.update(func(s *ipc.State) { s.Update = nil })
			continue
		}
		if time.Since(last.Round(0)) < 24*time.Hour {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		r, err := update.Check(cctx, version.Release())
		cancel()
		if err != nil {
			log.Printf("looking for updates: %v", err)
			continue
		}
		last = time.Now()
		a.update(func(s *ipc.State) { s.Update = r })
	}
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

// directPAC is served while there is nothing to split.
var directPAC = []byte("function FindProxyForURL() { return \"DIRECT\"; }\n")

// pacDir contains a secret, because any website can make a browser request the
// PAC file. It also identifies the URL as ours.
func (a *App) pacDir() string { return pacDir(a.store) }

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

// Window returns the program that shows the settings window, which is installed
// next to this one.
func Window() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return "", err
	}
	window := filepath.Join(filepath.Dir(self), "sluice-window")
	if _, err := os.Stat(window); err != nil {
		return "", fmt.Errorf("the settings window is not installed: %w", err)
	}
	return window, nil
}

// OpenSettings shows the settings window. An open window is replaced, which
// reliably brings it to the front.
func (a *App) OpenSettings() error {
	window, err := Window()
	if err != nil {
		return err
	}
	a.closeWindow()
	cmd := exec.Command(window)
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
