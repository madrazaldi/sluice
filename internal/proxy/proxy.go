// Package proxy is the loopback HTTP and SOCKS5 proxy that applies the rules.
//
// Both protocols share one port. Each connection or request is routed by host
// and by the program that opened it: either through the tunnel, where a failure
// is reported to the client and never retried direct, or through the host's
// normal network.
package proxy

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

// DialFunc connects to "host:port".
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Username, used with the proxy's token as password, forces a client's traffic
// into the tunnel regardless of the rules. "sluice run" uses it.
const Username = "tunnel"

// Server is the proxy. Configure the fields before calling Serve.
type Server struct {
	Tunnel DialFunc
	Direct DialFunc
	// Lookup identifies the program behind a client connection.
	Lookup func(clientPort, serverPort uint16) rules.App
	Token  string
	// PAC handles requests addressed to the proxy itself.
	PAC http.Handler

	rules atomic.Pointer[rules.Set] // nil: everything direct
	addr  *net.TCPAddr

	tunnelTr, directTr *http.Transport

	mu    sync.Mutex
	conns map[*session]struct{}
}

// session is one proxied byte stream, or an HTTP client's connection.
type session struct {
	host   string
	app    func() rules.App
	forced bool
	tunnel bool
	close  func()
}

// SetRules installs a new rule set; nil sends everything direct. Streams that
// would now be routed differently are closed, so that clients reconnect.
func (s *Server) SetRules(r *rules.Set) {
	s.rules.Store(r)
	s.closeSessions(func(x *session) bool { return s.decide(x.host, x.app, x.forced).Tunnel != x.tunnel })
}

// CloseTunneled closes all streams through the tunnel, after the exit changed.
func (s *Server) CloseTunneled() {
	s.closeSessions(func(x *session) bool { return x.tunnel })
	if s.tunnelTr != nil {
		s.tunnelTr.CloseIdleConnections()
	}
}

func (s *Server) closeSessions(match func(*session) bool) {
	s.mu.Lock()
	all := make([]*session, 0, len(s.conns))
	for x := range s.conns {
		all = append(all, x)
	}
	s.mu.Unlock()
	for _, x := range all {
		if match(x) {
			x.close()
		}
	}
}

func (s *Server) track(x *session) (done func()) {
	s.mu.Lock()
	if s.conns == nil {
		s.conns = map[*session]struct{}{}
	}
	s.conns[x] = struct{}{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.conns, x)
		s.mu.Unlock()
	}
}

func (s *Server) decide(host string, app func() rules.App, forced bool) rules.Decision {
	if forced {
		return rules.Decision{Tunnel: true, Reason: "started with sluice run"}
	}
	r := s.rules.Load()
	if r == nil {
		return rules.Decision{Reason: "sluice is off"}
	}
	return r.Decide(host, app)
}

func (s *Server) dialer(tunnel bool) DialFunc {
	if tunnel {
		return s.Tunnel
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := s.Direct(ctx, network, address)
		if err == nil && c.RemoteAddr().String() == s.addr.String() {
			c.Close()
			return nil, errors.New("refusing to proxy to myself")
		}
		return c, err
	}
}

// Serve accepts connections on ln until it is closed.
func (s *Server) Serve(ln net.Listener) error {
	s.addr = ln.Addr().(*net.TCPAddr)
	s.tunnelTr = newTransport(s.dialer(true))
	s.directTr = newTransport(s.dialer(false))
	httpLn := &chanListener{addr: ln.Addr(), ch: make(chan net.Conn), done: make(chan struct{})}
	defer httpLn.Close()
	srv := &http.Server{
		Handler:           http.HandlerFunc(s.serveHTTP),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          log.New(io.Discard, "", 0),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, appKey{}, s.app(c))
		},
	}
	go srv.Serve(httpLn)
	defer srv.Close()
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			br := bufio.NewReader(c)
			c.SetReadDeadline(time.Now().Add(30 * time.Second))
			b, err := br.Peek(1)
			if err != nil {
				c.Close()
				return
			}
			pc := &peekedConn{c, br}
			if b[0] == 5 {
				s.serveSOCKS(pc)
				return
			}
			c.SetReadDeadline(time.Time{})
			select {
			case httpLn.ch <- pc:
			case <-httpLn.done:
				c.Close()
			}
		}()
	}
}

func newTransport(dial DialFunc) *http.Transport {
	return &http.Transport{
		DialContext:         dial,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
}

type appKey struct{}

// app returns a function that identifies the client once, on first use. It must
// be used while the client is still connected.
func (s *Server) app(c net.Conn) func() rules.App {
	return sync.OnceValue(func() rules.App {
		client, ok := c.RemoteAddr().(*net.TCPAddr)
		if !ok || s.Lookup == nil {
			return rules.App{}
		}
		return s.Lookup(uint16(client.Port), uint16(s.addr.Port))
	})
}

func (s *Server) validAuth(user, pass string) bool {
	return user == Username && s.Token != "" && subtle.ConstantTimeCompare([]byte(pass), []byte(s.Token)) == 1
}

// forced parses Proxy-Authorization. Credentials that are present but wrong are
// an error: a client that meant to be tunneled must not silently go direct.
func (s *Server) forced(h http.Header) (bool, error) {
	v := h.Get("Proxy-Authorization")
	if v == "" {
		return false, nil
	}
	if scheme, enc, _ := strings.Cut(v, " "); strings.EqualFold(scheme, "Basic") {
		if b, err := base64.StdEncoding.DecodeString(enc); err == nil {
			if user, pass, _ := strings.Cut(string(b), ":"); s.validAuth(user, pass) {
				return true, nil
			}
		}
	}
	return false, errors.New("wrong proxy credentials; restart the program with \"sluice run\"")
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	forced, err := s.forced(r.Header)
	if err != nil {
		w.Header().Set("Proxy-Authenticate", `Basic realm="sluice"`)
		http.Error(w, "sluice: "+err.Error(), http.StatusProxyAuthRequired)
		return
	}
	app := r.Context().Value(appKey{}).(func() rules.App)
	if r.Method == http.MethodConnect {
		s.serveConnect(w, r, app, forced)
		return
	}
	if r.URL.Host == "" && s.PAC != nil {
		s.PAC.ServeHTTP(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "This is sluice's proxy port, not a website.", http.StatusBadRequest)
		return
	}
	d := s.decide(r.URL.Hostname(), app, forced)
	tr := s.directTr
	if d.Tunnel {
		tr = s.tunnelTr
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer s.track(&session{r.URL.Hostname(), app, forced, d.Tunnel, cancel})()
	(&httputil.ReverseProxy{
		Transport:     tr,
		Rewrite:       func(*httputil.ProxyRequest) {}, // adds no forwarding headers
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler:  func(w http.ResponseWriter, _ *http.Request, err error) { badGateway(w, d, err) },
	}).ServeHTTP(w, r.WithContext(ctx))
}

func badGateway(w http.ResponseWriter, d rules.Decision, err error) {
	via := "direct"
	if d.Tunnel {
		via = "via Mullvad"
	}
	http.Error(w, fmt.Sprintf("sluice: could not connect %s (%s): %v", via, d.Reason, err), http.StatusBadGateway)
}

func (s *Server) serveConnect(w http.ResponseWriter, r *http.Request, app func() rules.App, forced bool) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "sluice: bad CONNECT target", http.StatusBadRequest)
		return
	}
	d := s.decide(host, app, forced)
	up, err := s.dialer(d.Tunnel)(r.Context(), "tcp", r.Host)
	if err != nil {
		badGateway(w, d, err)
		return
	}
	defer up.Close()
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	s.splice(&peekedConn{c, rw.Reader}, up, &session{host: host, app: app, forced: forced, tunnel: d.Tunnel})
}

// splice copies in both directions until both sides are done.
func (s *Server) splice(client, up net.Conn, x *session) {
	x.close = func() { client.Close(); up.Close() }
	defer s.track(x)()
	// The rules may have changed between deciding and tracking.
	if s.decide(x.host, x.app, x.forced).Tunnel != x.tunnel {
		return
	}
	var wg sync.WaitGroup
	wg.Go(func() { halfCopy(up, client) })
	wg.Go(func() { halfCopy(client, up) })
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

// SOCKS5 (RFC 1928, RFC 1929), CONNECT only.
const (
	socksOK          = 0
	socksFailure     = 1
	socksUnreachable = 4
	socksBadCommand  = 7
	socksBadAddrType = 8
)

func (s *Server) serveSOCKS(c *peekedConn) {
	defer c.Close()
	forced, err := s.socksAuth(c)
	if err != nil {
		return
	}
	reply := func(code byte) error {
		_, err := c.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0})
		return err
	}
	var h [4]byte
	if _, err := io.ReadFull(c, h[:]); err != nil || h[0] != 5 {
		return
	}
	var host string
	switch h[3] {
	case 1, 4:
		ip := make(net.IP, map[byte]int{1: 4, 4: 16}[h[3]])
		if _, err := io.ReadFull(c, ip); err != nil {
			return
		}
		host = ip.String()
	case 3:
		b, err := readBytes(c)
		if err != nil {
			return
		}
		host = string(b)
	default:
		reply(socksBadAddrType)
		return
	}
	var port [2]byte
	if _, err := io.ReadFull(c, port[:]); err != nil {
		return
	}
	if h[1] != 1 {
		reply(socksBadCommand)
		return
	}
	c.SetReadDeadline(time.Time{})
	app := s.app(c)
	d := s.decide(host, app, forced)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	up, err := s.dialer(d.Tunnel)(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(int(port[0])<<8|int(port[1]))))
	if err != nil {
		reply(socksUnreachable)
		return
	}
	defer up.Close()
	if reply(socksOK) != nil {
		return
	}
	s.splice(c, up, &session{host: host, app: app, forced: forced, tunnel: d.Tunnel})
}

func readBytes(r io.Reader) ([]byte, error) {
	var n [1]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return nil, err
	}
	b := make([]byte, n[0])
	_, err := io.ReadFull(r, b)
	return b, err
}

func (s *Server) socksAuth(c *peekedConn) (forced bool, err error) {
	var v [1]byte
	if _, err := io.ReadFull(c, v[:]); err != nil {
		return false, err
	}
	methods, err := readBytes(c)
	if err != nil {
		return false, err
	}
	has := func(m byte) bool { return strings.IndexByte(string(methods), m) >= 0 }
	// Prefer credentials if offered: curl offers both when it has some.
	switch {
	case has(2):
		if _, err := c.Write([]byte{5, 2}); err != nil {
			return false, err
		}
		if _, err := io.ReadFull(c, v[:]); err != nil {
			return false, err
		}
		user, err := readBytes(c)
		if err != nil {
			return false, err
		}
		pass, err := readBytes(c)
		if err != nil {
			return false, err
		}
		if len(user) == 0 && len(pass) == 0 { // some clients always offer
			_, err = c.Write([]byte{1, 0})
			return false, err
		}
		if !s.validAuth(string(user), string(pass)) {
			c.Write([]byte{1, 1})
			return false, errors.New("wrong credentials")
		}
		_, err = c.Write([]byte{1, 0})
		return true, err
	case has(0):
		_, err := c.Write([]byte{5, 0})
		return false, err
	}
	c.Write([]byte{5, 0xff})
	return false, errors.New("no acceptable method")
}

// peekedConn is a connection whose first bytes were already buffered.
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (c *peekedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}

// chanListener feeds already accepted connections to an http.Server.
type chanListener struct {
	addr net.Addr
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *chanListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *chanListener) Addr() net.Addr { return l.addr }
