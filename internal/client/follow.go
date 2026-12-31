package client

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// movePatience is how long a request outlasts a move, which stops writing for
// at most two minutes.
const movePatience = 150 * time.Second

// target is where requests go now.
type target struct {
	base, host, fingerprint string
	http                    atomic.Pointer[http.Client]
	secure                  bool // the server there showed that it is the one meant
}

// movement follows a server to where it moved. Every drive of one account
// shares it.
type movement struct {
	to     atomic.Pointer[target]
	custom *http.Client
	save   func(url, fingerprint string)

	mu      sync.Mutex
	left    map[string]bool // addresses that moved away
	pending *api.Move       // to be saved once it answers
	unsaved atomic.Bool
}

func (c *conn) host() string { return c.to.Load().host }

func loop() error {
	return api.Errorf(api.CodeUnavailable, "Two servers say that the other one is where to go. Ask whoever runs them for the right address, then run bonito use with it.")
}

// follow goes where the server at from says it went. The token goes there next,
// so only a server that was reached securely is believed, and only over https or
// on this computer.
func (c *conn) follow(from *target, refusal *api.Error) error {
	m := refusal.Moved
	if m == nil || !from.secure {
		return refusal
	}
	u, err := url.Parse(strings.TrimRight(m.URL, "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Scheme != "https" && (u.Scheme != "http" || !onThisComputer(u.Hostname())) {
		return api.Errorf(api.CodeUnavailable, "The server says it has moved to an address that is not encrypted or makes no sense, so nothing was sent there.")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.to.Load() != from {
		return nil // another call was told first
	}
	base := u.String()
	if base == from.base || c.left[base] {
		return loop()
	}
	client, err := httpClient(c.custom, m.Fingerprint)
	if err != nil {
		return err
	}
	if c.left == nil {
		c.left = map[string]bool{}
	}
	c.left[from.base] = true
	c.pending = &api.Move{URL: base, Fingerprint: m.Fingerprint}
	c.unsaved.Store(true)
	to := &target{base: base, host: u.Host, fingerprint: m.Fingerprint, secure: true}
	to.http.Store(client)
	c.to.Store(to)
	return nil
}

// arrived saves the new address after the server there has answered.
func (c *conn) arrived() {
	if !c.unsaved.Load() {
		return
	}
	c.mu.Lock()
	m := c.pending
	c.pending = nil
	c.unsaved.Store(false)
	c.mu.Unlock()
	if m != nil && c.save != nil {
		c.save(m.URL, m.Fingerprint)
	}
}
