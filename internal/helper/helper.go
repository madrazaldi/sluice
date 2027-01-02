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
	"encoding/json"
	"errors"
	"fmt"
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
// it would be of no use. The error says why it cannot do what the list says.
//
// The helper sees neither names nor, for a moment after a program has started,
// which one it is. It must not send anything around the exit node that the rules
// keep on it, so it leaves lists alone in which that could happen.
func NewPolicy(mode rules.Mode, list rules.List, internal []netip.Prefix) (*Policy, error) {
	p := &Policy{Mode: mode, Rules: rules.List{}, Internal: internal}
	listed, apps, except := false, false, ""
	for _, r := range list {
		if r.Off {
			continue
		}
		_, isNet := rules.Network(r.Site)
		whole := r.Site == "" || (isNet && r.App == "")
		if mode == rules.Include && !r.Except {
			if r.App != "" {
				return nil, errors.New("it cannot help in Include mode while apps are listed")
			}
			if !whole {
				return nil, errors.New("it cannot help in Include mode while sites are listed by name")
			}
		}
		if mode == rules.Exclude && r.Except && !whole {
			return nil, fmt.Errorf("it does not see the names of sites, so it cannot help while there are exceptions like %s", r)
		}
		if r.Site == "" && r.Except {
			except = r.String()
		}
		apps = apps || (r.App != "" && !r.Except && whole)
		if whole {
			p.Rules = append(p.Rules, rules.Rule{Site: r.Site, App: r.App, Except: r.Except})
			listed = listed || !r.Except
		}
	}
	if mode == rules.Exclude && !listed {
		return nil, nil
	}
	if mode == rules.Exclude && apps && except != "" {
		// A program that a listed one starts counts as listed until it is found.
		return nil, fmt.Errorf("it notices programs only after a moment, so it cannot help while apps are listed and there are exceptions like %s", except)
	}
	return p, nil
}

type reply struct {
	Error string `json:"error,omitempty"`
}

// ready is what the client sends once its old sockets are closed.
type ready struct{}

// Client is the main process's side.
type Client struct {
	Path string

	mu   sync.Mutex
	conn *net.UnixConn
	gone chan struct{} // closed once the helper has hung up
	cur  *Policy
	lost func()
	// swept is set once the sockets from before the exemption are closed.
	swept bool
}

// Available reports whether the helper is installed and running.
func (c *Client) Available() bool {
	_, err := os.Stat(c.Path)
	return err == nil
}

// OnLost sets a function to call when the helper goes away while it is in use.
func (c *Client) OnLost(fn func()) { c.lost = fn }

// Set makes the helper apply p. With nil, it undoes everything, and returns once
// that is done.
func (c *Client) Set(p *Policy) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if reflect.DeepEqual(p, c.cur) {
		return nil
	}
	if p == nil {
		return c.close()
	}
	// A new connection for every policy: the old one is undone first.
	c.close()
	dialed, err := net.DialTimeout("unix", c.Path, 2*time.Second)
	if err != nil {
		return err
	}
	conn := dialed.(*net.UnixConn)
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	dec := json.NewDecoder(conn)
	send := func(v any) error {
		if err := json.NewEncoder(conn).Encode(v); err != nil {
			return err
		}
		var r reply
		if err := dec.Decode(&r); err != nil {
			return err
		}
		if r.Error != "" {
			return errors.New(r.Error)
		}
		return nil
	}
	if err = send(p); err == nil && !c.swept {
		err = closeSockets()
		c.swept = err == nil
	}
	if err == nil {
		err = send(ready{})
	}
	if err != nil {
		conn.Close()
		return err
	}
	conn.SetDeadline(time.Time{})
	gone := make(chan struct{})
	c.conn, c.gone, c.cur = conn, gone, p
	go func() {
		conn.Read(make([]byte, 1)) // returns when the helper hangs up
		close(gone)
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

// close tells the helper to undo everything, and waits until it has.
func (c *Client) close() error {
	conn := c.conn
	c.conn, c.cur = nil, nil
	if conn == nil {
		return nil
	}
	defer conn.Close()
	conn.CloseWrite()
	select {
	case <-c.gone:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("it did not confirm that its packet rules are gone; see \"journalctl -u sluice-helper\"")
	}
}
