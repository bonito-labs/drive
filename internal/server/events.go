package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	heartbeat    = 15 * time.Second
	writeTimeout = 10 * time.Second
)

func getEvents(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	after := q.number("after", 0)
	if q.err != nil {
		return q.err
	}
	// A browser reconnects to the same URL, so what it saw last is the newer of the two.
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil {
			return api.Errorf(api.CodeInvalid, "Last-Event-ID must be a whole number.")
		}
		after = n
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if r.Method == http.MethodHead {
		_, err := d.Info(r.Context())
		return err
	}
	var seqs <-chan int64
	var role chan struct{}
	var err error
	if browser, ok := d.(interface {
		WatchRole(context.Context, int64, chan<- struct{}) (<-chan int64, error)
	}); ok && bearer(r) == "" {
		role = make(chan struct{}, 1)
		seqs, err = browser.WatchRole(r.Context(), after, role)
	} else {
		seqs, err = d.Watch(r.Context(), after)
	}
	if err != nil {
		return err
	}

	rc := http.NewResponseController(w)
	send := func(text string) bool {
		// A writer without deadlines, as in tests, still works.
		rc.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := fmt.Fprint(w, text); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	ok := send(": connected\n\n")
	var held <-chan struct{}
	known := ""
	// Only tell the caller that something waiting for them has changed.
	look := func() bool {
		waiting, can := d.(interface{ HoldsChanged() <-chan struct{} })
		if !can {
			return true
		}
		held = waiting.HoldsChanged()
		holds, err := d.Holds(r.Context())
		if err != nil {
			return true
		}
		now := ""
		for _, h := range holds {
			now += fmt.Sprintf("%s %d %d\n", h.ID, h.Commits, h.Files)
		}
		if drafts, ok := d.(interface {
			DraftReviewKey(context.Context) (string, error)
		}); ok {
			key, err := drafts.DraftReviewKey(r.Context())
			if err != nil {
				return true
			}
			now += key
		}
		if now == known {
			return true
		}
		known = now
		return send("event: holds\ndata: {}\n\n")
	}
	ok = ok && look()
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for ok {
		select {
		case seq, open := <-seqs:
			if !open {
				// The connection may serve another request.
				rc.SetWriteDeadline(time.Time{})
				return nil
			}
			ok = send(fmt.Sprintf("id: %d\nevent: seq\ndata: {\"seq\":%d}\n\n", seq, seq))
		case <-held:
			ok = look()
		case <-role:
			ok = send("event: access\ndata: {}\n\n")
		case <-tick.C:
			ok = send(": ping\n\n")
		case <-r.Context().Done():
			return nil
		}
	}
	return nil
}
