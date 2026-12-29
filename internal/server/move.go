package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/store"
)

// Step is called at each point of a move, for tests that stop the process there.
var Step func(name string)

func step(name string) {
	if Step != nil {
		Step(name)
	}
}

// Pending is a move that this server has begun.
type Pending struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Token       string `json:"token,omitempty"` // of the new server's owner, until it leads
	Done        bool   `json:"done,omitempty"`  // the new server has answered that it leads
}

// MoveRequest is what the sign-in link of the new server says.
type MoveRequest struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Code        string `json:"code"`
}

// MoveProgress is a line of a move that runs.
type MoveProgress struct {
	Stage   string        `json:"stage,omitempty"` // "copying", "stopped", "moved", "done"
	Rounds  int           `json:"rounds,omitempty"`
	Bytes   int64         `json:"bytes,omitempty"`   // of the last round
	Behind  int           `json:"behind,omitempty"`  // large blocks still to send
	Stopped time.Duration `json:"stopped,omitempty"` // how long nothing could be written
	Error   string        `json:"error,omitempty"`
	Moved   bool          `json:"moved,omitempty"` // this server does not lead any more
}

func secureURL(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && loopback(u.Hostname())
}

func (s *Server) pendingMove() (Pending, error) {
	var p Pending
	err := readJSON(s.path(moveFile), &p)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return p, err
}

// move moves this server to the one the request names. s.turn is held.
func (s *Server) move(ctx context.Context, req MoveRequest, tell func(MoveProgress)) error {
	st := s.store()
	now := s.role.Load()
	if st == nil || now.kind == Follower {
		return api.Errorf(api.CodeInvalid, "This server holds a copy, so it cannot move.")
	}
	if !secureURL(req.URL) {
		return api.Errorf(api.CodeInvalid, "A move only goes to an https:// address, or to this computer.")
	}
	to := store.MovedTo{URL: req.URL, Fingerprint: req.Fingerprint}
	if now.kind == Moved {
		if now.moved.URL != req.URL {
			return api.Errorf(api.CodeExists, "This server has moved to %s already.", now.moved.URL)
		}
		to.Fingerprint = now.moved.Fingerprint
	}
	pending, err := s.pendingMove()
	if err != nil {
		return err
	}
	cfg := client.Config{URL: to.URL, Fingerprint: to.Fingerprint, Token: pending.Token}
	if pending.URL != to.URL || pending.Token == "" {
		if now.kind == Moved {
			return api.Errorf(api.CodeExists, "This server has moved to %s already.", now.moved.URL)
		}
		host, _ := os.Hostname()
		made, err := client.Redeem(ctx, client.Config{URL: to.URL, Fingerprint: to.Fingerprint}, req.Code, "Move from "+host)
		if err != nil {
			return err
		}
		cfg.Token = made.Secret
		if err := writeJSONFile(s.path(moveFile), Pending{URL: to.URL, Fingerprint: to.Fingerprint, Token: made.Secret}); err != nil {
			return err
		}
	}
	return s.handOver(ctx, st, cfg, to, tell)
}

// handOver copies to the new server and tells it to lead. It can be called
// again until it succeeds.
func (s *Server) handOver(ctx context.Context, st *store.Store, cfg client.Config, to store.MovedTo, tell func(MoveProgress)) error {
	conn, err := client.DialCopy(ctx, cfg, "/v1/copy/move", http.Header{serverID: {s.id}})
	if err != nil {
		return err
	}
	var frozen time.Time
	var stopped time.Duration
	var last store.CopyState
	c := st.NewCopy(conn, store.CopyOptions{
		Move: true, Gap: 100 * time.Millisecond,
		State: func(state store.CopyState) {
			behind, _ := st.BlocksAfter(context.Background(), state.Through)
			last = state
			tell(MoveProgress{Stage: "copying", Rounds: state.Rounds, Bytes: state.Bytes, Behind: behind})
		},
		Step: func(name string) {
			step(name)
			switch name {
			case "frozen":
				frozen = time.Now()
				tell(MoveProgress{Stage: "stopped", Rounds: last.Rounds})
			case "moved":
				// Nothing more is answered from here.
				s.swap(s.movedRole(st, to))
				tell(MoveProgress{Stage: "moved", Moved: true})
			case "led":
				if !frozen.IsZero() {
					stopped = time.Since(frozen)
				}
			}
		},
	})
	run, cancel := context.WithCancel(s.life)
	ran := make(chan error, 1)
	go func() { ran <- c.Run(run) }()
	err = st.HandOver(ctx, c, to)
	if err != nil {
		cancel()
	}
	runErr := <-ran
	cancel()
	moved, e := st.Moved(context.Background())
	if e != nil {
		return errors.Join(err, e)
	}
	if err == nil {
		if e := writeJSONFile(s.path(moveFile), Pending{URL: to.URL, Fingerprint: to.Fingerprint, Done: true}); e != nil {
			return e
		}
		tell(MoveProgress{Stage: "done", Stopped: stopped, Moved: true})
		return nil
	}
	// Why the connection ended says more than that it did.
	var refused *store.CopyRefused
	if errors.As(runErr, &refused) {
		err = api.Errorf(api.CodeExists, "The new server did not take it: %s", refused.Reason)
	} else if runErr != nil && !errors.Is(runErr, context.Canceled) {
		err = fmt.Errorf("%w: %v", err, runErr)
	}
	if moved != nil && s.Role() == Leader {
		s.swap(s.movedRole(st, to))
	}
	return err
}

// retell goes on with a move that the new server has not answered. s.turn is held.
func (s *Server) retell() {
	s.telling.halt()
	now := s.role.Load()
	p, err := s.pendingMove()
	if err != nil || p.Done || p.Token == "" || p.URL != now.moved.URL {
		return
	}
	st := s.store()
	s.telling = s.work(func(ctx context.Context) {
		wait := time.Second
		for pause(ctx, wait) {
			wait = min(2*wait, maxRedial)
			if !s.turn.TryLock() {
				continue
			}
			err := errors.New("done")
			if p, e := s.pendingMove(); e == nil && !p.Done && p.Token != "" {
				cfg := client.Config{URL: p.URL, Fingerprint: p.Fingerprint, Token: p.Token}
				err = s.handOver(ctx, st, cfg, store.MovedTo{URL: p.URL, Fingerprint: p.Fingerprint}, func(MoveProgress) {})
			} else {
				err = nil
			}
			s.turn.Unlock()
			if err == nil {
				return
			}
			s.log().Info("the new server has not answered yet", "error", err)
		}
	})
}

// undoMove lets this server lead again. s.turn is held, and s.telling halted.
func (s *Server) undoMove(ctx context.Context) error {
	st, now := s.store(), s.role.Load()
	if now.kind != Moved || st == nil {
		return api.Errorf(api.CodeInvalid, "This server has not moved.")
	}
	p, err := s.pendingMove()
	if err != nil {
		return err
	}
	// Quiet while the folder is opened again.
	s.swap(s.followerRole(true, "")).retire()
	s.setStore(nil)
	err = st.Close()
	err = errors.Join(err, store.TakeBack(ctx, s.cfg.Data, p.Done))
	next, openErr := store.Open(s.cfg.Data, s.options(false))
	if openErr != nil {
		return errors.Join(err, openErr)
	}
	s.setStore(next)
	s.swap(s.leaderRole(next))
	if err == nil {
		err = removeFile(s.path(moveFile))
	}
	return err
}
