package proc

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/madrazaldi/sluice/internal/rules"
)

// socket is a row of /proc/net/tcp{,6}.
type socket struct {
	local, remote uint16
	uid           int
	inode         string
}

func parseSockets(b []byte) []socket {
	var out []socket
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[9] == "0" {
			continue
		}
		l, ok1 := hexPort(f[1])
		r, ok2 := hexPort(f[2])
		uid, err := strconv.Atoi(f[7])
		if ok1 && ok2 && err == nil {
			out = append(out, socket{l, r, uid, f[9]})
		}
	}
	return out
}

func hexPort(addr string) (uint16, bool) {
	_, p, _ := strings.Cut(addr, ":")
	n, err := strconv.ParseUint(p, 16, 16)
	return uint16(n), err == nil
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

func lookup(client, server uint16) (app rules.App) {
	for _, s := range sockets() {
		if s.local != client || s.remote != server {
			continue
		}
		inodes := map[string]bool{s.inode: true}
		found := func(proc, exe string) bool {
			app.Paths = append(app.Paths, exe)
			recent.add(proc)
			return false
		}
		// Scanning every process takes tens of milliseconds, but a few
		// programs make most connections.
		if scan(recent.list(), inodes, found); len(app.Paths) == 0 {
			owners(inodes, found)
		}
		return app
	}
	return app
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

func networked() (out []string) {
	uid := os.Getuid()
	inodes := map[string]bool{}
	for _, s := range sockets() {
		if s.uid == uid {
			inodes[s.inode] = true
		}
	}
	owners(inodes, func(_, exe string) bool {
		out = append(out, exe)
		return true
	})
	return out
}
