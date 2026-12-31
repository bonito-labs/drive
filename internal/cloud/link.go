package cloud

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

// Kinds of trouble with the storage.
const (
	Offline = "offline"
	BadKey  = "key"
	Newer   = "newer" // a newer Bonito wrote the data
	Other   = "storage"
)

// State is what a person can be told about the connection.
type State struct {
	Address string `json:"address"`
	Problem string `json:"problem,omitempty"`
	Message string `json:"message,omitempty"` // about the problem, in full sentences
	// Since is when the problem began.
	Since    time.Time `json:"since,omitzero"`
	Received time.Time `json:"received,omitzero"` // the last change of another computer
	Sent     time.Time `json:"sent,omitzero"`     // the last change of this one

	// What the server knows beside the link.
	Upgrade bool `json:"upgrade,omitempty"` // the files can only be read until an update of Bonito is finished
	Late    bool `json:"late,omitempty"`    // the storage was asked for news just now and has not answered yet
}

// Link is the shared log as this computer uses it. It opens the storage when it
// is first needed, so that a computer can start while it is offline, and
// watches how each call goes.
type Link struct {
	data string // the folder that keeps the state; "" keeps none
	set  Settings
	log  *slog.Logger
	now  func() time.Time

	life context.Context
	end  context.CancelFunc

	opening sync.Mutex
	objects remote.Objects
	shared  sharedlog.Shared
	failed  error
	tried   bool
	retry   time.Time // not before

	mu    sync.Mutex // the fields below
	id    string     // "" takes any, and checks the storage first
	state State
	kept  time.Time
	us    string // the writer of this computer

	// Patient waits as long as remote does, for a command that shows how far it is.
	Patient bool

	// SentBytes and GotBytes count what went over the network.
	SentBytes, GotBytes atomic.Int64
}

const (
	openWait  = 30 * time.Second
	openPause = 2 * time.Second // until the next attempt
	keepEvery = 10 * time.Second
)

// answerWait is how long the storage may take to answer a question or to begin
// a download. A connection that died without a word, as after sleep or in a bad
// network, would else hold a program that opens a file for minutes, and keep the
// status at connected. Tests shorten it.
var answerWait = 15 * time.Second

// firstWait is the same for the first attempt of a server that starts, which
// bonito up waits for. The server goes on offline, and tries again soon.
var firstWait = 4 * time.Second

var errSilent = fmt.Errorf("%w: it did not answer in time", remote.ErrUnavailable)

// NewLink prepares a link to the shared data called id.
func NewLink(data, id string, s Settings, log *slog.Logger) *Link {
	l := &Link{id: id, data: data, set: s, log: log, now: time.Now, state: State{Address: s.Address}}
	if l.log == nil {
		l.log = slog.Default()
	}
	l.life, l.end = context.WithCancel(context.Background())
	if data != "" {
		kept := LastState(data)
		l.state.Received, l.state.Sent = kept.Received, kept.Sent
	}
	return l
}

// LastState is what the last link of a folder left, without its problem.
func LastState(data string) State {
	var s State
	if raw, err := os.ReadFile(filepath.Join(data, stateFile)); err == nil {
		_ = json.Unmarshal(raw, &s) // it is only shown to people
	}
	return s
}

// Close ends every call. The link cannot be used again.
func (l *Link) Close() {
	l.end()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keep(true)
}

// keep writes the state down now and then. l.mu is held.
func (l *Link) keep(now bool) {
	if l.data == "" || l.state.Received.IsZero() && l.state.Sent.IsZero() || !now && l.now().Sub(l.kept) < keepEvery {
		return
	}
	l.kept = l.now()
	if raw, err := json.Marshal(State{Address: l.state.Address, Received: l.state.Received, Sent: l.state.Sent}); err == nil {
		_ = os.WriteFile(filepath.Join(l.data, stateFile), raw, 0o600)
	}
}

// State says how the connection is now.
func (l *Link) State() State {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state
}

// Look opens the storage, says which shared data is there and whether it has
// any drives yet.
func (l *Link) Look(ctx context.Context) (id string, empty bool, err error) {
	shared, err := l.open(ctx)
	if err != nil {
		return "", false, err
	}
	if _, err = shared.Latest(ctx); err == nil {
		return shared.ID(), false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", false, l.saw(ctx, err)
	}
	if _, err = shared.Read(ctx, 1); errors.Is(err, fs.ErrNotExist) {
		return shared.ID(), true, nil
	} else if err != nil && !errors.Is(err, sharedlog.ErrCompacted) {
		return "", false, l.saw(ctx, err)
	}
	return shared.ID(), false, nil
}

// problem is an error that a person can read as it is.
type problem struct {
	text string
	err  error
}

func (p *problem) Error() string { return p.text }
func (p *problem) Unwrap() error { return p.err }

// saw notes what a call says about the connection, and returns its error in
// words that hold no key.
func (l *Link) saw(ctx context.Context, err error) error {
	kind := ""
	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist), errors.Is(err, remote.ErrExists),
		errors.Is(err, sharedlog.ErrTaken), errors.Is(err, sharedlog.ErrCompacted):
	case ctx.Err() != nil || l.life.Err() != nil:
		return l.hide(err)
	case errors.Is(err, ErrRefused):
		kind = BadKey
	case errors.Is(err, sharedlog.ErrNewer):
		kind = Newer
	case errors.Is(err, remote.ErrFull): // also when it is ErrUnavailable
		kind = Other
	case errors.Is(err, remote.ErrUnavailable), errors.Is(err, sharedlog.ErrUnknown), errors.Is(err, context.DeadlineExceeded):
		kind = Offline
	default:
		kind = Other
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if kind == "" {
		if l.state.Problem != "" {
			l.log.Info("the shared storage works again", "storage", Name(l.set.Address))
		}
		l.state.Problem, l.state.Message, l.state.Since = "", "", time.Time{}
		return err
	}
	text := l.words(kind, err)
	if p := (*problem)(nil); kind == Other && errors.As(err, &p) {
		text = p.text // a call below this one said it
	}
	if l.state.Problem != kind {
		l.log.Warn("the shared storage does not work", "storage", Name(l.set.Address), "problem", kind, "error", l.hide(err))
		if l.state.Problem == "" {
			l.state.Since = l.now().UTC()
		}
	}
	l.state.Problem, l.state.Message = kind, text
	return &problem{text, err}
}

// StillWorks ends every message about trouble with the storage.
const StillWorks = " You can still read the files that are on this computer. Changes made in the drive's folder wait on this computer."

func (l *Link) words(kind string, err error) string {
	name := Name(l.set.Address)
	switch kind {
	case Offline:
		if errors.Is(err, remote.ErrPaused) {
			return "The project at " + name + " is paused. Restore it in the Supabase dashboard." + StillWorks
		}
		return "This computer is offline, or " + name + " does not answer." + StillWorks
	case BadKey:
		return "The saved key for " + name + " does not work any more. Run bonito cloud connect and enter the new one." + StillWorks
	case Newer:
		return "Another computer uses a newer Bonito with " + name + ". Update Bonito on this one." + StillWorks
	}
	return "The storage at " + name + " does not work: " + strings.TrimRight(l.hide(err).Error(), ".") + "." + StillWorks
}

// hide takes the keys out of an error, in case a library repeated a request.
func (l *Link) hide(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	for _, secret := range []string{l.set.Key, l.set.KeyID} {
		if secret != "" {
			text = strings.ReplaceAll(strings.ReplaceAll(text, secret, "[key]"), url.QueryEscape(secret), "[key]")
		}
	}
	if text == err.Error() {
		return err
	}
	return &problem{text, err}
}

// bind ends a call also when the link is closed.
func (l *Link) bind(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	if l.life.Err() != nil {
		cancel()
	}
	stop := context.AfterFunc(l.life, cancel)
	return ctx, func() { stop(); cancel() }
}

func (l *Link) open(ctx context.Context) (sharedlog.Shared, error) {
	l.opening.Lock()
	defer l.opening.Unlock()
	if l.shared != nil {
		return l.shared, nil
	}
	if l.failed != nil && l.now().Before(l.retry) {
		return nil, l.failed
	}
	call, done := l.bind(ctx)
	defer done()
	wait := openWait
	if !l.tried && !l.Patient {
		wait = firstWait
	}
	l.tried = true
	call, cancel := context.WithTimeout(call, wait)
	defer cancel()
	shared, err := l.openNow(call)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			err = fmt.Errorf("%w: %w", remote.ErrUnavailable, err)
		}
		err = l.saw(ctx, err)
		if ctx.Err() == nil {
			l.failed, l.retry = err, l.now().Add(openPause)
		}
		return nil, err
	}
	l.shared, l.failed = shared, nil
	return shared, nil
}

func (l *Link) openNow(ctx context.Context) (sharedlog.Shared, error) {
	if l.set.Key == "" {
		return nil, ErrRefused
	}
	if l.objects == nil {
		o, err := OpenObjects(ctx, l.set)
		if err != nil {
			return nil, err
		}
		l.objects = o
	}
	id := l.ID()
	if id == "" {
		if err := CheckObjects(ctx, l.objects); err != nil {
			return nil, err
		}
	}
	shared, err := OpenLog(ctx, watched{l, func(context.Context) (remote.Objects, error) { return l.objects, nil }}, sharedlog.Options{Log: l.log})
	if err != nil {
		return nil, err
	}
	if id != "" && shared.ID() != id {
		return nil, errors.New("it holds other drives than the ones on this computer. Nothing was changed there")
	}
	l.mu.Lock()
	l.id = shared.ID()
	l.mu.Unlock()
	return shared, nil
}

// The methods of sharedlog.Shared.

func (l *Link) ID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.id
}

func (l *Link) Append(ctx context.Context, r sharedlog.Round) error {
	shared, err := l.open(ctx)
	if err != nil {
		return err // nothing was sent
	}
	if l.State().Problem == Offline {
		// To send a round takes minutes to fail when nobody answers. Ask first.
		if _, err := l.Objects().Size(ctx, "reachable"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	ctx, done := l.bind(ctx)
	defer done()
	err = l.saw(ctx, shared.Append(ctx, r))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.us = r.Writer
	if err == nil {
		l.state.Sent = l.now().UTC()
		l.keep(false)
	}
	return err
}

func (l *Link) Read(ctx context.Context, seq int64) (sharedlog.Round, error) {
	shared, err := l.open(ctx)
	if err != nil {
		return sharedlog.Round{}, err
	}
	ctx, done := l.bind(ctx)
	defer done()
	r, err := shared.Read(ctx, seq)
	err = l.saw(ctx, err)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil && r.Writer != l.us {
		l.state.Received = l.now().UTC()
		l.keep(false)
	}
	return r, err
}

func (l *Link) Latest(ctx context.Context) (s sharedlog.Snapshot, err error) {
	err = l.with(ctx, func(ctx context.Context, shared sharedlog.Shared) error {
		s, err = shared.Latest(ctx)
		return err
	})
	return s, err
}

func (l *Link) Restore(ctx context.Context, s sharedlog.Snapshot, file string) error {
	err := l.with(ctx, func(ctx context.Context, shared sharedlog.Shared) error { return shared.Restore(ctx, s, file) })
	if err == nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.state.Received = l.now().UTC()
		l.keep(false)
	}
	return err
}

func (l *Link) Save(ctx context.Context, s sharedlog.Snapshot, file string) error {
	return l.with(ctx, func(ctx context.Context, shared sharedlog.Shared) error { return shared.Save(ctx, s, file) })
}

func (l *Link) Compact(ctx context.Context) error {
	return l.with(ctx, func(ctx context.Context, shared sharedlog.Shared) error { return shared.Compact(ctx) })
}

func (l *Link) with(ctx context.Context, fn func(context.Context, sharedlog.Shared) error) error {
	shared, err := l.open(ctx)
	if err != nil {
		return err
	}
	ctx, done := l.bind(ctx)
	defer done()
	return l.saw(ctx, fn(ctx, shared))
}

func (l *Link) Objects() remote.Objects {
	return watched{l, func(ctx context.Context) (remote.Objects, error) {
		if _, err := l.open(ctx); err != nil {
			return nil, err
		}
		return l.objects, nil
	}}
}

// watched counts what goes through a bucket and notes how the calls go.
type watched struct {
	l   *Link
	get func(ctx context.Context) (remote.Objects, error)
}

func (w watched) do(ctx context.Context, fn func(context.Context, remote.Objects) error) error {
	o, err := w.get(ctx)
	if err != nil {
		return err
	}
	ctx, done := w.l.bind(ctx)
	defer done()
	return w.l.saw(ctx, fn(ctx, o))
}

// ask is do for a call that has to be answered soon, which fn calls heard for
// when it goes on after that. What fn opened lives until done.
func (w watched) ask(ctx context.Context, fn func(ctx context.Context, o remote.Objects, heard func()) error) (done func(), err error) {
	o, err := w.get(ctx)
	if err != nil {
		return nil, err
	}
	ctx, unbind := w.l.bind(ctx)
	call, cancel := context.WithCancelCause(ctx)
	heard := func() {}
	if !w.l.Patient {
		timer := time.AfterFunc(answerWait, func() { cancel(errSilent) })
		heard = func() { timer.Stop() }
	}
	err = fn(call, o, heard)
	heard()
	if context.Cause(call) == errSilent { // which also ends what fn opened just before
		err = errSilent
	}
	done = func() { cancel(nil); unbind() }
	if err = w.l.saw(ctx, err); err != nil {
		done()
		return nil, err
	}
	return done, nil
}

func (w watched) Create(ctx context.Context, name string, data []byte) error {
	return w.do(ctx, func(ctx context.Context, o remote.Objects) error {
		err := o.Create(ctx, name, data)
		if err == nil {
			w.l.SentBytes.Add(int64(len(data)))
		}
		return err
	})
}

func (w watched) Put(ctx context.Context, name string, data []byte) error {
	return w.do(ctx, func(ctx context.Context, o remote.Objects) error {
		err := o.Put(ctx, name, data)
		if err == nil {
			w.l.SentBytes.Add(int64(len(data)))
		}
		return err
	})
}

func (w watched) Get(ctx context.Context, name string, offset, length int64) (r io.ReadCloser, err error) {
	done, err := w.ask(ctx, func(ctx context.Context, o remote.Objects, _ func()) error {
		r, err = o.Get(ctx, name, offset, length)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &body{r, w.l, ctx, done}, nil
}

func (w watched) Size(ctx context.Context, name string) (size int64, err error) {
	done, err := w.ask(ctx, func(ctx context.Context, o remote.Objects, _ func()) error {
		size, err = o.Size(ctx, name)
		return err
	})
	if err == nil {
		done()
	}
	return size, err
}

func (w watched) Delete(ctx context.Context, name string) error {
	return w.do(ctx, func(ctx context.Context, o remote.Objects) error { return o.Delete(ctx, name) })
}

func (w watched) List(ctx context.Context, prefix, after string, fn func(remote.Object) error) error {
	var own error // of fn, which says nothing about the storage
	done, err := w.ask(ctx, func(ctx context.Context, o remote.Objects, heard func()) error {
		err := o.List(ctx, prefix, after, func(found remote.Object) error {
			heard()
			own = fn(found)
			return own
		})
		if own != nil {
			return nil
		}
		return err
	})
	if err == nil {
		done()
	}
	return cmp.Or(own, err)
}

// body is an object on its way here. The call lasts until it is closed.
type body struct {
	io.ReadCloser
	l    *Link
	ctx  context.Context
	done func()
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.l.GotBytes.Add(int64(n))
	if err != nil && err != io.EOF {
		err = b.l.saw(b.ctx, err)
	}
	return n, err
}

func (b *body) Close() error {
	defer b.done()
	return b.ReadCloser.Close()
}
