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
	"os"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tunnel"
)

// SocketName is the socket's name in the config directory.
const SocketName = "sluice.sock"

// Pages that help the user with the steps sluice cannot do itself.
const (
	MullvadHelpURL = "https://tailscale.com/kb/1258/mullvad-exit-nodes"
	MachinesURL    = "https://login.tailscale.com/admin/machines"
)

// State is everything a user interface shows.
type State struct {
	Rev       uint64            `json:"rev"` // changes whenever anything else does
	Enabled   bool              `json:"enabled"`
	Mode      rules.Mode        `json:"mode"`
	Include   rules.List        `json:"include"`
	Exclude   rules.List        `json:"exclude"`
	Exit      config.Exit       `json:"exit"`
	Locations []tunnel.Location `json:"locations"`
	Tunnel    tunnel.Status     `json:"tunnel"`
	// SystemProxy describes what was done to the OS settings.
	SystemProxy SystemProxy `json:"system_proxy"`
	ProxyAddr   string      `json:"proxy_addr"`
}

// SystemProxy is the state of the OS proxy settings.
type SystemProxy struct {
	Managed bool   `json:"managed"` // sluice may change them
	Active  bool   `json:"active"`  // they point at sluice
	Error   string `json:"error,omitempty"`
}

// List returns the rules of the active mode.
func (s *State) List() rules.List {
	if s.Mode == rules.Exclude {
		return s.Exclude
	}
	return s.Include
}

// Summary describes the state in a few words. ok is false if the user has to do
// something or traffic is blocked.
func (s *State) Summary() (text string, ok bool) {
	t := s.Tunnel
	switch t.Phase {
	case tunnel.NeedsLogin:
		return "Sign in to Tailscale", false
	case tunnel.NeedsApproval:
		return "Waiting for device approval", false
	case tunnel.NoMullvad:
		return "No Mullvad access", false
	case tunnel.NoExit:
		return "No server available in this location", false
	}
	if !s.Enabled {
		return "Off", true
	}
	switch {
	case t.Phase != tunnel.Connected:
		return "Connecting…", false
	case s.SystemProxy.Error != "":
		return "System proxy could not be set", false
	}
	return "Connected · " + t.City, true
}

// Command changes the state. Op selects which other fields are used.
type Command struct {
	Op string `json:"op"`

	Enabled bool        `json:"enabled,omitempty"` // OpEnable
	Mode    rules.Mode  `json:"mode,omitempty"`    // OpMode, OpAdd, OpRemove
	Exit    config.Exit `json:"exit,omitzero"`     // OpExit
	Kind    string      `json:"kind,omitempty"`    // OpAdd, OpRemove
	Value   string      `json:"value,omitempty"`   // OpAdd, OpRemove
}

const (
	OpEnable   = "enable"
	OpMode     = "mode"
	OpExit     = "exit"
	OpAdd      = "add"
	OpRemove   = "remove"
	OpSettings = "settings" // open the settings window
	OpQuit     = "quit"

	KindSite = "site"
	KindApp  = "app"
)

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

// Apps lists programs that are using the network, as candidates for rules.
func (c *Client) Apps(ctx context.Context) (apps []string, err error) {
	return apps, c.call(ctx, "GET", "/apps", nil, &apps)
}
