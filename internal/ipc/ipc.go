// Package ipc connects the settings window and the command line to the main
// sluice process over a unix socket in the config directory, which only the
// user can access.
package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/apps"
	"github.com/madrazaldi/sluice/internal/bypass"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sysproxy"
	"github.com/madrazaldi/sluice/internal/tailnet"
	"github.com/madrazaldi/sluice/internal/update"
)

// SocketName is the socket's name in the config directory.
const SocketName = "sluice.sock"

// State is everything a user interface shows.
type State struct {
	Rev     uint64 `json:"rev"` // changes whenever anything else does
	Version string `json:"version"`
	config.Config

	Tailscale tailnet.Status `json:"tailscale"`
	// PausedUntil is set while everything uses the exit node for a while.
	PausedUntil *time.Time `json:"paused_until,omitempty"`
	// Network is where the computer is. Untrusted is set if nothing bypasses
	// the exit node because of it.
	Network   bypass.Network `json:"network"`
	Untrusted bool           `json:"untrusted,omitempty"`
	// Idle is set if nothing is listed that would bypass the exit node.
	Idle bool `json:"idle,omitempty"`
	// Inspect is set while programs are asked to send everything through the
	// proxy, to see their connections.
	Inspect bool `json:"inspect,omitempty"`

	// Problem is why connections cannot go around the exit node, if they can't.
	Problem string `json:"problem,omitempty"`
	// Warnings are about things that work only in part.
	Warnings []Warning `json:"warnings,omitempty"`
	// SystemProxy describes what was done to the OS settings.
	SystemProxy SystemProxy `json:"system_proxy"`
	Helper      Helper      `json:"helper"`
	ProxyAddr   string      `json:"proxy_addr"`

	Verified  *Verification   `json:"verified,omitempty"`
	Update    *update.Release `json:"update,omitempty"`
	Autostart bool            `json:"autostart"`
}

// Warning is something the user should know, and what to do about it.
type Warning struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

// SystemProxy is the state of the OS proxy settings.
type SystemProxy struct {
	Managed bool              `json:"managed"` // sluice may change them
	Active  bool              `json:"active"`  // they point at sluice
	Error   string            `json:"error,omitempty"`
	Targets []sysproxy.Target `json:"targets,omitempty"` // network services or desktops
}

// Helper is the state of the root helper.
type Helper struct {
	Supported bool   `json:"supported"`
	Running   bool   `json:"running"` // it is installed
	Active    bool   `json:"active"`  // it catches the traffic of listed apps
	Error     string `json:"error,omitempty"`
}

// Verification compares the public addresses of both ways to the internet.
type Verification struct {
	Time   time.Time `json:"time"`
	Exit   Address   `json:"exit"`
	Direct Address   `json:"direct"`
}

// Address is how a server on the internet sees this computer.
type Address struct {
	IP      string `json:"ip,omitempty"`
	Country string `json:"country,omitempty"` // two letters
	Error   string `json:"error,omitempty"`
}

// Comparable reports whether both addresses are known and of the same family.
// The two families of one connection differ even if nothing is split.
func (v *Verification) Comparable() bool {
	a, err := netip.ParseAddr(v.Exit.IP)
	b, err2 := netip.ParseAddr(v.Direct.IP)
	return err == nil && err2 == nil && a.Unmap().Is4() == b.Unmap().Is4()
}

// OK reports whether the traffic really is split.
func (v *Verification) OK() bool { return v.Comparable() && v.Exit.IP != v.Direct.IP }

// List returns the rules of the active mode.
func (s *State) List() rules.List { return *s.Config.List(s.Mode) }

// Splitting reports whether traffic is being split right now.
func (s *State) Splitting() bool {
	return s.Enabled && s.Tailscale.Phase == tailnet.Active && s.PausedUntil == nil && !s.Untrusted && !s.Idle
}

// Health summarizes the state in one word.
type Health string

const (
	Waiting  Health = "waiting"  // there is nothing to split
	Active   Health = "active"   // set up, but not verified
	Verified Health = "verified" // both ways were seen to work
	Degraded Health = "degraded" // works only in part
	Broken   Health = "broken"
)

// Health returns how well splitting works.
func (s *State) Health() Health {
	switch {
	case s.Tailscale.Phase == tailnet.Unavailable:
		return Broken
	case !s.Splitting():
		return Waiting
	case s.Problem != "" || s.SystemProxy.Error != "":
		return Broken
	case s.Tailscale.Offline || len(s.Warnings) > 0 || (s.Verified != nil && !s.Verified.OK()):
		return Degraded
	case s.Verified != nil:
		return Verified
	}
	return Active
}

// Summary describes the state in a few words. ok is false if something needs
// the user's attention.
func (s *State) Summary() (text string, ok bool) {
	t := s.Tailscale
	switch {
	case t.Phase == tailnet.Unavailable:
		return "Tailscale is not running", false
	case !s.Enabled:
		return "Off", true
	case t.Phase == tailnet.Disconnected:
		return "Tailscale is disconnected", true
	case t.Phase == tailnet.NoExit:
		return "No exit node in use", true
	case s.PausedUntil != nil:
		return "Paused until " + s.PausedUntil.Local().Format("15:04"), true
	case s.Untrusted:
		return "Paused on an untrusted network", true
	case s.Problem != "":
		return "Cannot go around the exit node", false
	case s.SystemProxy.Error != "":
		return "System proxy could not be set", false
	case t.Offline:
		return "Exit node is not responding", false
	case s.Idle:
		return "Nothing listed yet", true
	}
	text = "Splitting · " + t.Place()
	switch s.Health() {
	case Degraded:
		return text + " · in part", false
	case Verified:
		return text + " · verified", true
	}
	return text, true
}

// Command changes the state. Op selects which other fields are used.
type Command struct {
	Op string `json:"op"`

	Enabled  bool             `json:"enabled,omitempty"`
	Mode     rules.Mode       `json:"mode,omitempty"`
	Rules    rules.List       `json:"rules,omitempty"`
	Old      *rules.Rule      `json:"old,omitempty"`
	Name     string           `json:"name,omitempty"`
	Minutes  int              `json:"minutes,omitempty"`
	Settings *config.Settings `json:"settings,omitempty"`
	Profiles []config.Profile `json:"profiles,omitempty"`
}

const (
	OpEnable = "enable" // Enabled
	OpMode   = "mode"   // Mode

	// These change the list of Mode.
	OpAdd         = "add"          // Rules; replaces those for the same traffic
	OpRemove      = "remove"       // Rules
	OpEdit        = "edit"         // Old, and Rules with its replacement
	OpGroup       = "group"        // Name, Enabled: switches the rules of a group
	OpRemoveGroup = "remove-group" // Name
	OpPreset      = "preset"       // Name: adds a ready-made group

	OpProfile       = "profile" // Name: activates a profile
	OpAddProfile    = "add-profile"
	OpRenameProfile = "rename-profile" // of the active one
	OpRemoveProfile = "remove-profile"
	OpImport        = "import" // Profiles; replaces those with the same names

	OpPause     = "pause"     // Minutes; 0 resumes
	OpInspect   = "inspect"   // Enabled
	OpConfigure = "configure" // Settings
	OpAutostart = "autostart" // Enabled
	OpVerify    = "verify"
	OpLaunch    = "launch"   // Name: the rule of an installed app, to go around the exit node
	OpSettings  = "settings" // open the settings window
	OpQuit      = "quit"
)

// Route explains what happens to a connection.
type Route struct {
	Host string `json:"host"`
	rules.Decision
	// Via says whether programs that follow the system proxy settings connect
	// through sluice, or by themselves.
	Proxied bool `json:"proxied"`
	// DependsOnApp is set if no app was given, but the answer varies.
	DependsOnApp bool   `json:"depends_on_app,omitempty"`
	DNS          string `json:"dns"`
	// The result of trying it.
	Tried   bool   `json:"tried,omitempty"`
	Address string `json:"address,omitempty"`
	Millis  int64  `json:"millis,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Check is a result of the diagnosis.
type Check struct {
	Name   string `json:"name"`
	Level  Level  `json:"level"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Level tells how bad something is.
type Level string

const (
	Good Level = "ok"
	Info Level = "info"
	Warn Level = "warning"
	Bad  Level = "problem"
)

// Apps are programs that the user can pick.
type Apps struct {
	Running   []string   `json:"running"` // app rules of programs using the network
	Installed []apps.App `json:"installed"`
}

// Client talks to the main process.
type Client struct{ hc *http.Client }

// NewClient returns a client for the process using the given socket.
func NewClient(socket string) *Client {
	return &Client{&http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://sluice"+path, body)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "connection refused") {
			return errors.New("sluice is not running")
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return errors.New(strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// State returns the current state once its Rev differs from rev, or after a
// while. Pass 0 to get it immediately.
func (c *Client) State(ctx context.Context, rev uint64) (s State, err error) {
	return s, c.call(ctx, "GET", fmt.Sprintf("/state?rev=%d", rev), nil, &s)
}

// Do runs a command and returns the resulting state.
func (c *Client) Do(cmd Command) (s State, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s, c.call(ctx, "POST", "/do", cmd, &s)
}

// Apps lists programs, as candidates for rules.
func (c *Client) Apps(ctx context.Context) (a Apps, err error) {
	return a, c.call(ctx, "GET", "/apps", nil, &a)
}

// Activity returns the latest connections, oldest first.
func (c *Client) Activity(ctx context.Context) (list []proxy.Entry, err error) {
	return list, c.call(ctx, "GET", "/activity", nil, &list)
}

// Test explains what happens to connections to target, a host or URL, from a
// program. If try is set, it makes one.
func (c *Client) Test(ctx context.Context, target, app string, try bool) (r Route, err error) {
	q := url.Values{"target": {target}, "app": {app}}
	if try {
		q.Set("try", "1")
	}
	return r, c.call(ctx, "GET", "/test?"+q.Encode(), nil, &r)
}

// Doctor looks for common problems.
func (c *Client) Doctor(ctx context.Context) (list []Check, err error) {
	return list, c.call(ctx, "GET", "/doctor", nil, &list)
}
