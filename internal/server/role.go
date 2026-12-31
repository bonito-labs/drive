package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// A server is one of three, by what its data folder is. It goes from one to
// another while it listens: an empty one that takes a move follows and then
// leads, and one that moved only says where to.
const (
	Leader   = "leader"
	Follower = "follower"
	Moved    = "moved"
)

const (
	followFromFile = "follow-from.json" // whom a follower dials
	movedHereFile  = "moved-here.json"  // who may move to this server
	moveFile       = "move.json"        // a move of this server
	// placeFile keeps the settings of where a follower runs, which are not
	// those in its copy.
	placeFile = "place.json"
	// restoredFile makes the next bonito up sign this computer in.
	restoredFile = "restored"
)

// The settings that belong to the place and not to the data.
var placeSettings = []string{domainSetting, shareSetting, addressSetting, portSetting}

// role is what a server does until it becomes something else.
type role struct {
	kind  string
	h     http.Handler
	ctx   context.Context // of the requests it answers
	end   context.CancelFunc
	open  sync.RWMutex // held by each request
	over  bool
	moved *api.Move
	from  string // whom a follower copies, if it dials
	// taking is a follower that a move is filling.
	taking bool
}

func (s *Server) newRole(kind string) *role {
	r := &role{kind: kind}
	r.ctx, r.end = context.WithCancel(s.life)
	return r
}

func (s *Server) leaderRole(st *store.Store) *role {
	r := s.newRole(Leader)
	r.h = s.routes(st)
	return r
}

func (s *Server) followerRole(taking bool, from string) *role {
	r := s.newRole(Follower)
	r.taking, r.from = taking, from
	r.h = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		what := "This server holds a copy of another one and serves nobody."
		if from != "" {
			what = "This server follows " + from + " and serves nobody."
		}
		if taking {
			what = "This server is taking over from another one. Try again in a moment."
		}
		if apiPath(req.URL.Path) {
			refusal := api.Errorf(api.CodeUnavailable, "%s", what)
			refusal.Moving = taking
			writeError(w, req, refusal)
			return
		}
		status := http.StatusOK
		if req.URL.Path != "/" {
			status = http.StatusServiceUnavailable
		}
		plainPage(w, req, status, what)
	})
	return r
}

func (s *Server) movedRole(st *store.Store, to store.MovedTo) *role {
	r := s.newRole(Moved)
	r.moved = &api.Move{URL: to.URL, Fingerprint: to.Fingerprint}
	var came sync.Map
	r.h = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if apiPath(req.URL.Path) {
			if secret := bearer(req); secret != "" {
				if _, seen := came.Load(secret); !seen {
					if _, err := st.Account(secret, ""); err == nil {
						if err := st.Came(req.Context(), secret); err == nil {
							came.Store(secret, true)
						}
					}
				}
			}
			refusal := api.Errorf(api.CodeMoved, "This server has moved to %s. Use that address: bonito use %s", to.URL, to.URL)
			refusal.Moved = r.moved
			writeError(w, req, refusal)
			return
		}
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			plainPage(w, req, http.StatusGone, "This server has moved to "+to.URL+".")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		at := strings.TrimRight(to.URL, "/") + req.URL.EscapedPath()
		if req.URL.RawQuery != "" {
			at += "?" + req.URL.RawQuery
		}
		http.Redirect(w, req, at, http.StatusFound)
	})
	return r
}

func apiPath(p string) bool {
	return p == "/v1" || strings.HasPrefix(p, "/v1/") || p == "/mcp" || strings.HasPrefix(p, "/mcp/")
}

func plainPage(w http.ResponseWriter, r *http.Request, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		io.WriteString(w, "Bonito Drive\n\n"+text+"\n")
	}
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	switch p := r.URL.Path; {
	case strings.HasPrefix(p, "/v1/local/"):
		s.local(w, patiently(w, r))
		return
	case p == "/v1/copy" || strings.HasPrefix(p, "/v1/copy/"):
		s.copyRoutes(w, patiently(w, r))
		return
	}
	for {
		o := s.role.Load()
		o.open.RLock()
		if o.over {
			o.open.RUnlock()
			continue
		}
		defer o.open.RUnlock()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(o.ctx, cancel)()
		if o.kind != Leader {
			r = patiently(w, r)
		}
		o.h.ServeHTTP(w, r.WithContext(ctx))
		return
	}
}

// patiently is for the routes outside the leader's, which has the same of its
// own. Without it a refused request with a slow body is waited for without end.
func patiently(w http.ResponseWriter, r *http.Request) *http.Request {
	if r.Body == nil || r.Body == http.NoBody {
		return r
	}
	body := &patient{ReadCloser: r.Body, rc: http.NewResponseController(w), start: time.Now()}
	body.wait()
	r = r.WithContext(r.Context())
	r.Body = body
	return r
}

// swap makes r the role, and ends what the last one was answering.
func (s *Server) swap(r *role) (old *role) {
	old = s.role.Swap(r)
	if old != nil {
		old.end()
	}
	return old
}

// retire waits until nothing uses an old role.
func (o *role) retire() {
	o.open.Lock()
	o.over = true
	o.open.Unlock()
}

// Role says what the server is now: Leader, Follower or Moved.
func (s *Server) Role() string { return s.role.Load().kind }

func (s *Server) store() *store.Store {
	s.storeMu.RLock()
	defer s.storeMu.RUnlock()
	return s.Store
}

func (s *Server) setStore(st *store.Store) {
	s.storeMu.Lock()
	defer s.storeMu.Unlock()
	s.Store = st
}

func (s *Server) options(stopped bool) store.Options {
	opt := store.Options{Bucket: s.cfg.Bucket, Name: s.cfg.Name, Version: s.cfg.Version, Log: s.cfg.Log, Now: s.cfg.Now, Stopped: stopped}
	if s.cfg.Cloud != nil {
		opt.Shared = s.cfg.Cloud
	}
	return opt
}

func (s *Server) path(name string) string { return filepath.Join(s.cfg.Data, name) }

func (s *Server) log() *slog.Logger {
	if s.cfg.Log != nil {
		return s.cfg.Log
	}
	return slog.Default()
}

// open makes the server what its data folder is.
func (s *Server) open() error {
	if _, follows := store.Follows(s.cfg.Data); follows {
		var from followFrom
		taking := readJSON(s.path(movedHereFile), &movedHere{}) == nil
		if err := readJSON(s.path(followFromFile), &from); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		r, err := s.openReplica()
		if err != nil {
			return err
		}
		s.replica = r
		s.role.Store(s.followerRole(taking, from.URL))
		return nil
	}
	st, err := store.Open(s.cfg.Data, s.options(false))
	var unfinished *store.UnfinishedMoveError
	if errors.As(err, &unfinished) {
		// The other server is only told to lead after this one has recorded
		// that it moved, so people go on here.
		s.log().Warn("a move did not finish, so this server goes on", "to", unfinished.To.URL)
		if err := store.UndoMove(context.Background(), s.cfg.Data); err != nil {
			return err
		}
		st, err = store.Open(s.cfg.Data, s.options(false))
	}
	var moved *store.MovedError
	if errors.As(err, &moved) {
		if st, err = store.Open(s.cfg.Data, s.options(true)); err != nil {
			return err
		}
		s.Store = st
		s.role.Store(s.movedRole(st, moved.To))
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.settle(st); err != nil {
		return errors.Join(err, st.Close())
	}
	s.Store = st
	s.role.Store(s.leaderRole(st))
	return nil
}

// settle puts the settings of this place into data that came from another one.
func (s *Server) settle(st *store.Store) error {
	if s.cfg.Cloud != nil {
		return nil // the data is of several places
	}
	var place map[string]string
	if err := readJSON(s.path(placeFile), &place); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, key := range placeSettings {
		if err := st.SetSetting(context.Background(), key, place[key]); err != nil {
			return err
		}
	}
	return removeFile(s.path(placeFile))
}

// setting reads a setting of this place: from the data, or while the data is
// somebody else's or of several computers, from placeFile.
func (s *Server) setting(ctx context.Context, key string) (string, error) {
	if st := s.store(); st != nil && s.cfg.Cloud == nil {
		return st.Setting(ctx, key)
	}
	s.placeMu.Lock()
	defer s.placeMu.Unlock()
	var place map[string]string
	if err := readJSON(s.path(placeFile), &place); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return place[key], nil
}

func (s *Server) setSetting(ctx context.Context, key, value string) error {
	if st := s.store(); st != nil && s.cfg.Cloud == nil {
		err := st.SetSetting(ctx, key, value)
		// A server that moved keeps what it has.
		if errors.As(err, new(*store.MovedError)) {
			return nil
		}
		return err
	}
	s.placeMu.Lock()
	defer s.placeMu.Unlock()
	place := map[string]string{}
	if err := readJSON(s.path(placeFile), &place); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	place[key] = value
	return writeJSONFile(s.path(placeFile), place)
}

func (s *Server) openReplica() (*store.Replica, error) {
	share, err := s.setting(context.Background(), shareSetting)
	if err != nil {
		return nil, err
	}
	return store.OpenReplica(s.cfg.Data, store.ReplicaOptions{Options: s.options(false), Place: store.Settings{Share: share}, Replace: true})
}

var errNotFresh = api.Errorf(api.CodeExists, "That server has files or other people already, so nothing can be copied onto it. Use a new one.")

// becomeFollower turns an empty leader into a copy. prepare writes what says
// whose copy it is. s.turn is held.
func (s *Server) becomeFollower(ctx context.Context, taking bool, from string, prepare func() error) (err error) {
	st := s.store()
	if s.Role() != Leader || st == nil {
		return api.Errorf(api.CodeExists, "That server follows another one or has moved, so nothing can be copied onto it.")
	}
	fresh := func() error {
		is, err := st.Fresh(ctx)
		if err == nil && !is {
			err = errNotFresh
		}
		return err
	}
	if err := fresh(); err != nil {
		return err
	}
	quiet := s.followerRole(taking, from)
	s.swap(quiet).retire()
	back := func() {
		s.swap(s.leaderRole(st)).retire()
	}
	// Nothing is written now, so what is there now stays all there is.
	if err := fresh(); err != nil {
		back()
		return err
	}
	place := map[string]string{}
	for _, key := range append([]string{"bucket"}, placeSettings...) {
		if place[key], err = st.Setting(ctx, key); err != nil {
			back()
			return err
		}
	}
	if s.cfg.Bucket == "" {
		s.cfg.Bucket = place["bucket"]
	}
	delete(place, "bucket")
	if err := errors.Join(writeJSONFile(s.path(placeFile), place), prepare()); err != nil {
		back()
		return errors.Join(err, removeFile(s.path(placeFile)))
	}
	s.dropCopies("")
	s.setStore(nil)
	if err := st.Close(); err != nil {
		s.log().Warn("closing the empty server", "error", err)
	}
	r, err := s.openReplica()
	if err != nil {
		// Unless the folder is a copy already, it goes on as it was.
		if again, e := store.Open(s.cfg.Data, s.options(false)); e == nil {
			s.setStore(again)
			s.swap(s.leaderRole(again))
			return errors.Join(err, s.settle(again))
		}
		return err
	}
	s.replica = r
	return nil
}

// promote opens a copy that has taken over, and leads. s.turn is held.
func (s *Server) promote() error {
	st, err := store.Open(s.cfg.Data, s.options(false))
	if err != nil {
		return err
	}
	if err := errors.Join(s.settle(st), os.WriteFile(s.path(restoredFile), nil, 0o600), removeFile(s.path(followFromFile))); err != nil {
		return errors.Join(err, st.Close())
	}
	s.replica = nil
	s.setStore(st)
	s.swap(s.leaderRole(st))
	return nil
}

// worker is something that runs until it is told to stop.
type worker struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *Server) work(fn func(ctx context.Context)) *worker {
	ctx, cancel := context.WithCancel(s.life)
	w := &worker{cancel, make(chan struct{})}
	s.jobs.Go(func() {
		defer close(w.done)
		fn(ctx)
	})
	return w
}

func (w *worker) halt() {
	if w != nil {
		w.cancel()
		<-w.done
	}
}

// begin starts what a server does without being asked, once it listens.
func (s *Server) begin() {
	s.turn.Lock()
	defer s.turn.Unlock()
	switch r := s.role.Load(); {
	case r.kind == Follower && r.from != "":
		s.dialing = s.work(s.follow)
	case r.kind == Moved:
		s.retell()
	}
}

// close stops everything and releases the data folder.
func (s *Server) close() error {
	s.end()
	s.jobs.Wait()
	s.turn.Lock()
	defer s.turn.Unlock()
	s.role.Load().end()
	s.dropCopies("")
	var errs []error
	if st := s.store(); st != nil {
		errs = append(errs, st.Close())
	}
	if s.replica != nil {
		errs = append(errs, s.replica.Close())
	}
	return errors.Join(errs...)
}

// pause returns false when ctx ended first.
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func writeJSONFile(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeSecret(path, data)
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
