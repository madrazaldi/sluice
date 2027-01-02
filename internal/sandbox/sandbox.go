// Package sandbox runs programs whose entire network access goes around the exit
// node, including programs that ignore proxy settings and UDP traffic.
//
// On Linux the program runs in its own network namespace, created without
// privileges through a user namespace. The only way out is a TUN device whose
// other end is a userspace network stack in the main sluice process, which
// forwards every flow. If sluice exits, the program is offline.
//
// Other systems have no unprivileged equivalent; see [Supported].
package sandbox

import (
	"context"
	"net"
	"net/netip"
)

// InitArg, as the first argument, makes the sluice binary act as the process
// that sets up a sandbox from the inside. See [Init].
const InitArg = "__sandbox-init"

// SocketName is the unix socket, in the config directory, on which the main
// process accepts TUN devices.
const SocketName = "sandbox.sock"

// Program is what runs in a sandbox.
type Program struct {
	Path string `json:"path"`
	// FollowRules applies the user's rules, instead of sending everything around
	// the exit node.
	FollowRules bool `json:"follow_rules,omitempty"`
}

// DialFunc connects to an address on a program's behalf. It must refuse
// addresses that programs in a sandbox should not reach.
type DialFunc func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)

// Network is how a sandbox reaches the world.
type Network struct {
	Dial DialFunc
	// Ping returns nil once ip has answered an echo request.
	Ping func(ctx context.Context, ip netip.Addr, v6 bool, id, seq uint16, data []byte) error
}
