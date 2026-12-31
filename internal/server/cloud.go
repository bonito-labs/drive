package server

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/store"
)

// Admin is what the admin commands ask of a server whose data is shared. Only
// the server may write to that, since every change has to go through the log.
type Admin struct {
	Do     string           `json:"do"`
	User   string           `json:"user,omitempty"`
	Drive  string           `json:"drive,omitempty"`
	Folder string           `json:"folder,omitempty"`
	Bytes  int64            `json:"bytes,omitempty"`
	Check  bool             `json:"check,omitempty"`
	Token  api.TokenRequest `json:"token,omitzero"`
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request) error {
	var a Admin
	if err := decode(w, r, maxSignIn, &a); err != nil {
		return err
	}
	st, ctx := s.store(), r.Context()
	if st == nil || s.Role() != Leader {
		return api.Errorf(api.CodeInvalid, "This server does not lead. See bonito status.")
	}
	var out any = struct{}{}
	var err error
	switch a.Do {
	case "people":
		out, err = st.People(ctx)
	case "issue":
		out, err = st.Issue(ctx, a.User, a.Token)
	case "drives":
		out, err = st.DriveUses(ctx)
	case "quota":
		err = st.SetQuota(ctx, a.Drive, a.Bytes)
	case "upload-limit":
		err = st.SetUploadLimit(ctx, a.Bytes)
	case "undelete":
		err = st.Undelete(ctx, a.Drive)
	case "purge":
		out, _, err = st.Purge(ctx, a.Drive)
	case "backup":
		out, err = st.Backup(ctx, a.Folder, a.Check)
	case "space":
		if a.Bytes > 0 {
			err = st.KeepAtMost(ctx, a.Bytes)
		}
		if err == nil {
			out, err = st.Space(ctx)
		}
	case "verify":
		out, err = st.Verify(ctx, a.Check)
	default:
		return api.Errorf(api.CodeNotFound, "This server has no such address.")
	}
	var refusal *api.Error
	if err != nil && !errors.As(err, &refusal) {
		err = api.Errorf(api.CodeInternal, "%s", err) // whoever asks has the data folder and may know why
	}
	return reply(w, out, err)
}

const (
	catchUpWait = 30 * time.Second
	// lookWait is less than bonito cloud status waits for its answer.
	lookWait = 2 * time.Second
)

// catchUp gets what other computers changed, without keeping the person who
// looks waiting. An idle server would else ask only now and then. What it
// returns is closed once it is done, and nil when there is nothing to do.
func (s *Server) catchUp() <-chan struct{} {
	if s.cfg.Cloud == nil || s.life.Err() != nil {
		return nil
	}
	s.catchMu.Lock()
	defer s.catchMu.Unlock()
	if s.catching != nil {
		return s.catching
	}
	caught := make(chan struct{})
	s.catching = caught
	s.jobs.Go(func() {
		defer func() {
			s.catchMu.Lock()
			defer s.catchMu.Unlock()
			s.catching = nil
			close(caught)
		}()
		ctx, cancel := context.WithTimeout(s.life, catchUpWait)
		defer cancel()
		if st := s.store(); st != nil {
			_ = st.Refresh(ctx) // the link notes what is wrong
		}
	})
	return caught
}

// cloudState is nil when the data is on this computer alone.
func (s *Server) cloudState() *cloud.State {
	if s.cfg.Cloud == nil {
		return nil
	}
	state := s.cfg.Cloud.State()
	if st := s.store(); st != nil && st.Shared() != nil {
		state.Upgrade = st.Shared().Upgrade
	}
	return &state
}

// KeepPlace writes down the settings that belong to this computer, before its
// data becomes that of several. A server that no longer shares takes them back.
func KeepPlace(ctx context.Context, data string) error {
	name := filepath.Join(data, placeFile)
	if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	st, err := store.Attach(data, store.Options{})
	if err != nil {
		return err
	}
	defer st.Close()
	place := map[string]string{}
	for _, key := range placeSettings {
		if place[key], err = st.Setting(ctx, key); err != nil {
			return err
		}
	}
	return writeJSONFile(name, place)
}
