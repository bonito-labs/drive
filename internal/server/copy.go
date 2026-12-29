package server

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/store"
)

const (
	maxRedial  = 30 * time.Second
	touchEvery = time.Minute
	serverID   = "Bonito-Server" // so that a server is not moved to itself
)

// followFrom is what a follower keeps of the server it follows.
type followFrom struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Secret      string `json:"secret"`
}

// movedHere is the hash of the token that a move to this server came with.
type movedHere struct {
	Hash []byte `json:"hash"`
}

// copying is a follower that is connected.
type copying struct {
	id     string
	cancel context.CancelFunc
	state  store.CopyState
	used   time.Time
}

// followState is how the connection of a follower to its leader goes.
type followState struct {
	Connected bool   `json:"connected"`
	Problem   string `json:"problem,omitempty"`
}

func (s *Server) copyRoutes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var err error
	switch now := s.role.Load(); {
	case r.URL.Path == "/v1/copy/move" && r.Method == http.MethodGet:
		err = s.takeMove(w, r)
	case now.kind != Leader:
		now.open.RLock()
		defer now.open.RUnlock()
		now.h.ServeHTTP(w, r)
		return
	case r.URL.Path == "/v1/copy/join" && r.Method == http.MethodPost:
		err = s.joinCopy(w, r)
	case r.URL.Path == "/v1/copy" && r.Method == http.MethodGet:
		err = s.sendCopy(w, r)
	default:
		err = api.Errorf(api.CodeNotFound, "This server has no such address. Check the URL.")
	}
	if err != nil {
		writeError(w, r, err)
	}
}

func (s *Server) joinCopy(w http.ResponseWriter, r *http.Request) error {
	if wait := s.joins.wait(subnet(s.client(r)), s.now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		return api.Errorf(api.CodeRateLimited, "Too many tries from this address. Wait a moment, then try again.")
	}
	var body struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	st := s.store()
	if st == nil {
		return api.Errorf(api.CodeUnavailable, "Try again in a moment.")
	}
	_, secret, err := st.RedeemCopyCode(r.Context(), body.Code, body.Name)
	return reply(w, map[string]string{"secret": secret}, err)
}

type hijacked struct {
	net.Conn
	in io.Reader
}

func (h hijacked) Read(p []byte) (int, error) { return h.in.Read(p) }

// upgrade takes the connection out of the HTTP server, whose timeouts are not
// for a stream that lasts.
func upgrade(w http.ResponseWriter, r *http.Request) (io.ReadWriteCloser, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), client.CopyProtocol) || r.ProtoMajor != 1 {
		return nil, api.Errorf(api.CodeInvalid, "This address takes a copy connection only.")
	}
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: "+client.CopyProtocol+"\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		conn.Close()
		return nil, nil
	}
	conn.SetWriteDeadline(time.Time{})
	return hijacked{conn, bufio.NewReader(buffered.Reader)}, nil
}

// sendCopy is a follower that dialled in.
func (s *Server) sendCopy(w http.ResponseWriter, r *http.Request) error {
	st := s.store()
	if st == nil {
		return api.Errorf(api.CodeUnavailable, "Try again in a moment.")
	}
	secret := bearer(r)
	id, err := st.CopyFollower(r.Context(), secret)
	if err != nil {
		return err
	}
	conn, err := upgrade(w, r)
	if err != nil || conn == nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(s.life)
	defer cancel()
	// One connection for each follower: an older one is one that broke off.
	s.dropCopies(id)
	c := &copying{id: id, cancel: cancel}
	s.copiesMu.Lock()
	s.copies[c] = true
	s.copiesMu.Unlock()
	defer func() {
		s.copiesMu.Lock()
		delete(s.copies, c)
		s.copiesMu.Unlock()
	}()
	// Removing it now closes this one, and before now it shows here.
	if _, err := st.CopyFollower(ctx, secret); err != nil {
		return nil
	}
	touch := func() {
		if err := st.CopyUsed(ctx, id); err != nil && ctx.Err() == nil {
			s.log().Warn("noting that a follower is there", "error", err)
		}
	}
	touch()
	c.used = s.now()
	err = st.SendCopy(ctx, conn, store.CopyOptions{State: func(state store.CopyState) {
		s.copiesMu.Lock()
		c.state = state
		stale := s.now().Sub(c.used) >= touchEvery
		if stale {
			c.used = s.now()
		}
		s.copiesMu.Unlock()
		if stale {
			touch()
		}
	}})
	if err != nil && ctx.Err() == nil {
		s.log().Info("a follower's connection ended", "follower", id, "error", err)
	}
	return nil
}

// dropCopies ends the connections of a follower, or of all.
func (s *Server) dropCopies(id string) {
	s.copiesMu.Lock()
	defer s.copiesMu.Unlock()
	for c := range s.copies {
		if id == "" || c.id == id {
			c.cancel()
		}
	}
}

// takeMove is an old server that dialled in to move here. It comes with the
// token of this server's owner, and after that the same one again.
func (s *Server) takeMove(w http.ResponseWriter, r *http.Request) error {
	token := bearer(r)
	sum := sha256.Sum256([]byte(token))
	if r.Header.Get(serverID) == s.id {
		return api.Errorf(api.CodeInvalid, "That is a link of this server. Make one on the new server.")
	}
	s.turn.Lock()
	defer s.turn.Unlock()
	var here movedHere
	known := token != "" && readJSON(s.path(movedHereFile), &here) == nil && subtle.ConstantTimeCompare(here.Hash, sum[:]) == 1
	// The hash is written before the folder turns into a copy. After a crash
	// in between, this is still the empty server, and the token is checked.
	if st := s.store(); known && s.Role() == Leader && st != nil {
		led, err := st.Setting(r.Context(), "led")
		if err != nil {
			return err
		}
		known = led != ""
	}
	if !known {
		now := s.role.Load()
		st := s.store()
		if now.kind != Leader || st == nil {
			if now.kind == Moved {
				return errorMoved(now)
			}
			return api.Errorf(api.CodeExists, "That server follows another one, so nothing can move to it.")
		}
		a, err := st.Account(token, "")
		if err != nil {
			return err
		}
		me, err := a.Me(r.Context())
		if err != nil {
			return err
		}
		if !me.User.Admin || me.Token.Kind != api.DeviceToken || len(me.Token.Grants) > 0 {
			return api.Errorf(api.CodeForbidden, "A move needs the sign-in link of the new server's owner.")
		}
		if err := s.becomeFollower(r.Context(), true, "", func() error {
			return errors.Join(removeFile(s.path(followFromFile)), writeJSONFile(s.path(movedHereFile), movedHere{sum[:]}))
		}); err != nil {
			return err
		}
		step("target-follows")
	}
	switch now := s.role.Load(); now.kind {
	case Follower:
		if !now.taking || s.replica == nil {
			return api.Errorf(api.CodeExists, "That server follows another one, so nothing can move to it.")
		}
		conn, err := upgrade(w, r)
		if err != nil || conn == nil {
			return err
		}
		s.receiving.halt()
		replica := s.replica
		s.receiving = s.work(func(ctx context.Context) { s.receive(ctx, replica, conn) })
		return nil
	case Leader:
		st := s.store()
		conn, err := upgrade(w, r)
		if err != nil || conn == nil {
			return err
		}
		defer conn.Close()
		conn.(net.Conn).SetDeadline(time.Now().Add(10 * time.Second))
		if err := st.ConfirmLead(s.life, conn); err != nil {
			s.log().Warn("answering the server that moved here", "error", err)
			return nil
		}
		// Let the other side read before the connection goes.
		conn.Read(make([]byte, 1))
		return nil
	default:
		return errorMoved(now)
	}
}

func errorMoved(r *role) error {
	err := api.Errorf(api.CodeMoved, "That server has moved to %s.", r.moved.URL)
	err.Moved = r.moved
	return err
}

// receive takes a move until the old server says to lead.
func (s *Server) receive(ctx context.Context, replica *store.Replica, conn io.ReadWriteCloser) {
	err := replica.Receive(ctx, conn)
	if !errors.Is(err, store.ErrLeads) {
		if ctx.Err() == nil {
			s.log().Warn("the move to this server broke off; it goes on when the old server tries again", "error", err)
		}
		return
	}
	step("target-takes")
	// Not under ctx: a stop now must not leave it half done.
	for !s.turn.TryLock() {
		if !pause(ctx, 10*time.Millisecond) {
			return // the next start leads
		}
	}
	defer s.turn.Unlock()
	if err := s.promote(); err != nil {
		s.log().Error("the move is done, but the data cannot be opened; restart the server", "error", err)
		return
	}
	step("target-leads")
	s.log().Info("a server moved here, and this one leads now")
}

// follow keeps a follower connected to the server it follows.
func (s *Server) follow(ctx context.Context) {
	replica := s.replica
	wait := time.Duration(0)
	for ctx.Err() == nil {
		var from followFrom
		started := time.Now()
		err := readJSON(s.path(followFromFile), &from)
		if err == nil {
			var conn io.ReadWriteCloser
			cfg := client.Config{URL: from.URL, Fingerprint: from.Fingerprint, Token: from.Secret}
			if conn, err = client.DialCopy(ctx, cfg, "/v1/copy", nil); err == nil {
				s.noteFollow(followState{Connected: true})
				err = replica.Receive(ctx, conn)
			} else if s.followMove(from, err) {
				wait = 0
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		problem := err.Error()
		var refusal *api.Error
		if errors.As(err, &refusal) {
			problem = refusal.Message
		}
		s.noteFollow(followState{Problem: problem})
		s.log().Info("the copy is not connected", "why", problem)
		if time.Since(started) > maxRedial {
			wait = 0
		}
		wait = min(max(2*wait, 500*time.Millisecond), maxRedial)
		if !pause(ctx, wait/2+rand.N(wait/2+1)) {
			return
		}
	}
}

// followMove goes with a leader that moved. The dial was checked as safe, so
// what it says is the leader's word.
func (s *Server) followMove(from followFrom, err error) bool {
	var refusal *api.Error
	if !errors.As(err, &refusal) || refusal.Code != api.CodeMoved || refusal.Moved == nil || refusal.Moved.URL == from.URL {
		return false
	}
	if !secureURL(refusal.Moved.URL) {
		return false
	}
	from.URL, from.Fingerprint = refusal.Moved.URL, refusal.Moved.Fingerprint
	return writeJSONFile(s.path(followFromFile), from) == nil
}

func (s *Server) noteFollow(state followState) {
	s.copiesMu.Lock()
	defer s.copiesMu.Unlock()
	s.following = state
}
