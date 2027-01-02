package rules

import (
	"encoding/json"
	"strings"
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
		"https://www.example.com:8443/a?b": "example.com",
		"www.example.com":                  "example.com",
		"www.shop.example.com":             "shop.example.com",
		"*.www.example.com":                "*.www.example.com",
		"www.com":                          "www.com",
		"www.co.uk":                        "www.co.uk",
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
	bypass bool
}

var decideTests = []struct {
	name  string
	mode  Mode
	rules List
	cases []tc
}{
	{"include", Include, list([]string{"example.com", "*.subs.net", "=exact.org", "tailscale.com", "bücher.example"}, nil), []tc{
		{"example.com", false}, {"EXAMPLE.com.", false}, {"a.b.example.com", false},
		{"notexample.com", true}, {"example.com.evil.org", true},
		{"subs.net", true}, {"x.subs.net", false},
		{"exact.org", false}, {"www.exact.org", true},
		{"login.tailscale.com", false}, {"xn--bcher-kva.example", false},
		{"constructor.com", true}, {"__proto__.net", true},
		{"8.8.8.8", true}, {"2606:4700::1", true}, {"localhost", false},
	}},
	{"include empty", Include, List{}, []tc{{"example.com", true}}},
	{"exclude", Exclude, list([]string{"example.com", "*.subs.net", "=exact.org"}, nil), []tc{
		{"example.com", true}, {"www.example.com", true}, {"notexample.com", false},
		{"subs.net", false}, {"x.subs.net", true}, {"exact.org", true}, {"www.exact.org", false},
		{"anything.test.org", false}, {"constructor.com", false},
		// Left to the system.
		{"printer", false}, {"nas.local", false}, {"host.tailnet.ts.net", false}, {"a.home.arpa", false},
		// IP literals.
		{"8.8.8.8", false}, {"1.1.1.1", false}, {"99.255.0.1", false}, {"128.0.0.1", false}, {"172.32.0.1", false},
		{"127.0.0.1", false}, {"10.1.2.3", false}, {"172.16.0.1", false}, {"172.31.255.255", false},
		{"192.168.1.1", false}, {"169.254.1.1", false}, {"0.0.0.0", false}, {"224.0.0.251", false},
		{"100.64.0.1", false}, {"100.127.1.1", false}, {"100.128.0.1", false}, {"100.63.0.1", false},
		{"[2606:4700::1]", false}, {"2606:4700::1", false}, {"::1", false}, {"[::1]", false},
		{"fd7a:115c:a1e0::1", false}, {"fe80::1", false}, {"ff02::fb", false}, {"fec0::1", false},
		{"::ffff:10.0.0.1", false}, {"::ffff:8.8.8.8", false}, {"::ffff:a00:1", false}, {"::ffff:808:808", false},
	}},
}

var listWithAll = list([]string{"example.com", "8.8.8.0/24", "2606:4700::/32"}, []string{"/usr/bin/listed", "firefox", "/Applications/Foo.app"})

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
		if got := in.Decide(c.host, app); got.Bypass == c.listed {
			t.Errorf("include: %s from %s: %+v", c.host, c.app, got)
		}
		if got := ex.Decide(c.host, app); got.Bypass != c.listed {
			t.Errorf("exclude: %s from %s: %+v", c.host, c.app, got)
		}
	}
	unknown := func() App { return App{} }
	for _, s := range []*Set{in, ex} {
		if s.Decide("other.org", unknown).Bypass {
			t.Errorf("%s: unidentified app must not bypass the exit node when app rules exist", s.mode)
		}
		for _, h := range []string{"127.0.0.1", "nas.local", "100.100.1.1", "h.x.ts.net"} {
			if s.Decide(h, func() App { return App{Paths: []string{"/usr/bin/listed"}} }).Bypass {
				t.Errorf("%s: %s must be left to the system", s.mode, h)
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
			if got := s.Decide(c.host, nil); got.Bypass != c.bypass {
				t.Errorf("%s: Decide(%q) = %+v; want bypass=%v", tt.name, c.host, got, c.bypass)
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
			if c.bypass {
				want = "PROXY 127.0.0.1:1"
			}
			if got := find("https://"+c.host+"/", c.host); got != want {
				t.Errorf("%s: PAC(%q) = %q; want %q", tt.name, c.host, got, want)
			}
			if got := s.Proxied(c.host); got != c.bypass {
				t.Errorf("%s: Proxied(%q) = %v", tt.name, c.host, got)
			}
		}
	}
}

// With app or IP rules the PAC file may defer to the proxy, but must never keep
// something from it that should bypass the exit node.
func TestPACNeverSkipsProxy(t *testing.T) {
	lists := []List{listWithAll, listWithAll[:3], listWithAll[3:]}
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
					if d.Bypass && find("https://"+h+"/", h) == "DIRECT" {
						t.Errorf("%s %v: PAC sends %q from %v direct; proxy says %+v", mode, list, h, a, d)
					}
				}
			}
		}
	}
}

func list(sites, apps []string) (l List) {
	for _, s := range sites {
		l = append(l, Rule{Site: s})
	}
	for _, a := range apps {
		l = append(l, Rule{App: a})
	}
	return l
}

func parse(t *testing.T, texts ...string) (l List) {
	t.Helper()
	for _, x := range texts {
		r, err := ParseRule(x)
		if err != nil {
			t.Fatal(err)
		}
		l = append(l, r)
	}
	return l
}

// The most specific site decides, then a rule that names the app, then rules
// for whole apps. The PAC file must never skip the proxy when it is needed.
func TestPrecedence(t *testing.T) {
	l := parse(t,
		"@chrome", "!work.com", "vpn.work.com", "!*.example.com", "example.com",
		"youtube.com @firefox", "!music.youtube.com @firefox", "bank.com", "!@badapp",
		"8.8.0.0/16", "!8.8.4.0/24", "9.9.9.9 @firefox")
	for _, c := range []struct {
		host, app string
		listed    bool
	}{
		{"other.org", "/usr/bin/chrome", true},
		{"work.com", "/usr/bin/chrome", false},
		{"mail.work.com", "/usr/bin/chrome", false},
		{"vpn.work.com", "/usr/bin/other", true},
		{"example.com", "/usr/bin/other", true},
		{"www.example.com", "/usr/bin/chrome", false},
		{"www.youtube.com", "/usr/bin/firefox", true},
		{"www.youtube.com", "/usr/bin/other", false},
		{"www.youtube.com", "/usr/bin/chrome", true},
		{"music.youtube.com", "/usr/bin/firefox", false},
		{"other.org", "/usr/bin/firefox", false},
		{"bank.com", "/usr/bin/badapp", true},
		{"other.org", "/usr/bin/badapp", false},
		{"8.8.8.8", "/usr/bin/other", true},
		{"8.8.4.4", "/usr/bin/other", false},
		{"9.9.9.9", "/usr/bin/firefox", true},
		{"9.9.9.9", "/usr/bin/other", false},
	} {
		for _, mode := range []Mode{Include, Exclude} {
			s, err := Compile(mode, l)
			if err != nil {
				t.Fatal(err)
			}
			d := s.Decide(c.host, func() App { return App{Paths: []string{c.app}} })
			if d.Bypass != (c.listed == (mode == Exclude)) {
				t.Errorf("%s: %s from %s: %+v; want listed=%v", mode, c.host, c.app, d, c.listed)
			}
			if pac := pacFunc(t, s)("http://"+c.host, c.host) != "DIRECT"; pac != s.Proxied(c.host) {
				t.Errorf("%s: Proxied(%s) differs from the PAC file's %v", mode, c.host, pac)
			}
			if d.Bypass && !s.Proxied(c.host) {
				t.Errorf("%s: PAC skips the proxy for %s from %s", mode, c.host, c.app)
			}
		}
	}
	// Without app rules the PAC file decides exceptions alone, and equally.
	for _, mode := range []Mode{Include, Exclude} {
		s, _ := Compile(mode, parse(t, "example.com", "!www.example.com", "a.www.example.com", "!*.sub.org", "sub.org"))
		find := pacFunc(t, s)
		for _, h := range []string{"example.com", "www.example.com", "a.www.example.com", "b.www.example.com", "sub.org", "x.sub.org", "z.net"} {
			if got, want := find("http://"+h, h) != "DIRECT", s.Decide(h, nil).Bypass; got != want {
				t.Errorf("%s: PAC(%s) bypass=%v; want %v", mode, h, got, want)
			}
		}
	}
}

func TestOptions(t *testing.T) {
	s, _ := CompileWith(Include, nil, Options{Local: []string{"corp.example"}})
	if s.Decide("git.corp.example", nil).Bypass || pacFunc(t, s)("http://git.corp.example", "git.corp.example") != "DIRECT" {
		t.Error("the tailnet's own domains must be left to the system")
	}
	s, _ = CompileWith(Exclude, parse(t, "a.com"), Options{All: true})
	find := pacFunc(t, s)
	if find("", "other.org") == "DIRECT" || find("", "8.8.8.8") == "DIRECT" || find("", "nas.local") != "DIRECT" {
		t.Error("All must send everything but local names to the proxy")
	}
	for text, idle := range map[string]bool{"a.com": false, "!a.com": true, "@x": false, "a.com @x": false, "1.1.1.1": false} {
		if s, _ := Compile(Exclude, parse(t, text)); s.Idle() != idle {
			t.Errorf("Idle with %s: %v", text, !idle)
		}
	}
	off := parse(t, "a.com")
	off[0].Off = true
	if s, _ := Compile(Exclude, off); !s.Idle() || s.Decide("a.com", nil).Bypass {
		t.Error("a rule that is switched off was applied")
	}
	if s, _ := Compile(Include, nil); s.Idle() {
		t.Error("an empty Include list sends everything around the exit node")
	}
}

func TestListFormats(t *testing.T) {
	var l List
	old := `{"sites":["example.com"],"apps":["firefox"]}`
	if err := json.Unmarshal([]byte(old), &l); err != nil || len(l) != 2 || l[0].Site != "example.com" || l[1].App != "firefox" {
		t.Errorf("format of 0.1: %+v, %v", l, err)
	}
	b, _ := json.Marshal(l)
	var again List
	if err := json.Unmarshal(b, &again); err != nil || len(again) != 2 {
		t.Errorf("round trip: %s, %v", b, err)
	}
	got, err := ParseSites("a.com, b.com;c.com\n!www.a.com # comment\nhttps://a.com/x")
	if err != nil || len(got) != 4 || !got[3].Except {
		t.Errorf("ParseSites: %+v, %v", got, err)
	}
	for _, bad := range []string{"a.com nonsense", "a.com b.com @firefox"} {
		if _, err := ParseSites(bad); err == nil {
			t.Errorf("ParseSites accepted %q", bad)
		}
	}
	if got, err := ParseSites("https://example.com/@user https://other.com/x!@y"); err != nil || len(got) != 2 {
		t.Errorf("ParseSites with @ in an address: %+v, %v", got, err)
	}
	if g := (List{{Site: "a.com", Group: "Work"}, {Site: "b.com", Group: "work"}}).Groups(); len(g) != 1 {
		t.Errorf("groups: %v", g)
	}
	for text, want := range map[string]Rule{
		"!@/opt/My\u00a0App/x":     {App: "/opt/My\u00a0App/x", Except: true},
		"! a.com \t@/opt/A b @c/x": {Site: "a.com", App: "/opt/A b @c/x", Except: true},
		"  @/opt/My App/x":         {App: "/opt/My App/x"},
	} {
		if got, err := ParseSites(text); err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("ParseSites(%q) = %+v, %v", text, got, err)
		}
	}
	got, err = ParseSites("a.com\u0085@firefox, b.com\n@/Applications/My App.app")
	if err != nil || len(got) != 3 || got[0] != (Rule{Site: "a.com", App: "firefox"}) || got[2].App != "/Applications/My App.app" {
		t.Errorf("ParseSites with apps: %+v, %v", got, err)
	}
	for _, x := range []string{"!a.com", "@firefox", "a.com @/usr/bin/x y", "!@firefox"} {
		if r, err := ParseRule(x); err != nil || r.String() != x {
			t.Errorf("ParseRule(%q) = %q, %v", x, r, err)
		}
	}
}

func TestHints(t *testing.T) {
	for _, c := range []struct{ rule, rest, want string }{
		{"www.shop.com @x", "a.com", ""},
		{"a.example.com", "example.com", "already covered"},
		{"a.example.com", "b.example.com", ""},
		{"!a.example.com", "example.com", ""},
		{"!a.example.com", "other.com", "no effect"},
		{"!a.example.com", "@firefox", ""},
		{"!@firefox", "@/usr/bin/firefox", "contradicts"},
		{"!@firefox", "", "no effect"},
		{"8.8.8.8", "8.8.0.0/16", "already covered"},
		{"example.com", "=example.com", ""},
		{"=example.com", "example.com", "already covered"},
		{"*.example.com", "x.example.com", ""},
		{"*.example.com", "example.com", "already covered"},
		{"a.example.com", "*.example.com", "already covered"},
		{"example.com", "*.example.com", ""},
		{"notexample.com", "example.com", ""},
		{"8.8.0.0/16", "8.8.0.0/24", ""},
	} {
		l := parse(t, c.rule)
		if c.rest != "" {
			l = append(l, parse(t, c.rest)...)
		}
		if got := l.Hint(l[0]); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("Hint(%s with %s) = %q; want %q", c.rule, c.rest, got, c.want)
		}
	}
}
