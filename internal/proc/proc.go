// Package proc finds the program behind a local TCP connection, without
// special privileges, for connections made by the current user.
package proc

import (
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Lookup identifies the program that owns the client end of a loopback
// connection from client to server. The result has no paths if the program
// cannot be identified.
func Lookup(client, server netip.AddrPort) rules.App { return lookup(client, server) }

// socket is a TCP socket and what is needed to find its owner.
type socket struct {
	local, remote netip.AddrPort
	uid           uint32
	inode         string // Linux
	pids          []int  // macOS: last and effective owner
}

// Running lists programs of the current user that have TCP sockets open, as
// suggestions for app rules. macOS apps are listed by bundle.
func Running() []string {
	seen := map[string]bool{}
	for _, a := range networked(func(socket) bool { return true }) {
		p := a.Title()
		if b := rules.Bundle(p); b != "" {
			p = b
		}
		if p != "" {
			seen[p] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b string) int {
		return strings.Compare(strings.ToLower(path.Base(a)), strings.ToLower(path.Base(b)))
	})
	return out
}

// Online lists programs of the current user that are connected to the internet
// by themselves, rather than through a proxy on this computer.
func Online() []rules.App {
	return networked(func(s socket) bool { return s.remote.Port() != 0 && rules.IsPublic(s.remote.Addr()) })
}
