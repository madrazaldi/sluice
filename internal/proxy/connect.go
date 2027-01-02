package proxy

import (
	"context"
	"net"
	"sync"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Request is a connection on behalf of a program that does not use the proxy.
type Request struct {
	Network string // tcp or udp
	// Host returns what the rules are applied to. See Recheck.
	Host    func() string
	Address string // where to connect, "ip:port"
	App     rules.App
	Forced  bool // around the exit node, whatever the rules
	// Bypass replaces the server's way around the exit node.
	Bypass DialFunc
}

// Connect applies the rules to r, records it, and closes the connection when
// the rules change to the other way.
func (s *Server) Connect(ctx context.Context, r Request) (net.Conn, error) {
	app := func() rules.App { return r.App }
	host := r.Host()
	d := s.decide(host, app, r.Forced)
	_, port, err := net.SplitHostPort(r.Address)
	if err != nil {
		return nil, err
	}
	rec := s.History.Add(r.Network, host, port, d, app)
	dial := s.System
	if d.Bypass {
		if dial = s.Bypass; r.Bypass != nil {
			dial = r.Bypass
		}
	}
	up, err := dial(ctx, r.Network, r.Address)
	if err != nil {
		rec.Close(err)
		return nil, err
	}
	c := &tracked{Conn: up, rec: rec}
	x := &session{host: r.Host, app: app, forced: r.Forced, bypass: d.Bypass, close: func() { c.Close() }}
	c.untrack = func() { s.untrack(x) }
	s.track(x)
	if s.outdated(x) { // changed meanwhile
		c.Close()
		return nil, net.ErrClosed
	}
	return c, nil
}

// Decide returns what the rules in effect say about a connection.
func (s *Server) Decide(host string, app func() rules.App) rules.Decision {
	return s.decide(host, app, false)
}

type tracked struct {
	net.Conn
	rec     *record
	untrack func()
	once    sync.Once
}

func (c *tracked) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.rec.Received(n)
	return n, err
}

func (c *tracked) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.rec.Sent(n)
	return n, err
}

func (c *tracked) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

func (c *tracked) Close() error {
	c.once.Do(func() { c.untrack(); c.rec.Close(nil) })
	return c.Conn.Close()
}
