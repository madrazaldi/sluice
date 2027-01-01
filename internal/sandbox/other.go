//go:build !linux

package sandbox

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

// Supported reports whether sandboxes exist on this system. On macOS, capturing
// another program's traffic takes a NetworkExtension, which requires an Apple
// Developer account, an entitlement and a signed system extension.
const Supported = false

var errUnsupported = errors.New("sandboxes are only available on Linux")

type DialFunc func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)

func Serve(context.Context, string, DialFunc, func(string, ...any)) error { return errUnsupported }
func Run(string, []string) (int, error)                                   { return 1, errUnsupported }
func Init([]string) error                                                 { return errUnsupported }
