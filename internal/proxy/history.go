package proxy

import (
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Entry describes a connection, or an HTTP request, that the proxy handled.
type Entry struct {
	ID    uint64    `json:"id"`
	Time  time.Time `json:"time"`
	Host  string    `json:"host"`
	Port  string    `json:"port"`
	Proto string    `json:"proto"` // tcp, udp or http
	App   string    `json:"app,omitempty"`
	rules.Decision
	Error string `json:"error,omitempty"`
	Up    int64  `json:"up"` // bytes
	Down  int64  `json:"down"`
	Open  bool   `json:"open"`
}

const maxHistory = 500

// History remembers the latest connections, in memory only.
type History struct {
	mu   sync.Mutex
	off  bool
	next uint64
	list []*record
}

type record struct {
	h        *History
	e        Entry // guarded by h.mu
	up, down atomic.Int64
}

// Enable switches recording on or off. Switching it off forgets everything.
func (h *History) Enable(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.off = !on; h.off {
		h.list = nil
	}
}

// Entries returns what is remembered, oldest first.
func (h *History) Entries() []Entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Entry, len(h.list))
	for i, r := range h.list {
		out[i] = r.e
		out[i].Up, out[i].Down = r.up.Load(), r.down.Load()
	}
	return out
}

// Add records a connection that is being made. The result is usable, but not
// remembered, if recording is off.
func (h *History) Add(proto, host, port string, d rules.Decision, app func() rules.App) *record {
	r := &record{h: h, e: Entry{Time: time.Now(), Host: host, Port: port, Proto: proto, Decision: d, Open: true}}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.off {
		return r
	}
	h.next++
	r.e.ID = h.next
	if len(h.list) >= maxHistory {
		h.list = slices.Delete(h.list, 0, len(h.list)-maxHistory+1)
	}
	h.list = append(h.list, r)
	if app != nil {
		go func() { // identifying the program takes a moment
			if a := app(); len(a.Paths) > 0 {
				h.mu.Lock()
				r.e.App = a.Title()
				h.mu.Unlock()
			}
		}()
	}
	return r
}

// Close marks the connection as ended, by err if it is not nil.
func (r *record) Close(err error) {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	r.e.Open = false
	if err != nil && r.e.Error == "" {
		r.e.Error = err.Error()
	}
}

// Sent and Received count bytes.
func (r *record) Sent(n int)     { r.up.Add(int64(n)) }
func (r *record) Received(n int) { r.down.Add(int64(n)) }

// counter reports what is read from, or written to, a stream.
type counter struct {
	io.ReadCloser
	io.Writer
	count func(int)
}

func (c counter) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.count(n)
	return n, err
}

func (c counter) Write(b []byte) (int, error) {
	n, err := c.Writer.Write(b)
	c.count(n)
	return n, err
}
