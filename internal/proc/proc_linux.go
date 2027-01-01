package proc

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/madrazaldi/sluice/internal/rules"
	"golang.org/x/sys/unix"
)

// parseSockets reads the rows of /proc/net/tcp{,6}.
func parseSockets(b []byte) []socket {
	var out []socket
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[9] == "0" {
			continue
		}
		l, ok1 := parseAddr(f[1])
		r, ok2 := parseAddr(f[2])
		uid, err := strconv.ParseUint(f[7], 10, 32)
		if ok1 && ok2 && err == nil {
			out = append(out, socket{local: l, remote: r, uid: uint32(uid), inode: f[9]})
		}
	}
	return out
}

// parseAddr parses "0100007F:4D80": the port, and the address in words of the
// machine's byte order.
func parseAddr(s string) (netip.AddrPort, bool) {
	a, p, _ := strings.Cut(s, ":")
	port, err := strconv.ParseUint(p, 16, 16)
	b, herr := hex.DecodeString(a)
	if err != nil || herr != nil || len(b)%4 != 0 {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(b); i += 4 {
		binary.NativeEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:]))
	}
	ip, ok := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(ip.Unmap(), uint16(port)), ok
}

func sockets() []socket {
	var out []socket
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		if b, err := os.ReadFile(f); err == nil {
			out = append(out, parseSockets(b)...)
		}
	}
	return out
}

// diag asks the kernel for one socket, which takes microseconds however many
// there are. ok is false if it cannot be asked.
func diag(local, remote netip.AddrPort) (inode uint32, ok bool) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return 0, false
	}
	defer unix.Close(fd)
	unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 1})
	// struct nlmsghdr and struct inet_diag_req_v2.
	const size = unix.SizeofNlMsghdr + 56
	ne, be := binary.NativeEndian, binary.BigEndian
	b := make([]byte, size)
	ne.PutUint32(b[0:], size)
	ne.PutUint16(b[4:], unix.SOCK_DIAG_BY_FAMILY)
	ne.PutUint16(b[6:], unix.NLM_F_REQUEST)
	req := b[unix.SizeofNlMsghdr:]
	req[0] = unix.AF_INET6
	if local.Addr().Is4() {
		req[0] = unix.AF_INET
	}
	req[1] = unix.IPPROTO_TCP
	ne.PutUint32(req[4:], ^uint32(0)) // all states
	id := req[8:]
	be.PutUint16(id[0:], local.Port())
	be.PutUint16(id[2:], remote.Port())
	copy(id[4:20], local.Addr().AsSlice())
	copy(id[20:36], remote.Addr().AsSlice())
	ne.PutUint64(id[40:], ^uint64(0)) // no cookie
	if err := unix.Sendto(fd, b, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return 0, false
	}
	resp := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, resp, 0)
	// struct inet_diag_msg ends with the inode.
	const msg = unix.SizeofNlMsghdr + 72
	if err != nil || n < unix.SizeofNlMsghdr+4 {
		return 0, false
	}
	if ne.Uint16(resp[4:]) != unix.SOCK_DIAG_BY_FAMILY {
		// An error. Without such a socket there is nobody to identify.
		return 0, unix.Errno(-int32(ne.Uint32(resp[unix.SizeofNlMsghdr:]))) == unix.ENOENT
	}
	if n < msg {
		return 0, false
	}
	return ne.Uint32(resp[msg-4:]), true
}

// owners calls fn with the executable of each process holding one of the
// socket inodes, until fn returns false. Other users' processes are skipped:
// their descriptors are unreadable.
func owners(inodes map[string]bool, fn func(proc, exe string) bool) {
	procs, _ := filepath.Glob("/proc/[0-9]*")
	scan(procs, inodes, fn)
}

func scan(procs []string, inodes map[string]bool, fn func(proc, exe string) bool) {
	for _, p := range procs {
		fds, err := os.ReadDir(p + "/fd")
		if err != nil {
			continue
		}
		for _, fd := range fds {
			l, err := os.Readlink(p + "/fd/" + fd.Name())
			if err != nil || !strings.HasPrefix(l, "socket:[") || !inodes[strings.TrimSuffix(l[len("socket:["):], "]")] {
				continue
			}
			exe, err := os.Readlink(p + "/exe")
			if err != nil {
				break
			}
			// The binary was replaced by an update while running.
			if !fn(p, strings.TrimSuffix(exe, " (deleted)")) {
				return
			}
			break
		}
	}
}

func lookup(client, server netip.AddrPort) (app rules.App) {
	inodes := map[string]bool{}
	if n, ok := diag(client, server); ok {
		if n == 0 {
			return app
		}
		inodes[strconv.Itoa(int(n))] = true
	} else {
		for _, s := range sockets() {
			if s.local == client && s.remote == server {
				inodes[s.inode] = true
			}
		}
	}
	if len(inodes) == 0 {
		return app
	}
	found := func(proc, exe string) bool {
		app = identify(proc, exe)
		recent.add(proc)
		return false
	}
	// Scanning every process takes tens of milliseconds, but a few programs make
	// most connections.
	if scan(recent.list(), inodes, found); len(app.Paths) == 0 {
		owners(inodes, found)
	}
	return app
}

// Cgroup is the name of the control groups that the helper creates, inside that
// of the unit, for processes matching an app rule.
const Cgroup = "sluice.listed"

// Identify returns the program that a process runs. exe is the path of its
// executable. It reads nothing that the process controls, so that root can use
// it: Flatpak apps are recognized by their unit alone.
func Identify(pid int, exe string) rules.App {
	return byPath("/proc/"+strconv.Itoa(pid), strings.TrimSuffix(exe, " (deleted)"))
}

// runtimes are programs that run many different apps.
var runtimes = regexp.MustCompile(`^(electron\d*|java|node|nodejs|python[\d.]*|gjs(-console)?|mono|wine(64)?(-preloader)?)$`)

// identify adds the app that a process belongs to, as far as the desktop or the
// package format tells.
func identify(proc, exe string) rules.App {
	if b, err := os.ReadFile(proc + "/root/.flatpak-info"); err == nil {
		if id := flatpakID(string(b)); id != "" {
			return rules.App{Paths: []string{exe, id}, Name: id}
		}
	}
	return byPath(proc, exe)
}

func byPath(proc, exe string) rules.App {
	a := rules.App{Paths: []string{exe}}
	switch {
	case strings.HasPrefix(exe, "/snap/"): // the path contains the revision
		name, _, _ := strings.Cut(exe[len("/snap/"):], "/")
		a.Name = "/snap/bin/" + name
		a.Paths = append(a.Paths, a.Name)
		return a
	case strings.HasPrefix(exe, "/tmp/.mount_"): // an AppImage; changes on every launch
		a.Name = path.Base(exe)
	}
	// Like macOS, count programs that an app started as part of it.
	if b, err := os.ReadFile(proc + "/cgroup"); err == nil {
		if id := unitApp(strings.TrimSpace(string(b))); id != "" {
			a.Paths = append(a.Paths, id)
			if runtimes.MatchString(path.Base(exe)) {
				a.Name = id
			}
		}
	}
	return a
}

func flatpakID(info string) string {
	_, app, _ := strings.Cut(info, "[Application]\n")
	app, _, _ = strings.Cut(app, "\n[")
	for _, l := range strings.Split(app, "\n") {
		if v, ok := strings.CutPrefix(l, "name="); ok {
			return v
		}
	}
	return ""
}

// unitApp returns the desktop entry that a process was started from. Desktops
// name its systemd unit app[-LAUNCHER]-ID-RANDOM.scope or
// app[-LAUNCHER]-ID[@RANDOM].service, in which ID has no bare "-".
func unitApp(cgroup string) string {
	unit := path.Base(strings.TrimSuffix(cgroup, "/"+Cgroup))
	name, service := strings.CutSuffix(unit, ".service")
	if !service {
		var scope bool
		if name, scope = strings.CutSuffix(unit, ".scope"); !scope {
			return ""
		}
	}
	name, _, _ = strings.Cut(name, "@")
	parts := strings.Split(name, "-")
	if !service {
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 || parts[0] != "app" {
		return ""
	}
	return unescape(parts[len(parts)-1])
}

// unescape undoes systemd's escaping, like "\x2d" for "-".
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if strings.HasPrefix(s[i:], `\x`) && i+4 <= len(s) {
			if c, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(c))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// recentProcs remembers the last processes found, newest first.
type recentProcs struct {
	mu    sync.Mutex
	procs []string
}

var recent recentProcs

func (r *recentProcs) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.procs)
}

func (r *recentProcs) add(p string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.procs = slices.DeleteFunc(r.procs, func(x string) bool { return x == p })
	r.procs = append([]string{p}, r.procs[:min(len(r.procs), 7)]...)
}

func networked(match func(socket) bool) (out []rules.App) {
	uid := uint32(os.Getuid())
	inodes := map[string]bool{}
	for _, s := range sockets() {
		if s.uid == uid && match(s) {
			inodes[s.inode] = true
		}
	}
	owners(inodes, func(proc, exe string) bool {
		out = append(out, identify(proc, exe))
		return true
	})
	return out
}
