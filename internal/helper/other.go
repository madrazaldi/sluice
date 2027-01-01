//go:build !linux

package helper

import "errors"

// Supported reports whether the helper exists on this system.
const Supported = false

var errUnsupported = errors.New("the helper only exists on Linux")

// Main runs the "sluice helper" command.
func Main([]string) error { return errUnsupported }

func closeSockets() error { return nil }
