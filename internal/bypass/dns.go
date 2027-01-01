package bypass

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type dialFunc func(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error)

// resolver is a small stub resolver that talks only through dial. The standard
// library's resolver always asks the servers the system is configured with.
type resolver struct {
	dial dialFunc

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	ips     []netip.Addr
	expires time.Time
}

const maxCache = 2048

func (r *resolver) flush() {
	r.mu.Lock()
	r.cache = nil
	r.mu.Unlock()
}

// lookup asks servers for the addresses of host and returns them, IPv4 first.
func (r *resolver) lookup(ctx context.Context, host string, servers []netip.AddrPort) ([]netip.Addr, error) {
	r.mu.Lock()
	c, ok := r.cache[host]
	r.mu.Unlock()
	if ok && time.Now().Before(c.expires) {
		return c.ips, nil
	}

	type result struct {
		ips []netip.Addr
		ttl time.Duration
		err error
	}
	var res [2]result
	var wg sync.WaitGroup
	for i, t := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		wg.Go(func() { res[i].ips, res[i].ttl, res[i].err = r.query(ctx, host, t, servers) })
	}
	wg.Wait()
	ips := append(append([]netip.Addr{}, res[0].ips...), res[1].ips...)
	if len(ips) == 0 {
		if err := errors.Join(res[0].err, res[1].err); err != nil {
			return nil, fmt.Errorf("resolving %s: %w", host, err)
		}
		return nil, fmt.Errorf("resolving %s: no addresses", host)
	}
	// A failed half is not cached for long, so that it is retried soon.
	ttl := 5 * time.Minute
	for _, x := range res {
		if x.err != nil {
			ttl = min(ttl, 5*time.Second)
		} else if len(x.ips) > 0 {
			ttl = min(ttl, x.ttl)
		}
	}
	r.mu.Lock()
	if r.cache == nil || len(r.cache) >= maxCache {
		r.cache = map[string]cached{}
	}
	r.cache[host] = cached{ips, time.Now().Add(max(ttl, 5*time.Second))}
	r.mu.Unlock()
	return ips, nil
}

func (r *resolver) query(ctx context.Context, host string, t dnsmessage.Type, servers []netip.AddrPort) ([]netip.Addr, time.Duration, error) {
	name, err := dnsmessage.NewName(host + ".")
	if err != nil {
		return nil, 0, err
	}
	id := uint16(rand.Uint32())
	q := dnsmessage.Question{Name: name, Type: t, Class: dnsmessage.ClassINET}
	msg, err := (&dnsmessage.Message{
		Header:    dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{q},
	}).Pack()
	if err != nil {
		return nil, 0, err
	}
	var lastErr error
	for i := range max(3, len(servers)) {
		if ctx.Err() != nil {
			break
		}
		server := servers[i%len(servers)]
		resp, err := r.udp(ctx, server, msg, id, q)
		if err == nil && resp.Truncated {
			resp, err = r.tcp(ctx, server, msg, id, q)
		}
		if err != nil {
			lastErr = err
			continue
		}
		return answers(resp, t)
	}
	return nil, 0, errors.Join(lastErr, ctx.Err())
}

func (r *resolver) udp(ctx context.Context, server netip.AddrPort, msg []byte, id uint16, q dnsmessage.Question) (*dnsmessage.Message, error) {
	c, err := r.dial(ctx, "udp", server)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(deadline(ctx, 2*time.Second))
	if _, err := c.Write(msg); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		if m := parse(buf[:n], id, q); m != nil {
			return m, nil
		}
	}
}

func (r *resolver) tcp(ctx context.Context, server netip.AddrPort, msg []byte, id uint16, q dnsmessage.Question) (*dnsmessage.Message, error) {
	c, err := r.dial(ctx, "tcp", server)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(deadline(ctx, 5*time.Second))
	if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(msg))), msg...)); err != nil {
		return nil, err
	}
	var size [2]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(c, buf); err != nil {
		return nil, err
	}
	if m := parse(buf, id, q); m != nil {
		return m, nil
	}
	return nil, errors.New("malformed DNS response")
}

func deadline(ctx context.Context, d time.Duration) time.Time {
	t := time.Now().Add(d)
	if c, ok := ctx.Deadline(); ok && c.Before(t) {
		return c
	}
	return t
}

// parse returns nil unless b is a response to the given question.
func parse(b []byte, id uint16, q dnsmessage.Question) *dnsmessage.Message {
	var m dnsmessage.Message
	if m.Unpack(b) != nil || m.ID != id || !m.Response || len(m.Questions) != 1 || m.Questions[0].Type != q.Type {
		return nil
	}
	return &m
}

func answers(m *dnsmessage.Message, t dnsmessage.Type) ([]netip.Addr, time.Duration, error) {
	switch m.RCode {
	case dnsmessage.RCodeSuccess:
	case dnsmessage.RCodeNameError:
		return nil, 0, errors.New("no such host")
	default:
		return nil, 0, fmt.Errorf("DNS server answered %v", m.RCode)
	}
	var ips []netip.Addr
	ttl := uint32(300)
	for _, a := range m.Answers {
		ttl = min(ttl, a.Header.TTL)
		switch b := a.Body.(type) {
		case *dnsmessage.AResource:
			if t == dnsmessage.TypeA {
				ips = append(ips, netip.AddrFrom4(b.A))
			}
		case *dnsmessage.AAAAResource:
			if t == dnsmessage.TypeAAAA {
				ips = append(ips, netip.AddrFrom16(b.AAAA))
			}
		}
	}
	return ips, time.Duration(ttl) * time.Second, nil
}
