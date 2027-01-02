package sandbox

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

// pinger answers a program's echo requests once the real host has.
type pinger struct {
	ctx  context.Context
	tun  int
	ping func(ctx context.Context, ip netip.Addr, v6 bool, id, seq uint16, data []byte) error
	busy chan struct{}

	mu     sync.Mutex
	closed bool
}

// close makes sure that tun is not used any more.
func (p *pinger) close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

// handle consumes echo requests, which the network stack would otherwise answer
// itself, for any address.
func (p *pinger) handle(_ stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
	icmp := pkt.TransportHeader().Slice()
	v6 := pkt.NetworkProtocolNumber == header.IPv6ProtocolNumber
	if len(icmp) < header.ICMPv4MinimumSize {
		return false
	}
	if t := icmp[0]; (!v6 && t != byte(header.ICMPv4Echo)) || (v6 && t != byte(header.ICMPv6EchoRequest)) {
		return false
	}
	h := header.ICMPv4(icmp) // the same layout in both versions
	id, seq := h.Ident(), h.Sequence()
	data := pkt.Data().AsRange().ToSlice()
	if v6 && len(icmp) > header.ICMPv6EchoMinimumSize {
		data = append(append([]byte{}, icmp[header.ICMPv6EchoMinimumSize:]...), data...)
	}
	src, dst := pkt.Network().SourceAddress(), pkt.Network().DestinationAddress()
	select {
	case p.busy <- struct{}{}:
	default:
		return true // like a lost packet
	}
	go func() {
		defer func() { <-p.busy }()
		ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
		defer cancel()
		ip, _ := netip.AddrFromSlice(dst.AsSlice())
		if p.ping != nil && p.ping(ctx, ip, v6, id, seq, data) == nil && ctx.Err() == nil {
			p.mu.Lock()
			defer p.mu.Unlock()
			if !p.closed {
				unix.Write(p.tun, echoReply(v6, dst, src, id, seq, data))
			}
		}
	}()
	return true
}

// echoReply returns an IP packet.
func echoReply(v6 bool, src, dst tcpip.Address, id, seq uint16, data []byte) []byte {
	const size = header.ICMPv4MinimumSize
	if v6 {
		b := make([]byte, header.IPv6MinimumSize+size+len(data))
		header.IPv6(b).Encode(&header.IPv6Fields{
			PayloadLength: uint16(size + len(data)), TransportProtocol: header.ICMPv6ProtocolNumber,
			HopLimit: 64, SrcAddr: src, DstAddr: dst,
		})
		h := header.ICMPv6(b[header.IPv6MinimumSize:])
		h.SetType(header.ICMPv6EchoReply)
		h.SetIdent(id)
		h.SetSequence(seq)
		copy(h[size:], data)
		h.SetChecksum(header.ICMPv6Checksum(header.ICMPv6ChecksumParams{Header: h, Src: src, Dst: dst}))
		return b
	}
	b := make([]byte, header.IPv4MinimumSize+size+len(data))
	ip := header.IPv4(b)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(b)), TTL: 64, Protocol: uint8(header.ICMPv4ProtocolNumber), SrcAddr: src, DstAddr: dst,
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	h := header.ICMPv4(b[header.IPv4MinimumSize:])
	h.SetType(header.ICMPv4EchoReply)
	h.SetIdent(id)
	h.SetSequence(seq)
	copy(h[size:], data)
	h.SetChecksum(^checksum.Checksum(h, 0))
	return b
}
