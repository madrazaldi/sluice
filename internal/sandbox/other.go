//go:build !linux

package sandbox

import (
	"context"
	"errors"
)

// Supported reports whether sandboxes exist on this system. On macOS, capturing
// another program's traffic takes a NetworkExtension, which requires an Apple
// Developer account, an entitlement and a signed system extension.
const Supported = false

var errUnsupported = errors.New("sandboxes are only available on Linux")

func Serve(context.Context, string, func(Program) Network, func(string, ...any)) error {
	return errUnsupported
}
func Run(string, []string, bool) (int, error) { return 1, errUnsupported }
func Init([]string) error                     { return errUnsupported }
