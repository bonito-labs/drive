package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/store"
)

// localKey is a file in the data folder. Whoever can read it could read all of
// the data anyway, so it is what says a command runs on the server's computer.
const localKey = "local.key"

// State is what bonito status shows of the server on this computer.
type State struct {
	Role      string        `json:"role"`
	URL       string        `json:"url"` // where others reach it
	Followers []FollowerRow `json:"followers,omitempty"`

	Relay           bool `json:"relay,omitempty"` // configured, even when sharing is off
	RelayConnected  bool `json:"relay_connected,omitempty"`
	RelayPending    bool `json:"relay_pending,omitempty"`
	RelayRemembered bool `json:"relay_remembered,omitempty"`

	// Of a follower.
	From      string              `json:"from,omitempty"`
	Copy      *store.ReplicaState `json:"copy,omitempty"`
	Behind    float64             `json:"behind,omitempty"` // seconds since the last round
	Following *followState        `json:"following,omitempty"`

	// Of one that shares its data with the owner's other computers.
	Cloud *cloud.State `json:"cloud,omitempty"`

	// Of a server that moved.
	Moved   *api.Move       `json:"moved,omitempty"`
	Told    bool            `json:"told,omitempty"` // the new server has answered that it leads
	NotCome []store.Waiting `json:"not_come,omitempty"`
}

// FollowerRow is one follower as its leader sees it.
type FollowerRow struct {
	store.CopyKey
	Connected bool `json:"connected"`
	// Seconds since the follower applied a round, and the large blocks it lacks.
	Behind float64 `json:"behind,omitempty"`
	Blocks int     `json:"blocks"`
}

// FollowLine is what bonito follow add prints.
type FollowLine struct {
	Link    string    `json:"link"`
	Expires time.Time `json:"expires"`
}

func (s *Server) writeLocalKey() error {
	if _, err := os.Stat(s.path(localKey)); err == nil {
		return nil
	}
	return writeSecret(s.path(localKey), []byte(rand.Text()+rand.Text()))
}

// onlyHere refuses whatever did not come straight from this computer with the key.
func (s *Server) onlyHere(r *http.Request) error {
	ip, err := netip.ParseAddr(peer(r))
	key, keyErr := os.ReadFile(s.path(localKey))
	if err != nil || !ip.Unmap().IsLoopback() || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" ||
		keyErr != nil || len(key) == 0 || subtle.ConstantTimeCompare([]byte(bearer(r)), key) != 1 {
		return api.Errorf(api.CodeForbidden, "Only a command on the server's own computer can do this.")
	}
	return nil
}

func (s *Server) local(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	err := s.onlyHere(r)
	if err == nil {
		err = s.localRoute(w, r, strings.TrimPrefix(r.URL.Path, "/v1/local/"))
	}
	if err != nil {
		writeError(w, r, err)
	}
}

func (s *Server) localRoute(w http.ResponseWriter, r *http.Request, what string) error {
	ctx := r.Context()
	if r.Method == http.MethodGet && what == "state" {
		late := false
		if r.URL.Query().Has("look") {
			if caught := s.catchUp(); caught != nil {
				select {
				case <-caught:
				case <-time.After(lookWait):
					late = true
				}
			}
		}
		state, err := s.state(ctx)
		if state.Cloud != nil {
			state.Cloud.Late = late
		}
		return reply(w, state, err)
	}
	if r.Method != http.MethodPost {
		return api.Errorf(api.CodeNotFound, "This server has no such address.")
	}
	if what == "admin" {
		if s.cfg.Cloud == nil {
			return api.Errorf(api.CodeInvalid, "This server keeps its data on this computer alone, so the admin commands work on its folder and not through it.")
		}
		return s.admin(w, r)
	}
	var body struct {
		MoveRequest
		ID        string `json:"id"`
		Name      string `json:"name"`
		EndAgents bool   `json:"end_agents"`
		Share     bool   `json:"share"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	if !s.turn.TryLock() {
		return api.Errorf(api.CodeUnavailable, "The server is changing what it does. Try again in a moment.")
	}
	defer s.turn.Unlock()
	st, now := s.store(), s.role.Load()
	leader := func() error {
		if now.kind != Leader {
			return api.Errorf(api.CodeInvalid, "This server does not lead. See bonito status.")
		}
		if s.cfg.Cloud != nil {
			return api.Errorf(api.CodeInvalid, "This computer shares its drives through cloud storage, so they cannot also be copied or moved to another server. To make it an ordinary server first: bonito cloud disconnect")
		}
		return nil
	}
	follower := func() error {
		if now.kind != Follower || s.replica == nil {
			return api.Errorf(api.CodeInvalid, "This server does not follow another one.")
		}
		return nil
	}
	switch what {
	case "follow/add":
		if err := leader(); err != nil {
			return err
		}
		if body.Share && !s.Shared() {
			if _, err := s.Share(ctx, true); err != nil {
				return err
			}
		}
		p, err := s.sharedLinkPlace()
		if err != nil {
			return err
		}
		code, expires, err := st.NewCopyCode(ctx)
		if err != nil {
			return err
		}
		return reply(w, FollowLine{p.link("follow", code), expires}, nil)
	case "follow/remove":
		if err := leader(); err != nil {
			return err
		}
		if err := st.RemoveCopyKey(ctx, body.ID); err != nil {
			return err
		}
		s.dropCopies(body.ID)
		return done(w, nil)
	case "follow/this":
		if err := leader(); err != nil {
			return err
		}
		if !secureURL(body.URL) {
			return api.Errorf(api.CodeInvalid, "A copy only comes over https://, or from this computer.")
		}
		if fresh, err := st.Fresh(ctx); err != nil || !fresh {
			return errors.Join(err, errNotFresh)
		}
		secret, err := client.JoinCopy(ctx, client.Config{URL: body.URL, Fingerprint: body.Fingerprint}, body.Code, body.Name)
		if err != nil {
			return err
		}
		if err := s.becomeFollower(ctx, false, body.URL, func() error {
			return errors.Join(removeFile(s.path(movedHereFile)), writeJSONFile(s.path(followFromFile), followFrom{body.URL, body.Fingerprint, secret}))
		}); err != nil {
			return err
		}
		s.dialing = s.work(s.follow)
		return done(w, nil)
	case "takeover":
		if err := follower(); err != nil {
			return err
		}
		if !s.replica.State().Whole {
			return api.Errorf(api.CodeInvalid, "The copy is not complete, so it cannot take over.")
		}
		s.dialing.halt()
		s.receiving.halt()
		share, err := s.setting(ctx, shareSetting)
		if err != nil {
			return err
		}
		if err := s.replica.TakeOver(context.WithoutCancel(ctx), store.Settings{Share: share, EndAgentTokens: body.EndAgents}); err != nil {
			if now.from != "" {
				s.dialing = s.work(s.follow)
			}
			return err
		}
		if err := s.promote(); err != nil {
			return err
		}
		return done(w, nil)
	case "again":
		if err := follower(); err != nil {
			return err
		}
		s.dialing.halt()
		s.receiving.halt()
		err := s.replica.Again()
		if now.from != "" {
			s.dialing = s.work(s.follow)
		}
		return done(w, err)
	case "move":
		if s.cfg.Cloud != nil {
			return leader()
		}
		return s.streamMove(w, r, body.MoveRequest)
	case "move/undo":
		s.telling.cancelIfAny()
		if err := s.undoMove(context.WithoutCancel(ctx)); err != nil {
			return err
		}
		return done(w, nil)
	}
	return api.Errorf(api.CodeNotFound, "This server has no such address.")
}

// cancelIfAny does not wait, as what it cancels may be waiting for s.turn.
func (w *worker) cancelIfAny() {
	if w != nil {
		w.cancel()
	}
}

// streamMove answers with one line of JSON for each step of the move.
func (s *Server) streamMove(w http.ResponseWriter, r *http.Request, req MoveRequest) error {
	w.Header().Set("Content-Type", "application/x-ndjson")
	rc := http.NewResponseController(w)
	out := json.NewEncoder(w)
	lines := make(chan MoveProgress, 64)
	written := make(chan struct{})
	go func() {
		defer close(written)
		for p := range lines {
			rc.SetWriteDeadline(time.Now().Add(writeTimeout))
			out.Encode(p)
			rc.Flush()
		}
	}()
	tell := func(p MoveProgress) {
		if p.Stage == "copying" {
			select {
			case lines <- p: // a slow reader must not slow the move
			default:
			}
			return
		}
		lines <- p
	}
	s.telling.cancelIfAny()
	err := s.move(r.Context(), req, tell)
	if err != nil {
		end := MoveProgress{Error: err.Error(), Moved: s.Role() == Moved}
		var refusal *api.Error
		if errors.As(err, &refusal) {
			end.Error = refusal.Message
		}
		lines <- end
	}
	close(lines)
	<-written
	if s.Role() == Moved {
		s.retell()
	}
	return nil
}

func (s *Server) state(ctx context.Context) (State, error) {
	now, st := s.role.Load(), s.store()
	s.net.mu.Lock()
	s.refreshPlaceLocked()
	r := s.net.relay
	out := State{
		Role: now.kind, URL: s.Place().URL,
		Relay: s.net.opt.Relay != nil, RelayRemembered: s.net.rememberRelay,
		RelayConnected: r != nil && r.connected, RelayPending: r != nil && !r.connected,
	}
	s.net.mu.Unlock()
	out.Cloud = s.cloudState()
	switch {
	case now.kind == Follower:
		out.From = now.from
		var from followFrom
		if readJSON(s.path(followFromFile), &from) == nil {
			out.From = from.URL
		}
		if state, ok := store.Follows(s.cfg.Data); ok {
			s.copiesMu.Lock()
			following := s.following
			s.copiesMu.Unlock()
			out.Copy, out.Following = &state, &following
			if !state.Last.IsZero() {
				out.Behind = s.now().Sub(state.Last).Seconds()
			}
		}
	case st == nil:
	case now.kind == Moved:
		out.Moved = now.moved
		p, err := s.pendingMove()
		if err != nil {
			return out, err
		}
		out.Told = p.Done || p.URL == ""
		out.NotCome, err = st.NotCome(ctx)
		return out, err
	default:
		keys, err := st.CopyKeys(ctx)
		if err != nil {
			return out, err
		}
		for _, key := range keys {
			row := FollowerRow{CopyKey: key}
			var through int64
			s.copiesMu.Lock()
			for c := range s.copies {
				if c.id == key.ID {
					row.Connected, through = true, c.state.Through
					if !c.state.Last.IsZero() {
						row.Behind = s.now().Sub(c.state.Last).Seconds()
					}
				}
			}
			s.copiesMu.Unlock()
			if row.Connected {
				if row.Blocks, err = st.BlocksAfter(ctx, through); err != nil {
					return out, err
				}
			} else if key.Used != nil {
				row.Behind = s.now().Sub(*key.Used).Seconds()
			}
			out.Followers = append(out.Followers, row)
		}
	}
	return out, nil
}

// Local asks the server of a data folder, which runs at address, something only
// this computer may. A reply that lines takes comes one JSON value at a time.
func Local(ctx context.Context, data, address, what string, in, out any, lines func([]byte)) error {
	key, err := os.ReadFile(filepath.Join(data, localKey))
	if err != nil {
		return errors.New("Cannot read the key of the server's folder. Run this on the server's computer, as the user the server runs as.")
	}
	method, body := http.MethodGet, []byte(nil)
	if in != nil {
		method = http.MethodPost
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(address, "/")+"/v1/local/"+what, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	req.Header.Set("Content-Type", "application/json")
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	defer t.CloseIdleConnections()
	resp, err := (&http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return api.Errorf(api.CodeUnavailable, "Lost the server on this computer: %v", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNoContent:
		return nil
	case resp.StatusCode != http.StatusOK:
		var refusal errorBody
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&refusal) != nil || refusal.Error == nil {
			return api.Errorf(api.CodeUnavailable, "The server on this computer answered %d. It may be an older Bonito: restart it.", resp.StatusCode)
		}
		return refusal.Error
	case lines != nil:
		dec := json.NewDecoder(resp.Body)
		for {
			var line json.RawMessage
			if err := dec.Decode(&line); err == io.EOF {
				return nil
			} else if err != nil {
				return api.Errorf(api.CodeUnavailable, "Lost the server on this computer: %v", err)
			}
			lines(line)
		}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// Follow makes an empty folder, which no server uses, a follower of the server
// that gave the code.
func Follow(ctx context.Context, data, address, fingerprint, code, name string) error {
	if !secureURL(address) {
		return api.Errorf(api.CodeInvalid, "A copy only comes over https://, or from this computer.")
	}
	secret, err := client.JoinCopy(ctx, client.Config{URL: address, Fingerprint: fingerprint}, code, name)
	if err != nil {
		return err
	}
	if err := writeJSONFile(filepath.Join(data, followFromFile), followFrom{address, fingerprint, secret}); err != nil {
		return err
	}
	r, err := store.OpenReplica(data, store.ReplicaOptions{})
	if err != nil {
		return err
	}
	return r.Close()
}

// TakeOver puts the copy in a folder in charge while no server uses it.
func TakeOver(ctx context.Context, data string, endAgents bool) error {
	var place map[string]string
	if err := readJSON(filepath.Join(data, placeFile), &place); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	r, err := store.OpenReplica(data, store.ReplicaOptions{})
	if err != nil {
		return err
	}
	defer r.Close()
	if err := r.TakeOver(ctx, store.Settings{Share: place[shareSetting], EndAgentTokens: endAgents}); err != nil {
		return err
	}
	return errors.Join(os.WriteFile(filepath.Join(data, restoredFile), nil, 0o600), removeFile(filepath.Join(data, followFromFile)))
}

// UndoMove lets a folder that moved lead again while no server uses it.
func UndoMove(ctx context.Context, data string) error {
	var p Pending
	if err := readJSON(filepath.Join(data, moveFile), &p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := store.TakeBack(ctx, data, p.Done); err != nil {
		return err
	}
	return removeFile(filepath.Join(data, moveFile))
}
