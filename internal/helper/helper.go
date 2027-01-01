// Package helper catches the traffic of apps that ignore the proxy settings. It
// is optional, exists only on Linux, and needs root.
//
// The main process connects to the helper's socket and sends a [Policy]. The
// helper puts the listed programs of that user in control groups and marks their
// packets with nftables the way Tailscale marks its own. Tailscale's routing
// rules then send them out through the normal connection. When the main process
// disconnects, for any reason, all of that is undone, and everything uses the
// exit node again.
package helper

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Socket is where the helper listens.
const Socket = "/run/sluice/helper.sock"

// Policy is what the helper should do for a user.
type Policy struct {
	Mode rules.Mode `json:"mode"`
	// Rules holds the rules for whole apps and for IP addresses.
	Rules rules.List `json:"rules"`
	// Internal are subnets of the tailnet, which are left alone.
	Internal []netip.Prefix `json:"internal,omitempty"`
}

// NewPolicy returns what the helper should do for the rules in list, or nil if
// it would be of no use.
//
// Without the proxy nobody knows the name of a site. In Include mode the helper
// therefore only acts if no names are listed: otherwise a program that ignores
// the proxy could reach a listed site around the exit node.
func NewPolicy(mode rules.Mode, list rules.List, internal []netip.Prefix) *Policy {
	p := &Policy{Mode: mode, Rules: rules.List{}, Internal: internal}
	listed := false
	for _, r := range list {
		if r.Off {
			continue
		}
		_, isNet := rules.Network(r.Site)
		switch {
		case r.Site == "" || (isNet && r.App == ""):
			p.Rules = append(p.Rules, rules.Rule{Site: r.Site, App: r.App, Except: r.Except})
			listed = listed || !r.Except
		case mode == rules.Include && !r.Except:
			return nil
		}
	}
	if mode == rules.Exclude && !listed {
		return nil
	}
	return p
}

type reply struct {
	Error string `json:"error,omitempty"`
}

// Client is the main process's side.
type Client struct {
	Path string

	mu   sync.Mutex
	conn net.Conn
	cur  *Policy
	lost func()
}

// Available reports whether the helper is installed and running.
func (c *Client) Available() bool {
	_, err := os.Stat(c.Path)
	return err == nil
}

// OnLost sets a function to call when the helper goes away while it is in use.
func (c *Client) OnLost(fn func()) { c.lost = fn }

// Set makes the helper apply p. With nil, it undoes everything.
func (c *Client) Set(p *Policy) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if reflect.DeepEqual(p, c.cur) {
		return nil
	}
	if p == nil {
		c.close()
		return nil
	}
	// A new connection for every policy: the old one is undone first.
	c.close()
	conn, err := net.DialTimeout("unix", c.Path, 2*time.Second)
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	var r reply
	err = json.NewEncoder(conn).Encode(p)
	br := bufio.NewReader(conn)
	if err == nil {
		err = json.NewDecoder(br).Decode(&r)
	}
	if err == nil && r.Error != "" {
		err = errors.New(r.Error)
	}
	if err != nil {
		conn.Close()
		return err
	}
	conn.SetDeadline(time.Time{})
	c.conn, c.cur = conn, p
	go func() {
		conn.Read(make([]byte, 1)) // returns when either side closes
		c.mu.Lock()
		mine := c.conn == conn
		if mine {
			c.close()
		}
		c.mu.Unlock()
		if mine && c.lost != nil {
			c.lost()
		}
	}()
	return nil
}

func (c *Client) close() {
	if c.conn != nil {
		c.conn.Close()
	}
	c.conn, c.cur = nil, nil
}
