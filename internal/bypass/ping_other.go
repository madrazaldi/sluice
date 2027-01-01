//go:build !linux

package bypass

import (
	"context"
	"errors"
	"net/netip"
)

var errNoPing = errors.New("only available on Linux")

func (d *Dialer) Ping(context.Context, netip.Addr, bool, uint16, []byte) error { return errNoPing }

func (d *Dialer) PingAddr(context.Context, netip.Addr, bool, uint16, uint16, []byte) error {
	return errNoPing
}
