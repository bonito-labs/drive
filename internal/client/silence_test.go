package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// hurry makes the limits short. A test that passes them hangs without them, so
// its context ends, too.
func hurry(t *testing.T, stalled, silent time.Duration) context.Context {
	wasStalled, wasSilent := stalledFor, silentFor
	stalledFor, silentFor = stalled, silent
	t.Cleanup(func() { stalledFor, silentFor = wasStalled, wasSilent })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// mute returns what a handler calls to say nothing more, without closing.
func mute(t *testing.T) func(http.ResponseWriter) {
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	return func(w http.ResponseWriter) {
		http.NewResponseController(w).Flush()
		<-over
	}
}

func TestSilentBlockGoesOnWhereItStopped(t *testing.T) {
	const size, part = 300_000, 100_000
	ctx := hurry(t, 200*time.Millisecond, 5*time.Second)
	for _, http2 := range []bool{false, true} {
		for _, patience := range []time.Duration{0, -1} {
			for _, way := range readings {
				t.Run(way.name+"/http2="+strconv.FormatBool(http2)+"/patience="+patience.String(), func(t *testing.T) {
					var quiet func(http.ResponseWriter)
					b := breaks(t, http2, patience, size, func(w http.ResponseWriter, _ int, rest []byte) bool {
						w.Write(rest[:min(part, len(rest))])
						if len(rest) > part {
							quiet(w)
						}
						return true
					})
					quiet = mute(t)
					got, err := way.read(ctx, b)
					if err != nil || !bytes.Equal(got, b.content) || !slices.Equal(b.offsets(), []int64{0, part, 2 * part}) {
						t.Fatalf("%d bytes, %v, asks %v", len(got), err, b.offsets())
					}
				})
			}
		}
	}
}

// The first ask may have gone over a dead connection. The second one gets as much
// time as a server needs that has to fetch the block first.
func TestSilenceBeforeTheFirstByte(t *testing.T) {
	ctx := hurry(t, 200*time.Millisecond, 5*time.Second)
	for _, patience := range []time.Duration{0, -1} {
		b := breaks(t, false, patience, 5000, func(w http.ResponseWriter, _ int, rest []byte) bool {
			time.Sleep(3 * stalledFor)
			w.Write(rest)
			return true
		})
		got, err := readings[0].read(ctx, b)
		if err != nil || !bytes.Equal(got, b.content) || len(b.offsets()) != 2 {
			t.Fatalf("patience %s: %d bytes, %v, asks %v", patience, len(got), err, b.offsets())
		}
	}
}

func TestSilenceEndsInTheEnd(t *testing.T) {
	ctx := hurry(t, 100*time.Millisecond, 500*time.Millisecond)
	for _, patience := range []time.Duration{0, -1} {
		var quiet func(http.ResponseWriter)
		b := breaks(t, false, patience, 5000, func(w http.ResponseWriter, n int, rest []byte) bool {
			if n == 0 {
				w.Write(rest[:1000])
			}
			quiet(w)
			return true
		})
		quiet = mute(t)
		_, err := readings[0].read(ctx, b)
		clear(t, err, api.CodeUnavailable, "Cannot reach")
	}
}

func TestSlowBlockIsNotAskedForAgain(t *testing.T) {
	ctx := hurry(t, 400*time.Millisecond, 800*time.Millisecond)
	for _, http2 := range []bool{false, true} {
		b := breaks(t, http2, -1, 20_000, func(w http.ResponseWriter, _ int, rest []byte) bool {
			for part := range slices.Chunk(rest, 1000) {
				w.Write(part)
				http.NewResponseController(w).Flush()
				time.Sleep(100 * time.Millisecond)
			}
			return true
		})
		got, err := readings[0].read(ctx, b)
		if err != nil || !bytes.Equal(got, b.content) || len(b.offsets()) != 1 {
			t.Fatalf("http2 %v: %d bytes, %v, asks %v", http2, len(got), err, b.offsets())
		}
	}
}

// The server may send a block as one chunk, and reading that returns at its end.
func TestSlowChunkIsNotSilence(t *testing.T) {
	ctx := hurry(t, 200*time.Millisecond, 400*time.Millisecond)
	b := breaks(t, false, 0, 20_000, func(w http.ResponseWriter, _ int, rest []byte) bool {
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return true
		}
		defer c.Close()
		fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n", len(rest))
		for part := range slices.Chunk(rest, 1000) {
			c.Write(part)
			time.Sleep(50 * time.Millisecond)
		}
		io.WriteString(c, "\r\n0\r\n\r\n")
		return true
	})
	d, err := New(Config{URL: b.server.URL, Token: token}).Open(ctx, "d")
	if err != nil {
		t.Fatal(err)
	}
	b.drive = d
	got, err := readings[1].read(ctx, b)
	if err != nil || !bytes.Equal(got, b.content) || len(b.offsets()) != 1 {
		t.Fatalf("%d bytes, %v, asks %v", len(got), err, b.offsets())
	}
}

func TestSlowReaderIsNotSilence(t *testing.T) {
	ctx := hurry(t, 100*time.Millisecond, 200*time.Millisecond)
	b := breaks(t, false, 0, 4<<20, func(w http.ResponseWriter, _ int, rest []byte) bool {
		w.Write(rest)
		return true
	})
	r, err := b.drive.ReadBlock(ctx, api.HashBlock(b.content), 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make([]byte, len(b.content))
	for part := range slices.Chunk(got, 1<<20) {
		time.Sleep(3 * stalledFor)
		if _, err := io.ReadFull(r, part); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, b.content) || len(b.offsets()) != 1 {
		t.Fatalf("asks %v", b.offsets())
	}
}

func TestSilentBlockStopsWhenCancelled(t *testing.T) {
	hurry(t, 5*time.Second, 10*time.Second)
	for _, sent := range []int{0, 1000} {
		ctx, cancel := context.WithCancel(t.Context())
		var at time.Time
		var quiet func(http.ResponseWriter)
		b := breaks(t, false, 0, 5000, func(w http.ResponseWriter, _ int, rest []byte) bool {
			w.Write(rest[:sent])
			time.AfterFunc(50*time.Millisecond, func() { at = time.Now(); cancel() })
			quiet(w)
			return true
		})
		quiet = mute(t)
		_, err := readings[0].read(ctx, b)
		if !errors.Is(err, context.Canceled) || time.Since(at) > time.Second || len(b.offsets()) != 1 {
			t.Fatalf("%v after %s, asks %v", err, time.Since(at), b.offsets())
		}
	}
}

func TestQuietRequestsAreLeftAlone(t *testing.T) {
	ctx := hurry(t, 50*time.Millisecond, 10*time.Second)
	var asks atomic.Int32
	_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/d") {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"d"}`)
			return
		}
		asks.Add(1)
		events := strings.HasSuffix(r.URL.Path, "/events")
		if events {
			w.Header().Set("Content-Type", "text/event-stream")
			http.NewResponseController(w).Flush()
		}
		time.Sleep(10 * stalledFor)
		if events {
			io.WriteString(w, "data: {\"seq\":7}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{`)
		http.NewResponseController(w).Flush()
		time.Sleep(10 * stalledFor)
		io.WriteString(w, `}`)
	})
	d, err := a.Open(ctx, "d")
	if err != nil {
		t.Fatal(err)
	}
	for name, do := range map[string]func() error{
		"search":  func() error { _, err := d.Search(ctx, api.SearchOptions{}); return err },
		"commit":  func() error { _, err := d.Commit(ctx, api.CommitRequest{Key: "k"}); return err },
		"history": func() error { _, err := d.History(ctx, api.HistoryOptions{ForUndo: true}); return err },
		"watch": func() error {
			seqs, err := d.Watch(ctx, 0)
			if err == nil && <-seqs != 7 {
				err = errors.New("the watch ended")
			}
			return err
		},
	} {
		asks.Store(0)
		if err := do(); err != nil || asks.Load() != 1 {
			t.Errorf("%s: %v after %d asks", name, err, asks.Load())
		}
	}
}

// A search that takes longer than silentFor must not start a second one.
func TestLongSearchIsNotAskedForAgain(t *testing.T) {
	ctx := hurry(t, 50*time.Millisecond, 200*time.Millisecond)
	var asks atomic.Int32
	_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/search") {
			asks.Add(1)
			time.Sleep(3 * silentFor)
		}
		io.WriteString(w, `{"id":"d"}`)
	})
	a.(*conn).patience = silentFor / 2 // as 10 s is less than a minute
	d, err := a.Open(ctx, "d")
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Search(ctx, api.SearchOptions{})
	clear(t, err, api.CodeUnavailable, "Cannot reach")
	if asks.Load() != 1 {
		t.Fatalf("%d asks", asks.Load())
	}
}

// freezer forwards connections, and can stop to forward those that are open
// without closing them, as a router does that forgot them.
type freezer struct {
	url  string
	mu   sync.Mutex
	open []*atomic.Bool
}

func (f *freezer) freeze() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, frozen := range f.open {
		frozen.Store(true)
	}
}

func freezes(t *testing.T, s *httptest.Server) *freezer {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	scheme, addr, _ := strings.Cut(s.URL, "://")
	f := &freezer{url: scheme + "://" + l.Addr().String()}
	var wg sync.WaitGroup
	over := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { l.Close(); close(over); cancel(); wg.Wait() })
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", addr)
			if err != nil {
				c.Close()
				continue
			}
			context.AfterFunc(ctx, func() { c.Close(); up.Close() })
			frozen := &atomic.Bool{}
			f.mu.Lock()
			f.open = append(f.open, frozen)
			f.mu.Unlock()
			pass := func(to, from net.Conn) {
				buf := make([]byte, 4<<10)
				for {
					n, err := from.Read(buf)
					if frozen.Load() {
						<-over
						return
					}
					if n > 0 {
						_, err = to.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}
			wg.Go(func() { pass(up, c); up.Close() })
			wg.Go(func() { pass(c, up); c.Close() })
		}
	})
	return f
}

func fingerprint(s *httptest.Server) string {
	if s.Certificate() == nil {
		return ""
	}
	return Fingerprint(s.Certificate())
}

// Neither HTTP/2, where all requests share the dead connection, nor other idle
// connections that died with it may cost the second ask its time.
func TestDeadConnectionsAreNotUsedAgain(t *testing.T) {
	ctx := hurry(t, 300*time.Millisecond, 8*time.Second)
	for _, http2 := range []bool{false, true} {
		for _, midway := range []bool{false, true} {
			t.Run("http2="+strconv.FormatBool(http2)+"/midway="+strconv.FormatBool(midway), func(t *testing.T) {
				var f *freezer
				gate := make(chan struct{})
				b := breaks(t, http2, -1, 100_000, func(w http.ResponseWriter, n int, rest []byte) bool {
					if n < 4 {
						<-gate // so that there are four connections
					} else if n == 4 && midway {
						w.Write(rest[:50_000])
						http.NewResponseController(w).Flush()
						time.Sleep(50 * time.Millisecond)
						f.freeze()
						rest = rest[50_000:]
					}
					w.Write(rest)
					return true
				})
				f = freezes(t, b.server)
				d, err := New(Config{URL: f.url, Token: token, Patience: -1, Fingerprint: fingerprint(b.server)}).Open(ctx, "d")
				if err != nil {
					t.Fatal(err)
				}
				b.drive = d
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() {
						if _, err := readings[0].read(ctx, b); err != nil {
							t.Error(err)
						}
					})
				}
				for len(b.offsets()) < 4 {
					time.Sleep(time.Millisecond)
				}
				close(gate)
				wg.Wait()
				if !midway {
					f.freeze()
				}
				start := time.Now()
				got, err := readings[0].read(ctx, b)
				if took := time.Since(start); err != nil || !bytes.Equal(got, b.content) || took > 3*time.Second {
					t.Fatalf("%d bytes, %v after %s, asks %v", len(got), err, took, b.offsets())
				}
			})
		}
	}
}

// Replies that share a connection wait for each other on a slow line.
func TestWaitingForOthersOnAConnectionIsNotSilence(t *testing.T) {
	ctx := hurry(t, 200*time.Millisecond, 5*time.Second)
	b := breaks(t, true, 0, 10_000, func(w http.ResponseWriter, n int, rest []byte) bool {
		if n == 0 { // the busy one
			for part := range slices.Chunk(rest, 500) {
				w.Write(part)
				http.NewResponseController(w).Flush()
				time.Sleep(50 * time.Millisecond)
			}
			return true
		}
		time.Sleep(2 * stalledFor)
		w.Write(rest[:5000])
		http.NewResponseController(w).Flush()
		time.Sleep(2 * stalledFor)
		w.Write(rest[5000:])
		return true
	})
	d, err := New(Config{URL: b.server.URL, Token: token, Fingerprint: fingerprint(b.server)}).Open(ctx, "d")
	if err != nil {
		t.Fatal(err)
	}
	b.drive = d
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			if _, err := readings[0].read(ctx, b); err != nil {
				t.Error(err)
			}
		})
		for len(b.offsets()) == i {
			time.Sleep(time.Millisecond)
		}
	}
	wg.Wait()
	if len(b.offsets()) != 2 {
		t.Fatalf("asks %v", b.offsets())
	}
}
