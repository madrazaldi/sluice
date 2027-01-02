package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// The test binary plays all the roles: sluice, sandbox init and the program.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == InitArg {
		fmt.Fprintln(os.Stderr, Init(os.Args[2:]))
		os.Exit(111)
	}
	if len(os.Args) > 2 && os.Args[1] == "run" {
		code, err := Run(os.Args[2], os.Args[3:], os.Getenv("FOLLOW") != "")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// fakeNetwork answers DNS with a fixed address and sends the rest to a local
// web server, recording every destination.
type fakeNetwork struct {
	web string
	mu  sync.Mutex
	got []string
}

func (f *fakeNetwork) dial(ctx context.Context, network string, addr netip.AddrPort) (net.Conn, error) {
	f.mu.Lock()
	f.got = append(f.got, network+" "+addr.String())
	f.mu.Unlock()
	if addr.Port() == 53 {
		c, s := net.Pipe()
		go answerDNS(s)
		return c, nil
	}
	if addr.Addr().IsPrivate() {
		return nil, errors.New("private")
	}
	return net.Dial("tcp", f.web)
}

func answerDNS(c net.Conn) {
	b := make([]byte, 1500)
	for {
		n, err := c.Read(b)
		if err != nil {
			return
		}
		var m dnsmessage.Message
		if m.Unpack(b[:n]) != nil || len(m.Questions) == 0 {
			continue
		}
		m.Response, m.RecursionAvailable, m.Additionals = true, true, nil
		if q := m.Questions[0]; q.Type == dnsmessage.TypeA {
			m.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 60},
				Body:   &dnsmessage.AResource{A: [4]byte{203, 0, 113, 7}},
			}}
		}
		out, _ := m.Pack()
		c.Write(out)
	}
}

func TestSandbox(t *testing.T) {
	if out, err := exec.Command("unshare", "-Urn", "true").CombinedOutput(); err != nil {
		t.Skipf("no unprivileged user namespaces: %v: %s", err, out)
	}
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("needs curl")
	}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			n, _ := io.Copy(io.Discard, r.Body)
			fmt.Fprint(w, n)
			return
		}
		io.WriteString(w, strings.Repeat("x", 3<<20))
	}))
	defer web.Close()
	f := &fakeNetwork{web: web.Listener.Addr().String()}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ping := func(_ context.Context, ip netip.Addr, _ bool, _, _ uint16, _ []byte) error {
		if ip.IsPrivate() {
			return errors.New("private")
		}
		return nil
	}
	programs := make(chan Program, 20)
	go Serve(ctx, dir+"/"+SocketName, func(p Program) Network {
		programs <- p
		return Network{f.dial, ping}
	}, t.Logf)
	time.Sleep(100 * time.Millisecond)

	run := func(args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"run", dir}, args...)...)
		cmd.Env = append(os.Environ(), "http_proxy=http://127.0.0.1:1", "ALL_PROXY=socks5h://127.0.0.1:1")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if stderr.Len() > 0 {
			t.Logf("stderr: %s", stderr.String())
		}
		return string(out), err
	}

	// A name only the fake DNS knows, resolved by libc, and a big download.
	out, err := run(curl, "-sS", "-m", "15", "http://only-in-sandbox.example/")
	if err != nil || len(out) != 3<<20 {
		t.Fatalf("download: %d bytes, %v", len(out), err)
	}
	f.mu.Lock()
	got := strings.Join(f.got, "\n")
	f.mu.Unlock()
	if !strings.Contains(got, "udp 10.111.0.1:53") || !strings.Contains(got, "tcp 203.0.113.7:80") {
		t.Errorf("destinations: %s", got)
	}
	if p := <-programs; p.Path != curl || p.FollowRules {
		t.Errorf("program: %+v", p)
	}
	if out, err := run(curl, "-sS", "-m", "15", "http://[2001:db8::7]/"); err != nil || len(out) != 3<<20 {
		t.Errorf("IPv6: %d bytes, %v", len(out), err)
	}
	// Only hosts that really answer a ping may seem to.
	if _, err := exec.LookPath("ping"); err == nil {
		for host, want := range map[string]bool{"203.0.113.7": true, "192.168.0.1": false, "2001:db8::7": true, "fd00::1": false} {
			if out, err := run("ping", "-c", "1", "-W", "1", host); (err == nil) != want {
				t.Errorf("ping %s: %v: %s", host, err, out)
			}
		}
	}
	// The host's loopback and refused destinations are out of reach.
	if out, err := run(curl, "-sS", "-m", "5", web.URL); err == nil {
		t.Errorf("reached the host's loopback: %d bytes", len(out))
	}
	if _, err := run(curl, "-sS", "-m", "5", "http://192.168.0.1/"); err == nil {
		t.Error("reached a private address")
	}
	// The program keeps the user's identity, has no capabilities and its exit
	// status is passed through.
	out, err = run("sh", "-c", "id -u; grep CapEff /proc/self/status; exit 42")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Errorf("exit status: %v", err)
	}
	if want := fmt.Sprintf("%d\nCapEff:\t0000000000000000\n", os.Getuid()); out != want {
		t.Errorf("got %q; want %q", out, want)
	}
	// Without the main process there is no network.
	cancel()
	time.Sleep(100 * time.Millisecond)
	if _, err := run(curl, "-sS", "-m", "3", "http://203.0.113.7/"); err == nil {
		t.Error("program ran without sluice")
	}
}
