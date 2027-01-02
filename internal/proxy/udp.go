package proxy

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

const (
	udpIdle = 2 * time.Minute
	// maxFlows limits how many destinations one client can talk to at a time.
	maxFlows = 512
)

// serveUDP handles SOCKS5's UDP ASSOCIATE: datagrams that the client sends to a
// port opened for it are routed one destination at a time, until the client
// closes the TCP connection c.
func (s *Server) serveUDP(c *peekedConn, app func() rules.App, forced bool) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: s.addr.IP})
	if err != nil {
		c.Write([]byte{5, socksFailure, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer pc.Close()
	bound := pc.LocalAddr().(*net.UDPAddr).AddrPort()
	if _, err := c.Write(append([]byte{5, socksOK, 0}, socksAddr(bound)...)); err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		io.Copy(io.Discard, c)
		pc.Close()
	}()

	type flow struct{ out chan []byte }
	var mu sync.Mutex
	flows := map[string]*flow{}
	var client netip.AddrPort
	buf := make([]byte, 64<<10)
	for {
		n, from, err := pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		// The first datagram shows which port the client uses. Others are not
		// from it.
		if !client.IsValid() {
			client = from
		}
		host, port, data, ok := parseSocksDatagram(buf[:n])
		if from != client || !ok {
			continue
		}
		data = append([]byte{}, data...)
		key := net.JoinHostPort(host, port)
		mu.Lock()
		f := flows[key]
		if f == nil {
			if len(flows) >= maxFlows {
				mu.Unlock()
				continue
			}
			f = &flow{make(chan []byte, 32)}
			flows[key] = f
			go func() {
				s.udpFlow(ctx, pc, client, host, port, app, forced, f.out)
				mu.Lock()
				delete(flows, key)
				mu.Unlock()
			}()
		}
		mu.Unlock()
		select {
		case f.out <- data:
		default: // like any congested network
		}
	}
}

// udpFlow exchanges datagrams with one destination until it has been idle.
func (s *Server) udpFlow(ctx context.Context, pc *net.UDPConn, client netip.AddrPort, host, port string, app func() rules.App, forced bool, out <-chan []byte) {
	ctx, d, done := s.trackRequest(ctx, host, app, forced)
	defer done()
	rec := s.History.Add("udp", host, port, d, app)
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	up, err := s.dialer(d.Bypass)(dctx, "udp", net.JoinHostPort(host, port))
	cancel()
	defer func() { rec.Close(err) }()
	if err != nil {
		return
	}
	defer up.Close()
	defer context.AfterFunc(ctx, func() { up.Close() })()
	remote := up.RemoteAddr().(*net.UDPAddr).AddrPort()
	received := make(chan struct{}, 1)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		header := append([]byte{0, 0, 0}, socksAddr(netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port()))...)
		buf := make([]byte, 64<<10)
		copy(buf, header)
		for {
			n, err := up.Read(buf[len(header):])
			if err != nil {
				return
			}
			rec.Received(n)
			pc.WriteToUDPAddrPort(buf[:len(header)+n], client)
			select {
			case received <- struct{}{}:
			default:
			}
		}
	}()
	idle := time.NewTimer(udpIdle)
	defer idle.Stop()
	for {
		select {
		case b := <-out:
			if ctx.Err() != nil { // the rules changed; up closes a little later
				return
			}
			if _, err := up.Write(b); err == nil {
				rec.Sent(len(b))
			}
		case <-received:
		case <-gone:
			return
		case <-idle.C:
			return
		}
		idle.Reset(udpIdle)
	}
}

// socksAddr encodes an address as type, address and port.
func socksAddr(a netip.AddrPort) []byte {
	t := byte(4)
	if a.Addr().Is4() {
		t = 1
	}
	return binary.BigEndian.AppendUint16(append([]byte{t}, a.Addr().AsSlice()...), a.Port())
}

// parseSocksDatagram splits a datagram from a client. Fragments are not
// supported, which RFC 1928 allows.
func parseSocksDatagram(b []byte) (host, port string, data []byte, ok bool) {
	if len(b) < 5 || b[2] != 0 {
		return "", "", nil, false
	}
	kind, size := b[3], 0
	b = b[4:]
	switch kind {
	case 1:
		size = 4
	case 4:
		size = 16
	case 3:
		size, b = int(b[0]), b[1:]
	}
	if size == 0 || len(b) < size+2 {
		return "", "", nil, false
	}
	host = string(b[:size])
	if kind != 3 {
		host = net.IP(b[:size]).String()
	}
	return host, strconv.Itoa(int(binary.BigEndian.Uint16(b[size:]))), b[size+2:], true
}
