package bypass

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
	"golang.org/x/sys/unix"
)

// Ping sends an echo request around the exit node, or the system's way, and
// waits for the answer.
func (d *Dialer) Ping(ctx context.Context, ip netip.Addr, direct bool, seq uint16, data []byte) error {
	ip = ip.Unmap()
	family, proto, kind := unix.AF_INET, unix.IPPROTO_ICMP, byte(8)
	var to unix.Sockaddr = &unix.SockaddrInet4{Addr: as4(ip)}
	if ip.Is6() {
		family, proto, kind = unix.AF_INET6, unix.IPPROTO_ICMPV6, 128
		to = &unix.SockaddrInet6{Addr: ip.As16()}
	}
	// Linux lets ordinary programs use this kind of socket.
	fd, err := unix.Socket(family, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if direct {
		l, err := d.link()
		if err != nil {
			return err
		}
		if err := bindSocket(fd, "ip", l); err != nil {
			return fmt.Errorf("using %s directly: %w", l.name, err)
		}
	}
	wait := 4 * time.Second
	if t, ok := ctx.Deadline(); ok {
		wait = max(min(wait, time.Until(t)), time.Millisecond)
	}
	tv := unix.NsecToTimeval(wait.Nanoseconds())
	unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	msg := append([]byte{kind, 0, 0, 0, 0, 0}, binary.BigEndian.AppendUint16(nil, seq)...)
	msg = append(msg, data...)
	if kind == 8 {
		binary.BigEndian.PutUint16(msg[2:], checksum(msg))
	}
	if err := unix.Sendto(fd, msg, 0, to); err != nil {
		return err
	}
	b := make([]byte, 64<<10)
	for {
		n, from, err := unix.Recvfrom(fd, b, 0) // only answers to this socket arrive
		if err != nil {
			return err
		}
		if sender(from) == ip.WithZone("") && n >= 8 && (b[0] == 0 || b[0] == 129) && binary.BigEndian.Uint16(b[6:]) == seq {
			return nil
		}
	}
}

// PingAddr is Ping for programs started with "sluice run", which cannot reach
// this computer or the tailnet.
func (d *Dialer) PingAddr(ctx context.Context, ip netip.Addr, _ bool, _, seq uint16, data []byte) error {
	if ip = ip.Unmap(); !rules.IsPublic(ip) && !ip.IsPrivate() {
		return errors.New("not reachable from here")
	}
	return d.Ping(ctx, ip, true, seq, data)
}

func sender(a unix.Sockaddr) netip.Addr {
	switch a := a.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrFrom4(a.Addr)
	case *unix.SockaddrInet6:
		return netip.AddrFrom16(a.Addr)
	}
	return netip.Addr{}
}

func as4(ip netip.Addr) (a [4]byte) {
	if ip.Is4() {
		a = ip.As4()
	}
	return a
}

func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i < len(b); i += 2 {
		v := uint32(b[i]) << 8
		if i+1 < len(b) {
			v |= uint32(b[i+1])
		}
		sum += v
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}
