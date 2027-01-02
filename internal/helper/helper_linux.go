package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/madrazaldi/sluice/internal/proc"
	"github.com/madrazaldi/sluice/internal/rules"
	"golang.org/x/sys/unix"
)

// Supported reports whether the helper exists on this system.
const Supported = true

const (
	cgroupFS = "/sys/fs/cgroup"
	// scanEvery is how soon a program that was just started is found. What it
	// starts itself is covered from the beginning.
	scanEvery = 500 * time.Millisecond

	// Packets with this mark skip Tailscale's routes. It is what tailscaled
	// uses for its own.
	markBypass = "0x80000"
	markMask   = "0xff0000"
	markRest   = "0xff00ffff"
)

// server applies the policies of connected users.
type server struct {
	nft func(script string) error
	// slice returns the control group that holds a user's programs.
	slice func(uid uint32) string
	tun   string // Tailscale's interface

	mu    sync.Mutex
	users map[uint32]*session
}

func newServer() *server {
	return &server{
		nft: runNFT, tun: "tailscale0", users: map[uint32]*session{},
		slice: func(uid uint32) string { return fmt.Sprintf("/user.slice/user-%d.slice", uid) },
	}
}

func runNFT(script string) error {
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (s *server) serve(ctx context.Context, ln *net.UnixListener) error {
	defer context.AfterFunc(ctx, func() { ln.Close() })()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Go(func() {
			defer c.Close()
			defer context.AfterFunc(ctx, func() { c.Close() })()
			if err := s.handle(ctx, c); err != nil {
				log.Print(err)
				json.NewEncoder(c).Encode(reply{err.Error()})
			}
		})
	}
}

func peer(c *net.UnixConn) (*unix.Ucred, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *unix.Ucred
	if cerr := raw.Control(func(fd uintptr) { cred, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); cerr != nil {
		return nil, cerr
	}
	return cred, err
}

// handle serves one client until it disconnects. A client can only affect
// programs of its own user.
func (s *server) handle(ctx context.Context, c *net.UnixConn) error {
	cred, err := peer(c)
	if err != nil {
		return err
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var p Policy
	dec := json.NewDecoder(io.LimitReader(c, 1<<20))
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("reading the policy: %w", err)
	}
	x, err := s.newSession(cred, &p)
	if err != nil {
		return err
	}
	if !s.claim(cred.Uid, x) {
		return errors.New("another sluice of this user is using the helper")
	}
	defer func() {
		x.release(ctx)
		s.mu.Lock()
		delete(s.users, cred.Uid)
		s.mu.Unlock()
	}()
	// The client closes the sockets that it opened before it was exempt, and
	// only then are packets marked.
	if err := x.exempt(); err != nil {
		return err
	}
	if err := json.NewEncoder(c).Encode(reply{}); err != nil {
		return nil
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := dec.Decode(&ready{}); err != nil {
		return fmt.Errorf("waiting for the client: %w", err)
	}
	c.SetReadDeadline(time.Time{})
	if err := x.apply(); err != nil {
		return err
	}
	if err := json.NewEncoder(c).Encode(reply{}); err != nil {
		return nil
	}
	gone := make(chan struct{})
	go func() {
		io.Copy(io.Discard, c)
		close(gone)
	}()
	tick := time.NewTicker(scanEvery)
	defer tick.Stop()
	for {
		select {
		case <-gone:
			return nil
		case <-tick.C:
			if err := x.apply(); err != nil {
				return err // undoes everything
			}
		}
	}
}

// claim makes x the user's only session. The previous one may still be busy
// undoing its work.
func (s *server) claim(uid uint32, x *session) bool {
	for range 50 {
		s.mu.Lock()
		free := s.users[uid] == nil
		if free {
			s.users[uid] = x
		}
		s.mu.Unlock()
		if free {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// session is one user's policy in effect.
type session struct {
	s     *server
	uid   uint32
	self  int // the client's process
	p     *Policy
	slice string

	known   map[int]known   // what is known about each process
	groups  map[string]bool // control groups that were created
	applied string          // the active nftables script
}

type known struct {
	exe    string
	listed bool
}

func (s *server) newSession(cred *unix.Ucred, p *Policy) (*session, error) {
	if !p.Mode.Valid() {
		return nil, fmt.Errorf("unknown mode %q", p.Mode)
	}
	list, err := p.Rules.Normalize()
	if err != nil {
		return nil, err
	}
	p.Rules = list
	return &session{
		s: s, uid: cred.Uid, self: int(cred.Pid), p: p, slice: s.slice(cred.Uid),
		known: map[int]known{}, groups: map[string]bool{},
	}, nil
}

// listed decides whether a program belongs in the group of listed ones.
func (x *session) listed(pid int, exe string) bool {
	if k, ok := x.known[pid]; ok && k.exe == exe {
		return k.listed
	}
	a := proc.Identify(pid, exe)
	match := false
	for _, r := range x.p.Rules {
		if r.Site == "" && rules.MatchApp(r.App, a) {
			if match = !r.Except; r.Except {
				break
			}
		}
	}
	x.known[pid] = known{exe, match}
	return match
}

// safeGroup limits control groups to names that are safe in an nftables script.
// Users can create groups with any name.
var safeGroup = regexp.MustCompile(`^(/[A-Za-z0-9_.@:\\-]+)+$`)

// selfGroup is the control group of sluice itself. It decides about each
// connection on its own, so its traffic must never be marked. It stays there as
// long as it runs, because sockets keep the group they were opened in.
const selfGroup = "sluice.self"

// inside returns the control group of a process, and whether the packet rules
// apply to it.
func (x *session) inside(pid int) (string, bool) {
	g, ok := cgroupOf(pid)
	return g, ok && strings.HasPrefix(g, x.slice+"/") && safeGroup.MatchString(g)
}

func (x *session) group(name string) error {
	if err := os.Mkdir(cgroupFS+name, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	x.groups[name] = true
	return nil
}

// exempt puts sluice in a group of its own.
func (x *session) exempt() error {
	g, ok := cgroupOf(x.self)
	if !ok {
		return errors.New("cannot find the control group of sluice")
	}
	if !strings.HasPrefix(g, x.slice+"/") {
		return nil // the packet rules do not apply to it
	}
	if !safeGroup.MatchString(g) {
		return fmt.Errorf("sluice runs in a control group with an unusual name: %q", g)
	}
	if strings.HasSuffix(g, "/"+selfGroup) {
		x.groups[g] = true
		return nil
	}
	to := strings.TrimSuffix(g, "/"+proc.Cgroup) + "/" + selfGroup
	if err := x.group(to); err != nil {
		return err
	}
	return move(x.self, to)
}

// closeSockets ends this process's connections to other computers, including
// those being made, except for those tied to an interface. It works on the
// sockets themselves, because many parts of the program, and its libraries,
// open some.
func closeSockets() error {
	for i := range 2 {
		if i > 0 {
			// A socket may have been opened but not been connecting yet.
			time.Sleep(50 * time.Millisecond)
		}
		fds, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return err
		}
		for _, e := range fds {
			n, err := strconv.Atoi(e.Name())
			if err != nil {
				continue
			}
			// The number may be reused at any time; a duplicate stays the same.
			fd, err := unix.FcntlInt(uintptr(n), unix.F_DUPFD_CLOEXEC, 0)
			if errors.Is(err, unix.EBADF) {
				continue // closed meanwhile
			} else if err != nil {
				return err
			}
			if remote(fd) {
				err = abort(fd)
			}
			unix.Close(fd)
			if err != nil {
				return fmt.Errorf("closing an earlier connection: %w", err)
			}
		}
	}
	return nil
}

// abort ends a connection without sending what is still queued.
func abort(fd int) error {
	kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil {
		return err
	}
	if kind == unix.SOCK_STREAM {
		none := unix.RawSockaddr{Family: unix.AF_UNSPEC}
		if _, _, errno := unix.Syscall(unix.SYS_CONNECT, uintptr(fd), uintptr(unsafe.Pointer(&none)), unsafe.Sizeof(none)); errno != 0 {
			return errno
		}
	}
	// Wakes up whoever uses it. The error says that it is not connected.
	unix.Shutdown(fd, unix.SHUT_RDWR)
	return nil
}

// remote reports whether fd is a socket that is, or may soon be, connected to
// another computer the way the system routes it.
func remote(fd int) bool {
	local, err := unix.Getsockname(fd)
	if err != nil || loopback(local) {
		return false // also if it is not a socket
	}
	switch local.(type) {
	case *unix.SockaddrInet4, *unix.SockaddrInet6:
	default:
		return false
	}
	if dev, _ := unix.GetsockoptString(fd, unix.SOL_SOCKET, unix.SO_BINDTODEVICE); dev != "" {
		return false
	}
	peer, err := unix.Getpeername(fd)
	if err == nil {
		return !loopback(peer)
	}
	listening, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ACCEPTCONN)
	kind, kerr := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	return err == nil && kerr == nil && listening == 0 && kind == unix.SOCK_STREAM
}

func loopback(a unix.Sockaddr) bool {
	switch a := a.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrFrom4(a.Addr).IsLoopback()
	case *unix.SockaddrInet6:
		return netip.AddrFrom16(a.Addr).Unmap().IsLoopback()
	}
	return false
}

// apply puts every listed program in a group and updates the packet rules.
func (x *session) apply() error {
	if err := x.exempt(); err != nil {
		return err
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	alive := map[int]bool{}
	for _, e := range procs {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := "/proc/" + e.Name()
		st, err := os.Stat(dir)
		if err != nil || st.Sys().(*syscall.Stat_t).Uid != x.uid {
			continue
		}
		exe, err := os.Readlink(dir + "/exe")
		if err != nil {
			continue // a kernel thread, or gone
		}
		alive[pid] = true
		group, ok := x.inside(pid)
		if !ok || pid == x.self {
			continue
		}
		group = strings.TrimSuffix(group, "/"+selfGroup) // started by sluice
		unit, in := strings.CutSuffix(group, "/"+proc.Cgroup)
		want := x.listed(pid, strings.TrimSuffix(exe, " (deleted)"))
		if want == in {
			if in {
				x.groups[group] = true // left behind by an earlier helper
			}
			continue
		}
		to := unit
		if want {
			to = group + "/" + proc.Cgroup
			if err := x.group(to); err != nil {
				log.Printf("cannot group process %d: %v", pid, err)
				continue
			}
		}
		if err := move(pid, to); err != nil && !errors.Is(err, unix.ESRCH) {
			log.Printf("cannot group process %d: %v", pid, err)
		}
	}
	for pid := range x.known {
		if !alive[pid] {
			delete(x.known, pid)
		}
	}
	for g := range x.groups {
		if _, err := os.Stat(cgroupFS + g); err != nil {
			delete(x.groups, g)
		}
	}
	script := x.script()
	if script == x.applied {
		return nil
	}
	if err := x.s.nft(script); err != nil {
		return err
	}
	x.applied = script
	return nil
}

func cgroupOf(pid int) (string, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return "", false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if g, ok := strings.CutPrefix(l, "0::"); ok {
			return g, true
		}
	}
	return "", false
}

func move(pid int, group string) error {
	return os.WriteFile(cgroupFS+group+"/cgroup.procs", []byte(strconv.Itoa(pid)), 0)
}

func (x *session) table() string { return fmt.Sprintf("inet sluice_%d", x.uid) }

// script returns the packet rules for the current groups. Existing connections
// keep their route, because they are bound to an address.
//
// A packet can lack what is needed to tell where it is from. Comparisons then
// fail, also those with "!=", so only what does match ever leads to a mark.
func (x *session) script() string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	mark := "meta mark set meta mark & " + markRest + " | " + markBypass + " accept"
	listed, rest := mark, "accept"
	if x.p.Mode == rules.Include {
		listed, rest = rest, listed
	}
	w("table %s", x.table())
	w("delete table %s", x.table())
	w("table %s {", x.table())
	level, name := groupMatch(x.slice)
	w("chain output {")
	w("type route hook output priority mangle; policy accept;")
	w("meta skuid %d meta mark & %s == 0 socket cgroupv2 level %d %s jump decide", x.uid, markMask, level, name)
	w("}")
	w("chain decide {")
	w("ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/3 } accept")
	w("ip6 daddr { ::/127, fc00::/7, fe80::/10, ff00::/8 } accept")
	for _, p := range x.p.Internal {
		w("%s accept", daddr(p))
	}
	groups := slices.Sorted(maps.Keys(x.groups))
	for _, g := range groups {
		if level, name := groupMatch(g); strings.HasSuffix(g, "/"+selfGroup) {
			w("socket cgroupv2 level %d %s accept", level, name)
		}
	}
	nets := slices.Clone(x.p.Rules)
	slices.SortStableFunc(nets, func(a, b rules.Rule) int {
		p, _ := rules.Network(a.Site)
		q, _ := rules.Network(b.Site)
		return q.Bits() - p.Bits()
	})
	for _, r := range nets {
		if p, ok := rules.Network(r.Site); ok && r.App == "" {
			verdict := listed
			if r.Except {
				verdict = rest
			}
			w("%s %s", daddr(p), verdict)
		}
	}
	for _, g := range groups {
		if level, name := groupMatch(g); !strings.HasSuffix(g, "/"+selfGroup) {
			w("socket cgroupv2 level %d %s %s", level, name, listed)
		}
	}
	if x.p.Mode == rules.Include {
		w("%s", rest)
	}
	w("}")
	// The address was chosen before the packet changed its route.
	w("chain postrouting {")
	w("type nat hook postrouting priority srcnat; policy accept;")
	for _, src := range []string{"ip saddr 100.64.0.0/10", "ip6 saddr fd7a:115c:a1e0::/48"} {
		w("meta skuid %d meta mark & %s == %s oifname != %q %s masquerade", x.uid, markMask, markBypass, x.s.tun, src)
	}
	w("}")
	w("}")
	return b.String()
}

func groupMatch(g string) (level int, name string) {
	return strings.Count(g, "/"), `"` + strings.TrimPrefix(g, "/") + `"`
}

func daddr(p netip.Prefix) string {
	family := "ip"
	if p.Addr().Is6() {
		family = "ip6"
	}
	return family + " daddr " + p.String()
}

// release puts everything back. It does not give up on the packet rules, which
// could send traffic around the exit node, until the service stops.
func (x *session) release(ctx context.Context) {
	undo := func() error {
		return x.s.nft(fmt.Sprintf("table %s\ndelete table %s\n", x.table(), x.table()))
	}
	if x.applied != "" {
		if err := undo(); err != nil {
			log.Printf("the packet rules are still in place, trying again: %v", err)
			defer func() {
				for err != nil {
					select {
					case <-ctx.Done(): // the service cleans up after this
						return
					case <-time.After(time.Second):
					}
					err = undo()
				}
				log.Print("the packet rules are gone now")
			}()
		}
	}
	for g := range x.groups {
		unit := path.Dir(g)
		for range 20 { // processes may be forking
			b, err := os.ReadFile(cgroupFS + g + "/cgroup.procs")
			if err != nil {
				break
			}
			if strings.TrimSpace(string(b)) == strconv.Itoa(x.self) {
				break
			}
			for _, pid := range strings.Fields(string(b)) {
				if n, err := strconv.Atoi(pid); err == nil && n != x.self {
					move(n, unit)
				}
			}
			if os.Remove(cgroupFS+g) == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// cleanup removes packet rules that a killed helper left behind.
func cleanup() {
	out, err := exec.Command("nft", "list", "tables").Output()
	if err != nil {
		return
	}
	for _, l := range strings.Split(string(out), "\n") {
		if name, ok := strings.CutPrefix(l, "table inet sluice_"); ok {
			if uid, err := strconv.ParseUint(strings.TrimSpace(name), 10, 32); err == nil {
				runNFT(fmt.Sprintf("delete table inet sluice_%d\n", uid))
			}
		}
	}
}

const (
	unitPath  = "/etc/systemd/system/sluice-helper.service"
	installed = "/usr/local/libexec/sluice-helper"
)

// Main runs the "sluice helper" command.
func Main(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: sluice helper install | uninstall | status")
	}
	switch args[0] {
	case "status":
		if (&Client{Path: Socket}).Available() {
			fmt.Println("running")
		} else {
			fmt.Println("not running; \"sudo sluice helper install\" sets it up")
		}
		return nil
	case "serve", "cleanup", "install", "uninstall":
		if os.Geteuid() != 0 {
			return errors.New("this needs root; use sudo")
		}
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
	switch args[0] {
	case "cleanup":
		cleanup()
		return nil
	case "install":
		return install()
	case "uninstall":
		systemctl("disable", "--now", filepath.Base(unitPath))
		cleanup()
		err := errors.Join(remove(unitPath), remove(installed))
		systemctl("daemon-reload")
		return err
	}
	if _, err := os.Stat(cgroupFS + "/cgroup.controllers"); err != nil {
		return errors.New("needs control groups version 2")
	}
	if _, err := exec.LookPath("nft"); err != nil {
		return errors.New("needs the nft command (package nftables)")
	}
	cleanup()
	if err := os.MkdirAll(filepath.Dir(Socket), 0o755); err != nil {
		return err
	}
	remove(Socket)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: Socket, Net: "unix"})
	if err != nil {
		return err
	}
	// Every user may connect: the helper only touches their own programs, which
	// could go around the exit node anyway.
	if err := os.Chmod(Socket, 0o666); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	return newServer().serve(ctx, ln)
}

func remove(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return nil
}

// install sets up the system service. A program that others can change must not
// run as root, so it gets a copy unless it came from a package.
func install() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	if filepath.Dir(self) != "/usr/bin" {
		if err := copyFile(self, installed); err != nil {
			return err
		}
		self = installed
	}
	if err := os.WriteFile(unitPath, []byte(unit(self)), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	if err := systemctl("enable", filepath.Base(unitPath)); err != nil {
		return err
	}
	return systemctl("restart", filepath.Base(unitPath))
}

func copyFile(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(to), ".sluice-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = io.Copy(tmp, in); err == nil {
		err = tmp.Chmod(0o755)
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), to)
}

func unit(exe string) string {
	return `[Unit]
Description=Helper of sluice for apps that ignore the proxy settings
After=network.target

[Service]
ExecStart=` + exe + ` helper serve
ExecStopPost=` + exe + ` helper cleanup
Restart=on-failure
RuntimeDirectory=sluice
CapabilityBoundingSet=CAP_NET_ADMIN CAP_SYS_PTRACE CAP_DAC_OVERRIDE
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/sys/fs/cgroup
ProtectHome=read-only
PrivateTmp=yes
ProtectKernelModules=yes
ProtectClock=yes
RestrictAddressFamilies=AF_UNIX AF_NETLINK
RestrictNamespaces=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native

[Install]
WantedBy=multi-user.target
`
}
