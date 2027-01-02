// Package proxy is the loopback HTTP and SOCKS5 proxy that applies the rules.
//
// Both protocols share one port. Each connection or request is routed by host
// and by the program that opened it: either around the exit node, or the way the
// system routes everything. A failure is reported to the client; the other way
// is never tried.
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
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

// DialFunc connects to "host:port".
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Username, used with the proxy's token as password, sends a client's traffic
// around the exit node regardless of the rules. "sluice run" uses it.
const Username = "bypass"

// Server is the proxy. Configure the fields before calling Serve.
type Server struct {
	Bypass DialFunc // around the exit node
	System DialFunc // as any other program would connect
	// Lookup identifies the program behind a client connection.
	Lookup func(client, server netip.AddrPort) rules.App
	Token  string
	// PAC handles requests addressed to the proxy itself.
	PAC http.Handler
	// History records what was connected, and how.
	History History

	rules atomic.Pointer[rules.Set] // nil: nothing bypasses the exit node
	addr  *net.TCPAddr

	bypassTr, systemTr *http.Transport

	mu    sync.Mutex
	conns map[*session]struct{}
	seen  map[string]bool // programs that used the proxy
}

// session is one proxied byte stream, or an HTTP client's connection.
type session struct {
	host   func() string
	app    func() rules.App
	forced bool
	bypass bool
	close  func()
}

// SetRules installs a new rule set; nil leaves everything to the system. Streams that
// would now be routed differently are closed, so that clients reconnect.
func (s *Server) SetRules(r *rules.Set) {
	s.rules.Store(r)
	s.Recheck()
}

// Recheck closes the streams that would now be routed differently. Call it when
// the Host of a Request may have changed.
func (s *Server) Recheck() { s.closeSessions(s.outdated) }

func (s *Server) outdated(x *session) bool {
	return s.decide(x.host(), x.app, x.forced).Bypass != x.bypass
}

func fixed(host string) func() string { return func() string { return host } }

// CloseAll closes all streams that do, or do not, bypass the exit node. They are
// stale after the network, or the exit node, has changed.
func (s *Server) CloseAll(bypass bool) {
	s.closeSessions(func(x *session) bool { return x.bypass == bypass })
	s.mu.Lock()
	tr := s.systemTr
	if bypass {
		tr = s.bypassTr
	}
	s.mu.Unlock()
	if tr != nil {
		tr.CloseIdleConnections()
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
	return func() { s.untrack(x) }
}

func (s *Server) untrack(x *session) {
	s.mu.Lock()
	delete(s.conns, x)
	s.mu.Unlock()
}

func (s *Server) decide(host string, app func() rules.App, forced bool) rules.Decision {
	if forced {
		return rules.Decision{Bypass: true, Reason: "started with sluice run"}
	}
	r := s.rules.Load()
	if r == nil {
		return rules.Decision{Reason: "split tunneling is off"}
	}
	return r.Decide(host, app)
}

func (s *Server) dialer(bypass bool) DialFunc {
	dial := s.System
	if bypass {
		dial = s.Bypass
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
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
	s.mu.Lock()
	s.bypassTr, s.systemTr = newTransport(s.dialer(true)), newTransport(s.dialer(false))
	s.mu.Unlock()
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
		a := s.Lookup(unmap(client.AddrPort()), unmap(s.addr.AddrPort()))
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.seen == nil {
			s.seen = map[string]bool{}
		}
		for _, p := range a.Paths {
			s.seen[p] = true
		}
		return a
	})
}

func unmap(a netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(a.Addr().Unmap(), a.Port()) }

// Used reports whether a program that matches the app rule has ever connected to
// the proxy.
func (s *Server) Used(rule string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := range s.seen {
		if rules.MatchApp(rule, rules.App{Paths: []string{p}}) {
			return true
		}
	}
	return false
}

func (s *Server) validAuth(user, pass string) bool {
	return user == Username && s.Token != "" && subtle.ConstantTimeCompare([]byte(pass), []byte(s.Token)) == 1
}

// forced parses Proxy-Authorization. Credentials that are present but wrong are
// an error: the client would not get the route it asked for.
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
	ctx, d, done := s.trackRequest(r.Context(), r.URL.Hostname(), app, forced)
	defer done()
	tr := s.systemTr
	if d.Bypass {
		tr = s.bypassTr
	}
	port := r.URL.Port()
	if port == "" {
		port = "80"
	}
	rec := s.History.Add("http", r.URL.Hostname(), port, d, app)
	var failed error
	defer func() { rec.Close(failed) }()
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = counter{ReadCloser: r.Body, count: rec.Sent}
	}
	w = countingWriter{w, rec}
	(&httputil.ReverseProxy{
		Transport:     tr,
		Rewrite:       func(*httputil.ProxyRequest) {}, // adds no forwarding headers
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			failed = err
			badGateway(w, d, err)
		},
	}).ServeHTTP(w, r.WithContext(ctx))
}

// countingWriter counts the body of a response.
type countingWriter struct {
	http.ResponseWriter
	rec *record
}

func (w countingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.rec.Received(n)
	return n, err
}

// Unwrap lets http.ResponseController flush and hijack.
func (w countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// trackRequest decides on a request and registers it, so that ctx ends when the
// rules no longer agree with the decision.
func (s *Server) trackRequest(parent context.Context, host string, app func() rules.App, forced bool) (ctx context.Context, d rules.Decision, done func()) {
	for {
		d = s.decide(host, app, forced)
		ctx, cancel := context.WithCancel(parent)
		untrack := s.track(&session{fixed(host), app, forced, d.Bypass, cancel})
		done = func() { untrack(); cancel() }
		// The rules may have changed between deciding and tracking.
		if s.decide(host, app, forced).Bypass == d.Bypass {
			return ctx, d, done
		}
		done()
	}
}

func badGateway(w http.ResponseWriter, d rules.Decision, err error) {
	how := "could not connect"
	if d.Bypass {
		how = "could not connect around the exit node"
	}
	http.Error(w, fmt.Sprintf("sluice: %s (%s): %v", how, d.Reason, err), http.StatusBadGateway)
}

func (s *Server) serveConnect(w http.ResponseWriter, r *http.Request, app func() rules.App, forced bool) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "sluice: bad CONNECT target", http.StatusBadRequest)
		return
	}
	d := s.decide(host, app, forced)
	rec := s.History.Add("tcp", host, port, d, app)
	up, err := s.dialer(d.Bypass)(r.Context(), "tcp", r.Host)
	defer func() { rec.Close(err) }()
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
	s.splice(&peekedConn{c, rw.Reader}, up, &session{host: fixed(host), app: app, forced: forced, bypass: d.Bypass}, rec)
}

// splice copies in both directions until both sides are done.
func (s *Server) splice(client, up net.Conn, x *session, rec *record) {
	x.close = func() { client.Close(); up.Close() }
	defer s.track(x)()
	// The rules may have changed between deciding and tracking.
	if s.outdated(x) {
		return
	}
	var wg sync.WaitGroup
	wg.Go(func() { halfCopy(up, client, rec.Sent) })
	wg.Go(func() { halfCopy(client, up, rec.Received) })
	wg.Wait()
}

func halfCopy(dst, src net.Conn, count func(int)) {
	_, err := io.Copy(counter{Writer: dst, count: count}, struct{ io.Reader }{src})
	if cw, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
		cw.CloseWrite()
		return
	}
	dst.Close()
	src.Close()
}

// SOCKS5 (RFC 1928, RFC 1929), CONNECT and UDP ASSOCIATE.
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
	if h[1] != 1 && h[1] != 3 {
		reply(socksBadCommand)
		return
	}
	c.SetReadDeadline(time.Time{})
	app := s.app(c)
	if h[1] == 3 {
		s.serveUDP(c, app, forced)
		return
	}
	d := s.decide(host, app, forced)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	portStr := strconv.Itoa(int(port[0])<<8 | int(port[1]))
	rec := s.History.Add("tcp", host, portStr, d, app)
	up, err := s.dialer(d.Bypass)(ctx, "tcp", net.JoinHostPort(host, portStr))
	defer func() { rec.Close(err) }()
	if err != nil {
		reply(socksUnreachable)
		return
	}
	defer up.Close()
	if reply(socksOK) != nil {
		return
	}
	s.splice(c, up, &session{host: fixed(host), app: app, forced: forced, bypass: d.Bypass}, rec)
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
