//go:build unix

package harness

import (
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Side names where bytes come from.
type Side int

const (
	FromClient Side = iota
	FromServer
)

// Proxy is a TCP proxy that can lose, delay and cut what passes through it.
type Proxy struct {
	URL string

	target   string
	listener net.Listener
	wg       sync.WaitGroup

	mu        sync.Mutex
	conns     map[*link]bool
	closed    bool
	cut       bool
	blackhole bool
	delay     time.Duration
	after     [2]int64 // bytes still to pass before a cut; -1 is off
	bytes     [2]int64
}

// link is one client connection and its connection to the server.
type link struct {
	client, server net.Conn
	once           sync.Once
	gone           chan struct{}
}

func (l *link) close(abort bool) {
	l.once.Do(func() {
		close(l.gone)
		for _, c := range []net.Conn{l.client, l.server} {
			if c == nil {
				continue
			}
			if tcp, ok := c.(*net.TCPConn); ok && abort {
				tcp.SetLinger(0)
			}
			c.Close()
		}
	})
}

// NewProxy listens on a free local port and forwards to target, a host:port or
// an http URL.
func NewProxy(target string) (*Proxy, error) {
	target = strings.TrimSuffix(strings.TrimPrefix(target, "http://"), "/")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{
		URL: "http://" + listener.Addr().String(), target: target, listener: listener,
		conns: map[*link]bool{}, after: [2]int64{-1, -1},
	}
	p.wg.Add(1)
	go p.accept()
	return p, nil
}

func (p *Proxy) accept() {
	defer p.wg.Done()
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		l := &link{client: client, gone: make(chan struct{})}
		p.mu.Lock()
		refuse, hole := p.cut || p.closed, p.blackhole
		if !refuse {
			p.conns[l] = true
		}
		p.mu.Unlock()
		switch {
		case refuse:
			l.close(true)
		case hole:
			// Held open and never answered until Heal, Cut or Close.
		default:
			p.wg.Add(1)
			go p.serve(l)
		}
	}
}

func (p *Proxy) serve(l *link) {
	defer p.wg.Done()
	server, err := net.DialTimeout("tcp", p.target, 5*time.Second)
	p.mu.Lock()
	// Cut or Close may have run while dialing.
	live := err == nil && p.conns[l]
	if live {
		l.server = server
	}
	p.mu.Unlock()
	if !live {
		if err == nil {
			server.Close()
		}
		p.drop(l, true)
		return
	}
	var both sync.WaitGroup
	both.Add(2)
	go func() { defer both.Done(); p.pipe(l, server, l.client, FromClient) }()
	go func() { defer both.Done(); p.pipe(l, l.client, server, FromServer) }()
	both.Wait()
	p.drop(l, false)
}

func (p *Proxy) drop(l *link, abort bool) {
	p.mu.Lock()
	delete(p.conns, l)
	p.mu.Unlock()
	l.close(abort)
}

type chunk struct {
	data []byte
	due  time.Time
}

// pipe copies one direction. Reading and writing are apart so that a delay
// holds bytes back without slowing the rate at which they flow.
func (p *Proxy) pipe(l *link, to, from net.Conn, side Side) {
	queue := make(chan chunk, 64)
	go func() {
		defer close(queue)
		for {
			buf := make([]byte, 32<<10)
			n, err := from.Read(buf)
			if n > 0 {
				p.mu.Lock()
				due := time.Now().Add(p.delay)
				p.mu.Unlock()
				select {
				case queue <- chunk{buf[:n], due}:
				case <-l.gone:
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					// A reset on one side resets the other.
					select {
					case queue <- chunk{}:
					case <-l.gone:
					}
				}
				return
			}
		}
	}()
	for {
		var c chunk
		var ok bool
		select {
		case c, ok = <-queue:
		case <-l.gone:
			return
		}
		if !ok {
			if tcp, isTCP := to.(*net.TCPConn); isTCP {
				tcp.CloseWrite()
			}
			return
		}
		if c.data == nil {
			l.close(true)
			return
		}
		select {
		case <-time.After(time.Until(c.due)):
		case <-l.gone:
			return
		}
		p.mu.Lock()
		if p.blackhole {
			p.mu.Unlock()
			<-l.gone
			return
		}
		data, cut := c.data, false
		if left := p.after[side]; left >= 0 {
			if int64(len(data)) > left {
				data, cut = data[:left], true
				p.after[side] = -1
			} else {
				p.after[side] = left - int64(len(data))
			}
		}
		p.bytes[side] += int64(len(data))
		p.mu.Unlock()
		if _, err := to.Write(data); err != nil {
			l.close(true)
			return
		}
		if cut {
			// An orderly close lets what was already sent arrive.
			l.close(false)
			return
		}
	}
}

func (p *Proxy) reset() {
	p.mu.Lock()
	conns := make([]*link, 0, len(p.conns))
	for l := range p.conns {
		conns = append(conns, l)
	}
	p.conns = map[*link]bool{}
	p.mu.Unlock()
	for _, l := range conns {
		l.close(true)
	}
}

// Cut drops every connection and refuses new ones until Heal.
func (p *Proxy) Cut() {
	p.mu.Lock()
	p.cut = true
	p.mu.Unlock()
	p.reset()
}

// Blackhole stops all traffic without closing anything: new connections are
// accepted and never answered, open ones carry nothing more.
func (p *Proxy) Blackhole() {
	p.mu.Lock()
	p.blackhole = true
	p.mu.Unlock()
}

// Heal undoes Cut, Blackhole, Delay and CutAfter. Connections that were
// blackholed are dropped, since bytes were lost on them.
func (p *Proxy) Heal() {
	p.mu.Lock()
	drop := p.blackhole
	p.mu.Unlock()
	if drop {
		p.reset()
	}
	p.mu.Lock()
	p.cut, p.blackhole, p.delay, p.after = false, false, 0, [2]int64{-1, -1}
	p.mu.Unlock()
}

// Delay holds every chunk for d, in each direction.
func (p *Proxy) Delay(d time.Duration) {
	p.mu.Lock()
	p.delay = d
	p.mu.Unlock()
}

// CutAfter lets n more bytes from a side through, then closes the connection
// that carried the next one. It fires once. CutAfter(FromServer, 0) loses a
// reply after the server has handled the request.
func (p *Proxy) CutAfter(side Side, n int64) {
	p.mu.Lock()
	p.after[side] = n
	p.mu.Unlock()
}

// Bytes is how much has been forwarded from a side.
func (p *Proxy) Bytes(side Side) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bytes[side]
}

// Close stops the proxy and waits for its goroutines.
func (p *Proxy) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	err := p.listener.Close()
	p.reset()
	p.wg.Wait()
	return err
}
