// Package proc finds the program behind a local TCP connection, without
// special privileges, for connections made by the current user.
package proc

import (
	"path"
	"slices"
	"strings"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Lookup identifies the program that owns the client end of a loopback
// connection from clientPort to serverPort. The result has no paths if the
// program cannot be identified.
func Lookup(clientPort, serverPort uint16) rules.App {
	return lookup(clientPort, serverPort)
}

// Running lists programs of the current user that have TCP sockets open, as
// suggestions for app rules. macOS apps are listed by bundle.
func Running() []string {
	seen := map[string]bool{}
	for _, p := range networked() {
		if b := rules.Bundle(p); b != "" {
			p = b
		}
		// AppImages run from a mount point that changes on every launch.
		if strings.HasPrefix(p, "/tmp/.mount_") {
			p = path.Base(p)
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
