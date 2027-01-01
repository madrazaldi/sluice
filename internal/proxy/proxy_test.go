package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

// recorder dials a fixed backend and remembers what it was asked for.
type recorder struct {
	backend string
	mu      sync.Mutex
	dialed  []string
	err     error
}

func (r *recorder) dial(ctx context.Context, network, address string) (net.Conn, error) {
	r.mu.Lock()
	r.dialed = append(r.dialed, address)
	err := r.err
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return (&net.Dialer{}).DialContext(ctx, network, r.backend)
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := r.dialed
	r.dialed = nil
	return d
}

type fixture struct {
	s              *Server
	addr           string
	bypass, system *recorder
	app            string
}

func setup(t *testing.T, mode rules.Mode, list rules.List) *fixture {
	t.Helper()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %v", r.Host, r.Header)
	}))
	t.Cleanup(web.Close)
	backend := web.Listener.Addr().String()
	f := &fixture{bypass: &recorder{backend: backend}, system: &recorder{backend: backend}, app: "/usr/bin/other"}
	f.s = &Server{
		Bypass: f.bypass.dial, System: f.system.dial, Token: "secret",
		Lookup: func(_, _ uint16) rules.App { return rules.App{Paths: []string{f.app}} },
	}
	set, err := rules.Compile(mode, list)
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetRules(set)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go f.s.Serve(ln)
	f.addr = ln.Addr().String()
	time.Sleep(10 * time.Millisecond)
	return f
}

// get fetches target with a fresh client through the given proxy URL.
func (f *fixture) get(t *testing.T, scheme, userinfo, target string) (int, string) {
	t.Helper()
	u, err := url.Parse(scheme + "://" + userinfo + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{Proxy: http.ProxyURL(u)}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get(target)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRouting(t *testing.T) {
	list := rules.List{Sites: []string{"listed.com"}, Apps: []string{"listedapp"}}
	for _, mode := range []rules.Mode{rules.Include, rules.Exclude} {
		for _, scheme := range []string{"http", "socks5h"} {
			f := setup(t, mode, list)
			for _, c := range []struct {
				app, host string
				listed    bool
			}{
				{"/usr/bin/other", "www.listed.com", true},
				{"/usr/bin/other", "other.com", false},
				{"/opt/listedapp", "other.com", true},
			} {
				f.app = c.app
				code, body := f.get(t, scheme, "", "http://"+c.host+"/")
				if code != 200 || !strings.HasPrefix(body, c.host) {
					t.Fatalf("%s %s: %d %q", mode, scheme, code, body)
				}
				if strings.Contains(body, "Forwarded") || strings.Contains(body, "Proxy") {
					t.Errorf("proxy leaks headers: %s", body)
				}
				used, unused := f.system, f.bypass
				if c.listed == (mode == rules.Exclude) {
					used, unused = f.bypass, f.system
				}
				if got := used.take(); len(got) != 1 || got[0] != c.host+":80" {
					t.Errorf("%s %s %+v: wanted path dialed %v", mode, scheme, c, got)
				}
				if got := unused.take(); len(got) != 0 {
					t.Errorf("%s %s %+v: wrong path dialed %v", mode, scheme, c, got)
				}
			}
		}
	}
}

// A connection that fails one way must never be tried the other way.
func TestNoFallback(t *testing.T) {
	f := setup(t, rules.Exclude, rules.List{})
	f.system.err = errors.New("exit node down")
	for _, target := range []string{"http://a.com/", "https://a.com/"} {
		for _, scheme := range []string{"http", "socks5h"} {
			if code, body := f.get(t, scheme, "", target); code != 502 && code != 0 {
				t.Errorf("%s via %s: %d %q", target, scheme, code, body)
			}
		}
	}
	if got := f.bypass.take(); len(got) != 0 {
		t.Errorf("leaked: %v", got)
	}
}

func TestForcedByCredentials(t *testing.T) {
	f := setup(t, rules.Exclude, rules.List{})
	for _, scheme := range []string{"http", "socks5h"} {
		if code, _ := f.get(t, scheme, "bypass:secret@", "http://x.com/"); code != 200 {
			t.Errorf("%s: %d", scheme, code)
		}
		if got := f.bypass.take(); len(got) != 1 {
			t.Errorf("%s: dialed %v", scheme, got)
		}
		if code, _ := f.get(t, scheme, "bypass:wrong@", "http://x.com/"); code == 200 {
			t.Errorf("%s: wrong credentials accepted", scheme)
		}
		if got := f.system.take(); len(got) != 0 {
			t.Errorf("%s: wrong credentials connected: %v", scheme, got)
		}
	}
}

func connect(t *testing.T, f *fixture, target string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	// One round trip makes sure the stream is being tracked.
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	resp, err = http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	return c, br
}

// Changing the rules must cut streams that are now on the wrong path, and only
// those.
func TestRuleChangeClosesStreams(t *testing.T) {
	f := setup(t, rules.Include, rules.List{Sites: []string{"stays.com"}})
	_, moved := connect(t, f, "moves.com:443")
	stays, staysR := connect(t, f, "stays.com:443")
	set, _ := rules.Compile(rules.Include, rules.List{Sites: []string{"stays.com", "moves.com"}})
	f.s.SetRules(set)
	if _, err := moved.ReadByte(); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stream on the old path is still open: %v", err)
	}
	fmt.Fprint(stays, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	if _, err := http.ReadResponse(staysR, nil); err != nil {
		t.Errorf("unaffected stream was closed: %v", err)
	}
	f.s.CloseAll(false)
	if _, err := staysR.ReadByte(); err == nil {
		// Drain the buffered body, then expect EOF.
		if _, err := io.Copy(io.Discard, staysR); errors.Is(err, context.DeadlineExceeded) {
			t.Error("CloseAll left a stream open")
		}
	}
}

// Identifying the app takes a while. Rules that change meanwhile must apply.
func TestRuleChangeDuringLookup(t *testing.T) {
	for _, scheme := range []string{"http", "socks5h"} {
		f := setup(t, rules.Include, rules.List{Apps: []string{"listedapp"}})
		f.s.Lookup = func(_, _ uint16) rules.App {
			set, _ := rules.Compile(rules.Include, rules.List{Sites: []string{"other.com"}, Apps: []string{"listedapp"}})
			f.s.SetRules(set)
			return rules.App{Paths: []string{f.app}}
		}
		code, _ := f.get(t, scheme, "", "http://other.com/")
		if scheme == "http" && (code != 200 || len(f.bypass.take()) != 0 || len(f.system.take()) != 1) {
			t.Errorf("%s: a request went around the exit node after the rules changed (status %d)", scheme, code)
		}
		if scheme == "socks5h" && code != 0 {
			t.Errorf("%s: a stream on the old path was used (status %d)", scheme, code)
		}
	}
}

func TestRejectsPlainRequests(t *testing.T) {
	f := setup(t, rules.Include, rules.List{})
	resp, err := http.Get("http://" + f.addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("got %d", resp.StatusCode)
	}
}
