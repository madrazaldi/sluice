package rules

import (
	"testing"

	"github.com/dop251/goja"
)

func TestNormalizeSite(t *testing.T) {
	ok := map[string]string{
		"Example.COM":                      "example.com",
		" example.com. ":                   "example.com",
		".example.com":                     "example.com",
		"*.example.com":                    "*.example.com",
		"=www.example.com":                 "=www.example.com",
		"https://www.example.com:8443/a?b": "www.example.com",
		"example.com/path":                 "example.com",
		"example.com:443":                  "example.com",
		"bücher.example":                   "xn--bcher-kva.example",
		"*.ch":                             "*.ch",
		"8.8.8.8":                          "8.8.8.8",
		"8.8.8.8/32":                       "8.8.8.8",
		"8.8.8.9/24":                       "8.8.8.0/24",
		"http://8.8.8.8/x":                 "8.8.8.8",
		"[2606:4700::1]":                   "2606:4700::1",
		"2606:4700::1/32":                  "2606:4700::/32",
	}
	for in, want := range ok {
		got, err := NormalizeSite(in)
		if err != nil || got != want {
			t.Errorf("NormalizeSite(%q) = %q, %v; want %q", in, got, err, want)
		}
		if again, err := NormalizeSite(got); err != nil || again != got {
			t.Errorf("NormalizeSite(%q) is not idempotent: %q, %v", got, again, err)
		}
	}
	for _, in := range []string{"", "  ", "com", "10.0.0.1", "192.168.0.0/16", "100.64.0.1", "fd7a::/16", "*.8.8.8.8", "a..b", "exa mple.com", "foo*.com", "https://", `x".com`, "*."} {
		if got, err := NormalizeSite(in); err == nil {
			t.Errorf("NormalizeSite(%q) = %q; want error", in, got)
		}
	}
}

type tc struct {
	host   string
	tunnel bool
}

var decideTests = []struct {
	name  string
	mode  Mode
	rules List
	cases []tc
}{
	{"include", Include, List{Sites: []string{"example.com", "*.subs.net", "=exact.org", "tailscale.com", "bücher.example"}}, []tc{
		{"example.com", true}, {"EXAMPLE.com.", true}, {"a.b.example.com", true},
		{"notexample.com", false}, {"example.com.evil.org", false},
		{"subs.net", false}, {"x.subs.net", true},
		{"exact.org", true}, {"www.exact.org", false},
		{"login.tailscale.com", true}, {"xn--bcher-kva.example", true},
		{"constructor.com", false}, {"__proto__.net", false},
		{"8.8.8.8", false}, {"2606:4700::1", false}, {"localhost", false},
	}},
	{"include empty", Include, List{}, []tc{{"example.com", false}}},
	{"exclude", Exclude, List{Sites: []string{"example.com", "*.subs.net", "=exact.org"}}, []tc{
		{"example.com", false}, {"www.example.com", false}, {"notexample.com", true},
		{"subs.net", true}, {"x.subs.net", false}, {"exact.org", false}, {"www.exact.org", true},
		{"anything.test.org", true}, {"constructor.com", true},
		// Never tunneled.
		{"printer", false}, {"nas.local", false}, {"host.tailnet.ts.net", false}, {"a.home.arpa", false},
		{"controlplane.tailscale.com", false}, {"derp1.tailscale.com", false}, {"nottailscale.com", true},
		// IP literals.
		{"8.8.8.8", true}, {"1.1.1.1", true}, {"99.255.0.1", true}, {"128.0.0.1", true}, {"172.32.0.1", true},
		{"127.0.0.1", false}, {"10.1.2.3", false}, {"172.16.0.1", false}, {"172.31.255.255", false},
		{"192.168.1.1", false}, {"169.254.1.1", false}, {"0.0.0.0", false}, {"224.0.0.251", false},
		{"100.64.0.1", false}, {"100.127.1.1", false}, {"100.128.0.1", true}, {"100.63.0.1", true},
		{"[2606:4700::1]", true}, {"2606:4700::1", true}, {"::1", false}, {"[::1]", false},
		{"fd7a:115c:a1e0::1", false}, {"fe80::1", false}, {"ff02::fb", false}, {"fec0::1", true},
		{"::ffff:10.0.0.1", false}, {"::ffff:8.8.8.8", true}, {"::ffff:a00:1", false}, {"::ffff:808:808", true},
	}},
}

var listWithAll = List{
	Sites: []string{"example.com", "8.8.8.0/24", "2606:4700::/32"},
	Apps:  []string{"/usr/bin/listed", "firefox", "/Applications/Foo.app"},
}

// Include and Exclude must be exact mirrors for sites, IPs and apps alike.
func TestModesMirror(t *testing.T) {
	in, err := Compile(Include, listWithAll)
	if err != nil {
		t.Fatal(err)
	}
	ex, err := Compile(Exclude, listWithAll)
	if err != nil {
		t.Fatal(err)
	}
	const other = "/usr/bin/other"
	for _, c := range []struct {
		host, app string
		listed    bool
	}{
		{"www.example.com", other, true},
		{"8.8.8.8", other, true},
		{"::ffff:8.8.8.8", other, true},
		{"2606:4700::1111", other, true},
		{"other.org", "/usr/bin/listed", true},
		{"9.9.9.9", "/usr/bin/listed", true},
		{"other.org", "/usr/lib/firefox/firefox", true},
		{"other.org", "/Applications/Firefox.app/Contents/MacOS/plugin", true},
		{"other.org", "/Applications/Foo.app/Contents/Frameworks/Foo Helper.app/Contents/MacOS/Foo Helper", true},
		{"other.org", "/Applications/Foo.application/x", false},
		{"other.org", "/usr/bin/listed2", false},
		{"other.org", other, false},
		{"9.9.9.9", other, false},
	} {
		app := func() App { return App{Paths: []string{c.app}} }
		if got := in.Decide(c.host, app); got.Tunnel != c.listed {
			t.Errorf("include: %s from %s: %+v", c.host, c.app, got)
		}
		if got := ex.Decide(c.host, app); got.Tunnel == c.listed {
			t.Errorf("exclude: %s from %s: %+v", c.host, c.app, got)
		}
	}
	unknown := func() App { return App{} }
	for _, s := range []*Set{in, ex} {
		if !s.Decide("other.org", unknown).Tunnel {
			t.Errorf("%s: unidentified app must be tunneled when app rules exist", s.mode)
		}
		for _, h := range []string{"127.0.0.1", "nas.local", "100.100.1.1", "h.x.ts.net"} {
			if s.Decide(h, func() App { return App{Paths: []string{"/usr/bin/listed"}} }).Tunnel {
				t.Errorf("%s: %s must be direct even for listed apps", s.mode, h)
			}
		}
	}
}

func TestNormalizeApp(t *testing.T) {
	for in, want := range map[string]string{
		"/Applications/Foo.app/": "/Applications/Foo.app", " firefox ": "firefox", "/usr//bin/x": "/usr/bin/x",
	} {
		if got, err := NormalizeApp(in); err != nil || got != want {
			t.Errorf("NormalizeApp(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "/", "bin/x", "a\nb"} {
		if got, err := NormalizeApp(in); err == nil {
			t.Errorf("NormalizeApp(%q) = %q; want error", in, got)
		}
	}
}

func TestDecide(t *testing.T) {
	for _, tt := range decideTests {
		s, err := Compile(tt.mode, tt.rules)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range tt.cases {
			if got := s.Decide(c.host, nil); got.Tunnel != c.tunnel {
				t.Errorf("%s: Decide(%q) = %+v; want tunnel=%v", tt.name, c.host, got, c.tunnel)
			}
		}
	}
}

func pacFunc(t *testing.T, s *Set) func(url, host string) string {
	t.Helper()
	vm := goja.New()
	if _, err := vm.RunString(string(s.PAC("127.0.0.1:1"))); err != nil {
		t.Fatal(err)
	}
	var find func(url, host string) string
	if err := vm.ExportTo(vm.Get("FindProxyForURL"), &find); err != nil {
		t.Fatal(err)
	}
	return find
}

// Without app and IP rules the PAC file must agree exactly with Decide: the
// browser acts on the former and the proxy on the latter.
func TestPACAgreesWithDecide(t *testing.T) {
	for _, tt := range decideTests {
		s, err := Compile(tt.mode, tt.rules)
		if err != nil {
			t.Fatal(err)
		}
		find := pacFunc(t, s)
		for _, c := range tt.cases {
			want := "DIRECT"
			if c.tunnel {
				want = "PROXY 127.0.0.1:1"
			}
			if got := find("https://"+c.host+"/", c.host); got != want {
				t.Errorf("%s: PAC(%q) = %q; want %q", tt.name, c.host, got, want)
			}
		}
	}
}

// With app or IP rules the PAC file may defer to the proxy, but must never send
// something direct that the proxy would have tunneled.
func TestPACNeverBypassesProxy(t *testing.T) {
	lists := []List{listWithAll, {Sites: listWithAll.Sites}, {Apps: listWithAll.Apps}}
	apps := [][]string{{"/usr/bin/listed"}, {"/usr/bin/other"}, nil}
	for _, mode := range []Mode{Include, Exclude} {
		for _, list := range lists {
			s, err := Compile(mode, list)
			if err != nil {
				t.Fatal(err)
			}
			find := pacFunc(t, s)
			hosts := []string{"8.8.8.8", "2606:4700::1", "www.example.com", "other.org"}
			for _, tt := range decideTests {
				for _, c := range tt.cases {
					hosts = append(hosts, c.host)
				}
			}
			for _, h := range hosts {
				for _, a := range apps {
					d := s.Decide(h, func() App { return App{Paths: a} })
					if d.Tunnel && find("https://"+h+"/", h) == "DIRECT" {
						t.Errorf("%s %v: PAC sends %q from %v direct; proxy says %+v", mode, list, h, a, d)
					}
				}
			}
		}
	}
}
