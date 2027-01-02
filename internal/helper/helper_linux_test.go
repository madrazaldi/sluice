package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/madrazaldi/sluice/internal/rules"
)

const far = "198.51.100.7" // only reachable around the "exit node"

// The test binary also plays a server on the internet and the user's programs.
func TestMain(m *testing.M) {
	switch os.Getenv("SLUICE_TEST_ROLE") {
	case "server":
		go func() {
			pc, err := net.ListenPacket("udp", far+":80") // answers must come from this address
			if err != nil {
				panic(err)
			}
			b := make([]byte, 100)
			for {
				_, from, _ := pc.ReadFrom(b)
				pc.WriteTo([]byte(from.(*net.UDPAddr).IP.String()), from)
			}
		}()
		ln, err := net.Listen("tcp", ":80")
		if err != nil {
			panic(err)
		}
		fmt.Println("ready")
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			fmt.Fprint(c, c.RemoteAddr().(*net.TCPAddr).IP)
			c.Close()
		}
	case "program":
		// Connects whenever it gets a line, and reports what the server saw.
		buf := make([]byte, 100)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				return
			}
			var out []string
			for _, network := range []string{"tcp", "udp"} {
				seen := "-"
				if c, err := net.DialTimeout(network, far+":80", 400*time.Millisecond); err == nil {
					c.SetDeadline(time.Now().Add(400 * time.Millisecond))
					if network == "udp" {
						c.Write([]byte("x"))
					}
					if n, err := c.Read(buf); err == nil || n > 0 {
						seen = string(buf[:n])
					}
					c.Close()
				}
				out = append(out, seen)
			}
			fmt.Println(strings.Join(out, " "))
		}
	}
	os.Exit(m.Run())
}

// TestHelper runs TestInside with its own network, as root inside a user
// namespace unless it already is root.
func TestHelper(t *testing.T) {
	flags := []string{"-nm"}
	if os.Geteuid() != 0 {
		flags = append(flags, "-Ur")
	}
	if out, err := exec.Command("unshare", append(flags, "nft", "list", "tables")...).CombinedOutput(); err != nil {
		t.Skipf("needs user namespaces and nft: %v: %s", err, out)
	}
	cmd := exec.Command("unshare", append(flags, os.Args[0], "-test.run=^TestInside$", "-test.v")...)
	cmd.Env = append(os.Environ(), "SLUICE_TEST_INSIDE=1")
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	switch {
	case err != nil:
		t.Error(err)
	case strings.Contains(string(out), "--- SKIP"):
		t.Skip("see above")
	}
}

type program struct {
	in  io.Writer
	out io.Reader
}

// try returns the addresses from which TCP and UDP arrived, "-" for none.
func (p program) try(t *testing.T) string {
	t.Helper()
	p.in.Write([]byte("\n"))
	b := make([]byte, 100)
	n, err := p.out.Read(b)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b[:n]))
}

func TestInside(t *testing.T) {
	if os.Getenv("SLUICE_TEST_INSIDE") == "" {
		t.Skip("started by TestHelper")
	}
	sh := func(script string) {
		t.Helper()
		if out, err := exec.Command("sh", "-ec", script).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	start := func(role, exe, group string, prefix ...string) (program, int) {
		t.Helper()
		args := append(prefix, exe)
		if exe == "sleep" { // only keeps a network namespace alive
			args = append(args, "60")
		}
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Env = append(os.Environ(), "SLUICE_TEST_ROLE="+role)
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		if group != "" {
			if err := move(cmd.Process.Pid, group); err != nil {
				t.Skipf("cannot use control groups here: %v", err)
			}
		}
		return program{in, out}, cmd.Process.Pid
	}

	// The user's programs live below the group of this test.
	own, _ := cgroupOf(os.Getpid())
	slice := strings.TrimSuffix(own, "/") + fmt.Sprintf("/sluicetest%d", os.Getpid())
	unit := slice + `/app-test\x2dapp-1.scope`
	if err := os.MkdirAll(cgroupFS+unit, 0o755); err != nil {
		t.Skipf("cannot use control groups here: %v", err)
	}
	t.Cleanup(func() {
		move(os.Getpid(), own)
		os.Remove(cgroupFS + unit + "/" + selfGroup)
		os.Remove(cgroupFS + unit)
		os.Remove(cgroupFS + slice)
	})
	if err := move(os.Getpid(), unit); err != nil { // sluice is a program of the user, too
		t.Skipf("cannot use control groups here: %v", err)
	}

	_, pid := start("", "sleep", "", "unshare", "-n")
	time.Sleep(100 * time.Millisecond)
	// Like Tailscale with an exit node: its table has the default route, and
	// marked packets skip it. Nothing ever answers on tailscale0.
	sh(fmt.Sprintf(`
		ip link set lo up
		ip link add tailscale0 type dummy
		ip addr add 100.101.0.1/32 dev tailscale0
		ip link set tailscale0 up
		ip link add eth0 type veth peer name peer0 netns %[1]d
		ip addr add 192.0.2.2/24 dev eth0
		ip link set eth0 up
		nsenter -t %[1]d -n sh -ec 'ip link set lo up; ip addr add 192.0.2.1/24 dev peer0; ip addr add %[2]s/32 dev lo; ip link set peer0 up'
		ip route add default via 192.0.2.1
		ip route add default dev tailscale0 table 52
		ip rule add pref 5210 fwmark 0x80000/0xff0000 lookup main
		ip rule add pref 5270 lookup 52
		for i in all default eth0; do echo 2 > /proc/sys/net/ipv4/conf/$i/rp_filter; done
	`, pid, far))
	srv, _ := start("server", os.Args[0], "", "nsenter", "-t", fmt.Sprint(pid), "-n")
	srv.out.Read(make([]byte, 10)) // "ready"

	dir := t.TempDir()
	sh(fmt.Sprintf("cp %s %s/listed; cp %[1]s %[2]s/other", os.Args[0], dir))
	listed, listedPID := start("program", dir+"/listed", unit)
	other, _ := start("program", dir+"/other", unit)

	s := newServer()
	s.slice = func(uint32) string { return slice }
	var failures atomic.Int32 // to undo the packet rules
	s.nft = func(script string) error {
		if !strings.Contains(script, "{") && failures.Load() > 0 {
			failures.Add(-1)
			return errors.New("busy")
		}
		return runNFT(script)
	}
	sock := filepath.Join(dir, "s")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- s.serve(ctx, ln) }()
	c := &Client{Path: sock}
	lost := make(chan struct{}, 1)
	c.OnLost(func() { lost <- struct{}{} })

	const direct, blocked = "192.0.2.2 192.0.2.2", "- -"
	check := func(when, wantListed, wantOther string) {
		t.Helper()
		if got := listed.try(t); got != wantListed {
			t.Errorf("%s: listed program arrived from %q; want %q", when, got, wantListed)
		}
		if got := other.try(t); got != wantOther {
			t.Errorf("%s: other program arrived from %q; want %q", when, got, wantOther)
		}
	}
	set := func(mode rules.Mode, internal []netip.Prefix, list ...rules.Rule) {
		t.Helper()
		p, err := NewPolicy(mode, list, internal)
		if p == nil {
			t.Fatalf("no policy: %v", err)
		}
		if err := c.Set(p); err != nil {
			t.Fatal(err)
		}
	}
	// What sluice was connecting to before must not go around the exit node
	// either, when its packets are sent again.
	early := make(chan error, 1)
	go func() {
		c, err := net.DialTimeout("tcp", far+":80", 4*time.Second)
		if err == nil {
			c.Close()
		}
		early <- err
	}()
	time.Sleep(100 * time.Millisecond)
	set(rules.Exclude, nil, rules.Rule{Site: "198.51.100.0/24"})
	if err := <-early; err == nil {
		t.Error("an earlier connection of sluice went around the exit node")
	}
	c.Set(nil)
	time.Sleep(300 * time.Millisecond)

	app := rules.Rule{App: dir + "/listed"}
	check("without a policy", blocked, blocked)
	set(rules.Exclude, nil, app)
	check("exclude", direct, blocked)
	// A program started later is found as well.
	late, _ := start("program", dir+"/listed", unit)
	time.Sleep(2 * scanEvery)
	if got := late.try(t); got != direct {
		t.Errorf("started later: %q", got)
	}
	set(rules.Exclude, nil, app, rules.Rule{Site: "198.51.100.0/24", Except: true}, rules.Rule{Site: "198.51.0.0/16"})
	check("network exception", blocked, blocked)
	set(rules.Exclude, nil, rules.Rule{Site: "198.51.100.0/24"})
	check("network", direct, direct)
	set(rules.Exclude, []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}, app)
	check("tailnet subnet", blocked, blocked)
	set(rules.Exclude, nil, rules.Rule{App: "test-app"}) // the unit's name
	check("by unit", direct, direct)
	set(rules.Include, nil, rules.Rule{Site: "203.0.113.0/24"})
	check("include another network", direct, direct)
	set(rules.Include, nil, rules.Rule{Site: "198.51.100.0/24"})
	check("include", blocked, blocked)

	// sluice decides about its own connections, whatever the address.
	self := func() string {
		c, err := net.DialTimeout("tcp", far+":80", 400*time.Millisecond)
		if err != nil {
			return "blocked"
		}
		c.Close()
		return "direct"
	}
	for _, m := range []struct {
		mode rules.Mode
		site string
	}{{rules.Exclude, "198.51.100.0/24"}, {rules.Include, "203.0.113.0/24"}} {
		set(m.mode, nil, rules.Rule{Site: m.site})
		if got := self(); got != "blocked" {
			t.Errorf("%s %s: sluice's own connection was %s", m.mode, m.site, got)
		}
	}

	// Disconnecting undoes everything, before Set returns, even if that fails
	// at first.
	failures.Store(2)
	if err := c.Set(nil); err != nil || failures.Load() != 0 {
		t.Errorf("undoing: %v, %d failures left", err, failures.Load())
	}
	check("after disconnecting", blocked, blocked)
	if g, _ := cgroupOf(listedPID); g != unit {
		t.Errorf("program left in %s", g)
	}
	if out, _ := exec.Command("nft", "list", "tables").Output(); len(out) != 0 {
		t.Errorf("rules left behind: %s", out)
	}
	set(rules.Exclude, nil, app)
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	select {
	case <-lost:
	case <-time.After(time.Second):
		t.Error("the loss of the helper was not reported")
	}
	check("after the helper ended", blocked, blocked)
}

func TestPolicy(t *testing.T) {
	r := func(text string) rules.Rule {
		x, err := rules.ParseRule(text)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	for _, c := range []struct {
		mode rules.Mode
		list rules.List
		want int // number of rules; -1: no policy
	}{
		{rules.Exclude, rules.List{r("a.com")}, -1},
		{rules.Exclude, rules.List{r("!@firefox")}, -1},
		{rules.Exclude, rules.List{r("a.com"), r("@firefox"), r("b.com @x")}, 1},
		{rules.Exclude, rules.List{r("1.1.1.1"), r("!8.8.8.8")}, 2},
		// firefox counts as x for a moment if x starts it.
		{rules.Exclude, rules.List{r("@x"), r("!@firefox")}, -1},
		{rules.Exclude, rules.List{r("1.1.1.1"), r("!@firefox")}, 2},
		{rules.Include, rules.List{r("1.1.1.1")}, 1},
		{rules.Include, rules.List{r("1.1.1.1"), r("!a.com"), r("!@x")}, 2},
		// A new program could connect before it is recognized.
		{rules.Include, rules.List{r("@firefox")}, -1},
		// Nobody knows when a program that ignores the proxy connects to a.com.
		{rules.Exclude, rules.List{r("@firefox"), r("!a.com")}, -1},
		{rules.Exclude, rules.List{r("@firefox"), r("!1.1.1.1 @firefox")}, -1},
		{rules.Include, nil, 0},
		// A program that ignores the proxy could reach a.com directly.
		{rules.Include, rules.List{r("1.1.1.1"), r("a.com")}, -1},
	} {
		got := -1
		if p, _ := NewPolicy(c.mode, c.list, nil); p != nil {
			got = len(p.Rules)
		}
		if got != c.want {
			t.Errorf("%s %v: %d; want %d", c.mode, c.list, got, c.want)
		}
	}
}

// What a connection has queued must not be sent later, by another way.
func TestAbortDropsQueue(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	far, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer far.Close()
	sent := 0
	c.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
	for err == nil { // nobody reads
		var n int
		n, err = c.Write(make([]byte, 1<<20))
		sent += n
	}
	c.SetWriteDeadline(time.Time{})
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	reading := make(chan error, 1)
	go func() { _, err := c.Read(make([]byte, 1)); reading <- err }()
	raw.Control(func(fd uintptr) {
		if n, _ := unix.IoctlGetInt(int(fd), unix.SIOCOUTQ); n == 0 {
			t.Error("nothing was queued")
		}
		if err := abort(int(fd)); err != nil {
			t.Error(err)
		}
	})
	select {
	case <-reading:
	case <-time.After(time.Second):
		t.Error("a reader was not woken up")
	}
	far.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.Copy(io.Discard, far)
	if !errors.Is(err, unix.ECONNRESET) || got >= int64(sent) {
		t.Errorf("the other side got %d of %d bytes, %v", got, sent, err)
	}
}

func TestCloseSockets(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	udp, err := net.Dial("udp", "192.0.2.1:9") // sends nothing
	if err != nil {
		t.Skip(err)
	}
	defer udp.Close()
	if err := closeSockets(); err != nil {
		t.Fatal(err)
	}
	if _, err := udp.Write([]byte("x")); err == nil {
		t.Error("a connection to another computer survived")
	}
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := closeSockets(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("x")); err != nil {
		t.Errorf("a local connection was closed: %v", err)
	}
}

// Users choose the names of their control groups, and the helper is root.
func TestSafeGroup(t *testing.T) {
	for g, want := range map[string]bool{
		`/user.slice/user-1000.slice/user@1000.service/app.slice/app-a\x2db@1f.service`: true,
		"/user.slice/a\" accept\nflush ruleset":                                         false,
		"/user.slice/a b":                                                               false,
		"/user.slice/$(x)":                                                              false,
	} {
		if safeGroup.MatchString(g) != want {
			t.Errorf("%q: want %v", g, want)
		}
	}
}
