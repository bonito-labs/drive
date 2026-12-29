//go:build unix

package harness

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Options says how to run a server. Every field may be left empty.
type Options struct {
	Bin   string   // the binary, or Build
	Data  string   // data folder, or one inside Home that Close removes
	Home  string   // HOME and BONITO_HOME of the server, or a throwaway one
	Env   []string // extra KEY=value pairs
	Addr  string   // host:port to listen on, or a free one on this computer
	Args  []string // extra arguments to serve
	Ready time.Duration
}

// Server is a running bonito serve.
type Server struct {
	URL   string
	Token string // the first owner token
	Data  string

	opt  Options
	home *Home
	addr string

	mu   sync.Mutex
	proc *Proc
	logs []string // of earlier runs
}

// Start runs a server and waits until it answers.
func Start(ctx context.Context, opt Options) (*Server, error) {
	if opt.Ready == 0 {
		opt.Ready = 20 * time.Second
	}
	if opt.Bin == "" {
		bin, err := Build(ctx)
		if err != nil {
			return nil, err
		}
		opt.Bin = bin
	}
	s := &Server{opt: opt}
	var err error
	if opt.Home == "" {
		if s.home, err = NewHome(opt.Bin); err != nil {
			return nil, err
		}
	} else {
		s.home = &Home{Dir: opt.Home, Bonito: filepath.Join(opt.Home, "bonito-home"), Bin: opt.Bin, env: map[string]string{}}
	}
	for _, pair := range opt.Env {
		k, v, _ := strings.Cut(pair, "=")
		s.home.Setenv(k, v)
	}
	if s.Data = opt.Data; s.Data == "" {
		s.Data = filepath.Join(s.home.Dir, "data")
	}
	// Another process can take the port between choosing and binding it.
	for attempt := 0; ; attempt++ {
		if s.addr = opt.Addr; s.addr == "" {
			if s.addr, err = freeAddr(); err != nil {
				break
			}
		}
		s.URL = "http://" + s.addr
		if err = s.run(ctx); err == nil || attempt == 2 || !strings.Contains(err.Error(), "address already in use") {
			break
		}
	}
	if err == nil {
		// A server that starts on old data signs nobody in.
		s.Token = OwnerToken(s.home.Bonito, s.URL)
		if s.Token == "" && opt.Data == "" {
			err = fmt.Errorf("the server saved no owner token:\n%s", tail(s.Logs(), 30))
		}
	}
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// FreeAddr is a port on this computer that nothing uses now.
func FreeAddr() (string, error) { return freeAddr() }

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

func (s *Server) run(ctx context.Context) error {
	p, err := s.home.Start(append(ServeArgs(s.Data, s.addr), s.opt.Args...)...)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.proc != nil {
		s.logs = append(s.logs, s.proc.Stdout()+s.proc.Stderr())
	}
	s.proc = p
	s.mu.Unlock()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	ready, cancel := context.WithTimeout(ctx, s.opt.Ready)
	defer cancel()
	var connected atomic.Bool
	probe := httptrace.WithClientTrace(ready, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(probe, http.MethodGet, s.URL+ProbePath, nil)
	if err != nil {
		return errors.Join(err, p.Kill())
	}
	// Earlier runs may have reached "Serving" even if this one never bound a port.
	output := func() string { return tail(p.Stdout()+p.Stderr(), 30) }
	for {
		select {
		case <-p.Done():
			return fmt.Errorf("the server ended with status %d before it answered:\n%s", p.Exit(), output())
		case <-ready.Done():
			if err := ctx.Err(); err != nil {
				return errors.Join(err, p.Kill())
			}
			printed, before := output(), len(p.Stderr())
			p.Signal(syscall.SIGQUIT) // Go then prints what every goroutine waits for
			select {
			case <-p.Done():
			case <-time.After(5 * time.Second):
			}
			stop := p.Kill()
			waits := p.Stderr()
			waits = waits[min(before, len(waits)):]
			stage := "no connection"
			if connected.Load() {
				stage = "connected but received no HTTP response"
			}
			return errors.Join(fmt.Errorf("the server did not answer at %s within %s (%s):\n%s\n%s", s.URL, s.opt.Ready, stage, printed, waits[:min(len(waits), 32<<10)]), stop)
		case <-time.After(20 * time.Millisecond):
		}
		// Something else on the port must not count, so the process is
		// checked again after the answer.
		if response, err := client.Do(req); err == nil {
			response.Body.Close()
			select {
			case <-p.Done():
				continue
			case <-ready.Done():
				return errors.Join(fmt.Errorf("checking the server after it answered at %s: %w", s.URL, ready.Err()), p.Kill())
			case <-time.After(50 * time.Millisecond):
				return nil
			}
		}
	}
}

func (s *Server) current() *Proc {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proc
}

// PID is the running server's process id.
func (s *Server) PID() int { return s.current().PID() }

// Logs is everything the server printed, over all its runs.
func (s *Server) Logs() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := strings.Join(s.logs, "")
	if s.proc != nil {
		all += s.proc.Stdout() + s.proc.Stderr()
	}
	return all
}

// Stop shuts the server down gracefully.
func (s *Server) Stop() error { return s.current().Stop(10 * time.Second) }

// Kill ends the server at once, as a crash would.
func (s *Server) Kill() error { return s.current().Kill() }

// Restart runs the server again on the same port and data.
func (s *Server) Restart(ctx context.Context) error {
	if err := s.Stop(); err != nil {
		return err
	}
	return s.run(ctx)
}

// Close kills the server and removes its throwaway home.
func (s *Server) Close() error {
	if s.opt.Home == "" {
		return s.home.Cleanup()
	}
	if p := s.current(); p != nil {
		return p.Kill()
	}
	return nil
}
