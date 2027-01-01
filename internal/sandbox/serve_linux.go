package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// DialFunc connects to an address on a program's behalf. It must refuse
// addresses that programs in a sandbox should not reach.
type DialFunc func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)

const (
	nicID       = 1
	dialTimeout = 20 * time.Second
	udpIdle     = 2 * time.Minute
)

// Serve accepts sandboxes on the unix socket path until ctx is done.
func Serve(ctx context.Context, path string, dial DialFunc, logf func(string, ...any)) error {
	os.Remove(path)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer ln.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() { ln.Close() })()
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			defer context.AfterFunc(ctx, func() { c.Close() })()
			if err := serve(c, dial); err != nil {
				logf("sandbox: %v", err)
			}
		}()
	}
}

func serve(c *net.UnixConn, dial DialFunc) error {
	tun, err := receiveFD(c)
	if errors.Is(err, io.EOF) {
		return nil // setup failed on the other side, which reports it
	}
	if err != nil {
		return err
	}
	defer unix.Close(tun)
	st, err := newStack(tun, dial)
	if err != nil {
		return err
	}
	defer st.Close()
	if _, err := c.Write([]byte{1}); err != nil {
		return err
	}
	io.Copy(io.Discard, c) // until the last process of the sandbox exits
	return nil
}

func receiveFD(c *net.UnixConn) (int, error) {
	b, oob := make([]byte, 1), make([]byte, unix.CmsgSpace(4))
	n, oobn, _, _, err := c.ReadMsgUnix(b, oob)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, io.EOF
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return 0, err
	}
	for _, m := range msgs {
		if fds, err := unix.ParseUnixRights(&m); err == nil && len(fds) == 1 {
			unix.CloseOnExec(fds[0])
			return fds[0], nil
		}
	}
	return 0, errors.New("no descriptor received")
}

func tcpipErr(what string, err tcpip.Error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %s", what, err)
}

// netstack terminates all TCP and UDP flows arriving on a TUN device.
type netstack struct {
	*stack.Stack
	cancel context.CancelFunc
}

func (n *netstack) Close() {
	n.cancel()
	n.RemoveNIC(nicID)
	n.Stack.Close()
}

func newStack(tun int, dial DialFunc) (*netstack, error) {
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	sack := tcpip.TCPSACKEnabled(true)
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)
	ctx, cancel := context.WithCancel(context.Background())
	tf := tcp.NewForwarder(s, 0, 1024, func(r *tcp.ForwarderRequest) { forwardTCP(ctx, r, dial) })
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tf.HandlePacket)
	uf := udp.NewForwarder(s, func(r *udp.ForwarderRequest) bool { return forwardUDP(ctx, r, dial) })
	s.SetTransportProtocolHandler(udp.ProtocolNumber, uf.HandlePacket)
	ep, err := fdbased.New(&fdbased.Options{FDs: []int{tun}, MTU: tunMTU})
	if err != nil {
		cancel()
		return nil, err
	}
	// Packets flow from here on, so the handlers must be in place.
	if err := tcpipErr("network interface", s.CreateNIC(nicID, ep)); err != nil {
		cancel()
		return nil, err
	}
	// Accept packets for, and answer from, any address.
	s.SetPromiscuousMode(nicID, true)
	s.SetSpoofing(nicID, true)
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})
	return &netstack{s, cancel}, nil
}

func destination(id stack.TransportEndpointID) netip.AddrPort {
	ip, _ := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	return netip.AddrPortFrom(ip, id.LocalPort)
}

// forwardTCP connects upstream first, so that the program sees a refused
// connection, rather than an accepted one that dies, if that fails.
func forwardTCP(ctx context.Context, r *tcp.ForwarderRequest, dial DialFunc) {
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	up, err := dial(dctx, "tcp", destination(r.ID()))
	cancel()
	if err != nil {
		r.Complete(true)
		return
	}
	defer up.Close()
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	if terr != nil {
		r.Complete(true)
		return
	}
	r.Complete(false)
	ep.SocketOptions().SetKeepAlive(true)
	c := gonet.NewTCPConn(&wq, ep)
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close(); up.Close() })()
	var wg sync.WaitGroup
	wg.Go(func() { halfCopy(up, c) })
	wg.Go(func() { halfCopy(c, up) })
	wg.Wait()
}

func halfCopy(dst, src net.Conn) {
	_, err := io.Copy(dst, src)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
		cw.CloseWrite()
		return
	}
	dst.Close()
	src.Close()
}

func forwardUDP(ctx context.Context, r *udp.ForwarderRequest, dial DialFunc) bool {
	var wq waiter.Queue
	ep, terr := r.CreateEndpoint(&wq)
	if terr != nil {
		return false
	}
	c := gonet.NewUDPConn(&wq, ep)
	dst := destination(r.ID())
	go func() {
		defer c.Close()
		dctx, cancel := context.WithTimeout(ctx, dialTimeout)
		defer cancel()
		up, err := dial(dctx, "udp", dst)
		if err != nil {
			return
		}
		defer up.Close()
		defer context.AfterFunc(ctx, func() { c.Close(); up.Close() })()
		var wg sync.WaitGroup
		wg.Go(func() { datagrams(up, c) })
		wg.Go(func() { datagrams(c, up) })
		wg.Wait()
	}()
	return true
}

// datagrams copies until the flow has been idle in both directions.
func datagrams(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	b := make([]byte, 64<<10)
	for {
		src.SetReadDeadline(time.Now().Add(udpIdle))
		n, err := src.Read(b)
		if err != nil {
			return
		}
		dst.SetReadDeadline(time.Now().Add(udpIdle))
		if _, err := dst.Write(b[:n]); err != nil {
			return
		}
	}
}
