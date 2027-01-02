package app

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/proc"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/sysproxy"
	"github.com/madrazaldi/sluice/internal/tailnet"
)

// traceURL answers with the address and country that a request came from.
const traceURL = "https://one.one.one.one/cdn-cgi/trace"

// traceURL4 is the same server, reached over IPv4.
const traceURL4 = "https://1.1.1.1/cdn-cgi/trace"

// verify asks a server on the internet where connections of both kinds come
// from.
func (a *App) verify() *ipc.Verification {
	a.mu.Lock()
	before := a.state
	a.mu.Unlock()
	ask := func(url string) *ipc.Verification {
		v := &ipc.Verification{}
		var wg sync.WaitGroup
		wg.Go(func() { v.Exit = address(a.proxy.System, url) })
		wg.Go(func() { v.Direct = address(a.proxy.Bypass, url) })
		wg.Wait()
		return v
	}
	v := ask(traceURL)
	if v.Exit.IP != "" && v.Direct.IP != "" && !v.Comparable() {
		// An IPv4 and an IPv6 address always differ.
		if again := ask(traceURL4); again.Exit.IP != "" && again.Direct.IP != "" {
			v = again
		}
	}
	v.Time = time.Now()
	a.update(func(s *ipc.State) {
		if s.Network != before.Network || s.Tailscale.Phase != before.Tailscale.Phase || s.Tailscale.Exit != before.Tailscale.Exit {
			const changed = "the network or the exit node changed during the check"
			v = &ipc.Verification{Time: v.Time, Exit: ipc.Address{Error: changed}, Direct: ipc.Address{Error: changed}}
			s.Verified = nil
			return
		}
		s.Verified = v
	})
	return v
}

func address(dial proxy.DialFunc, url string) (out ipc.Address) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fail := func(err error) ipc.Address { return ipc.Address{Error: reason(err)} }
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fail(err)
	}
	tr := &http.Transport{DialContext: dial, DisableKeepAlives: true}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 64<<10))
	for sc.Scan() {
		switch k, v, _ := strings.Cut(sc.Text(), "="); k {
		case "ip":
			out.IP = v
		case "loc":
			out.Country = v
		}
	}
	if net.ParseIP(out.IP) == nil {
		return fail(fmt.Errorf("unexpected answer (%s)", resp.Status))
	}
	return out
}

func reason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "no answer"
	}
	return err.Error()
}

// Test explains what happens to connections to target, a host or URL, from a
// program. If try is set, it makes one.
func (a *App) Test(ctx context.Context, target, app string, try bool) (ipc.Route, error) {
	host, port, err := split(target)
	if err != nil {
		return ipc.Route{}, err
	}
	a.applyMu.Lock()
	set := a.set
	a.applyMu.Unlock()
	a.mu.Lock()
	engaged := a.state.SystemProxy.Active
	a.mu.Unlock()
	r := ipc.Route{Host: host}
	r.Decision = a.proxy.Decide(host, func() rules.App {
		if app == "" {
			r.DependsOnApp = true
			return rules.App{}
		}
		return program(app)
	})
	// Without rules in effect the PAC file says DIRECT to everything.
	r.Proxied = set != nil && engaged && set.Proxied(host)
	r.DNS = "the system's"
	dial := a.proxy.System
	if r.Bypass {
		dial = a.proxy.Bypass
		if _, dns, _, err := a.bypass.Info(); err == nil && len(dns) > 0 {
			r.DNS = strings.Join(dns, ", ")
		}
	} else if set != nil {
		r.DNS = "the system's, through Tailscale"
	}
	if !try {
		return r, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := time.Now()
	r.Tried = true
	c, err := dial(ctx, "tcp", net.JoinHostPort(host, port))
	r.Millis = time.Since(start).Milliseconds()
	if err != nil {
		r.Error = reason(err)
		return r, nil
	}
	defer c.Close()
	r.Address = c.RemoteAddr().String()
	return r, nil
}

// split takes apart what a user may enter as the target of a connection.
func split(target string) (host, port string, err error) {
	target = strings.TrimSpace(target)
	port = "443"
	if scheme, rest, ok := strings.Cut(target, "://"); ok {
		u, err := url.Parse(strings.ToLower(scheme) + "://" + rest)
		if err != nil || u.Hostname() == "" {
			return "", "", fmt.Errorf("%q is not a site", target)
		}
		if u.Scheme == "http" {
			port = "80"
		}
		host, port = u.Hostname(), cmp.Or(u.Port(), port)
	} else {
		host, _, _ = strings.Cut(target, "/")
		if h, p, err := net.SplitHostPort(host); err == nil {
			host, port = h, p
		}
	}
	host = rules.CanonicalHost(host)
	if host == "" || strings.ContainsAny(host, " \t@") {
		return "", "", fmt.Errorf("%q is not a site", target)
	}
	return host, port, nil
}

// program returns the app that a user may mean by a path or just a name.
func program(app string) rules.App {
	paths := []string{app}
	if !strings.ContainsRune(app, filepath.Separator) {
		for _, p := range proc.Running() {
			if strings.EqualFold(rules.AppName(p), app) {
				paths = append(paths, p)
			}
		}
	}
	return rules.App{Paths: paths, Name: app}
}

// Doctor looks for common problems.
func (a *App) Doctor(ctx context.Context) []ipc.Check {
	s := a.State(ctx, 0)
	var out []ipc.Check
	add := func(name string, l ipc.Level, detail, fix string) {
		out = append(out, ipc.Check{Name: name, Level: l, Detail: detail, Fix: fix})
	}

	switch t := s.Tailscale; {
	case t.Phase == tailnet.Unavailable:
		add("Tailscale", ipc.Bad, cmp.Or(t.Error, "not running"), "Install or start Tailscale")
	case t.Error != "":
		add("Tailscale", ipc.Warn, t.Error, "")
	default:
		add("Tailscale", ipc.Good, "running", "")
	}
	switch t := s.Tailscale; {
	case t.OffersExit && t.Phase == tailnet.NoExit:
		add("Exit node", ipc.Info, "this computer offers itself as an exit node, so it cannot use one", "")
	case t.Phase != tailnet.Active:
		add("Exit node", ipc.Info, "not in use, so there is nothing to split", "Choose one in Tailscale")
	case t.Offline:
		add("Exit node", ipc.Bad, t.Exit+" is not responding", "Choose another one in Tailscale")
	default:
		add("Exit node", ipc.Good, strings.TrimSuffix(t.Exit+" · "+t.Place(), " · "+t.Exit), "")
	}
	if s.Tailscale.NoLAN {
		add("Local network", ipc.Warn, "cut off by the exit node", "tailscale set --exit-node-allow-lan-access")
	}

	iface, dns, ipv6, err := a.bypass.Info()
	if err != nil {
		add("Normal connection", ipc.Bad, err.Error(), "")
	} else {
		protocols := "IPv4 only"
		if ipv6 {
			protocols = "IPv4 and IPv6"
		}
		add("Normal connection", ipc.Good, iface+", "+protocols, "")
		if err := a.bypass.Check(); err != nil {
			add("Going around", ipc.Bad, err.Error(), "")
		}
		if len(dns) == 0 {
			add("DNS", ipc.Warn, "no servers known for the normal connection", "Choose some in the settings")
		} else if a.bypass.DNSFellBack() {
			add("DNS", ipc.Warn, strings.Join(dns, ", ")+" did not answer", "Choose others in the settings")
		} else {
			add("DNS", ipc.Good, strings.Join(dns, ", "), "")
		}
	}
	if err == nil && s.Tailscale.Phase == tailnet.Active {
		switch v := a.verify(); {
		case v.OK():
			add("Addresses", ipc.Good, fmt.Sprintf("exit node %s (%s), normal %s (%s)", v.Exit.IP, v.Exit.Country, v.Direct.IP, v.Direct.Country), "")
		case v.Exit.Error != "":
			add("Addresses", ipc.Bad, "through the exit node: "+v.Exit.Error, "")
		case v.Direct.Error != "":
			add("Addresses", ipc.Bad, "around the exit node: "+v.Direct.Error, "")
		default:
			add("Addresses", ipc.Bad, "both ways have the address "+v.Exit.IP, "")
		}
	}

	switch sp := s.SystemProxy; {
	case sp.Error != "":
		add("System proxy", ipc.Bad, sp.Error, "")
	case !sp.Managed:
		add("System proxy", ipc.Info, "left alone, as set", "Point apps at "+s.ProxyAddr)
	case sp.Active:
		var names []string
		level := ipc.Good
		for _, t := range sp.Targets {
			name := t.Name
			if t.Error != "" {
				level, name = ipc.Warn, name+" ("+t.Error+")"
			}
			names = append(names, name)
		}
		add("System proxy", level, "set for "+strings.Join(names, ", "), "")
	case len(sysproxy.Supported()) == 0:
		add("System proxy", ipc.Warn, "this desktop has no settings that sluice knows", "eval \"$(sluice env)\" sets it for a shell or session")
	default:
		add("System proxy", ipc.Info, "not needed right now", "")
	}
	switch h := s.Helper; {
	case !h.Supported:
	case h.Error != "":
		add("Helper", ipc.Warn, h.Error, "")
	case h.Active:
		add("Helper", ipc.Good, "catches apps that ignore the proxy settings", "")
	case h.Running:
		add("Helper", ipc.Info, "installed; not needed right now", "")
	default:
		add("Helper", ipc.Info, "not installed (optional)", "sudo sluice helper install")
	}
	if sandbox.Supported {
		if why := sandboxProblem(); why != "" {
			add("sluice run", ipc.Warn, why, "See the README about unprivileged user namespaces")
		} else {
			add("sluice run", ipc.Good, "covers all traffic of a program", "")
		}
	}
	for _, w := range s.Warnings {
		if strings.Contains(w.Title, "ignore the proxy") {
			add("Apps", ipc.Warn, w.Title, w.Text)
		}
	}
	return out
}
