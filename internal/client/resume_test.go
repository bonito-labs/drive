package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// breaking is a server whose block replies break off. reply writes the answer to
// ask number n and reports whether it is all there.
type breaking struct {
	server  *httptest.Server
	drive   api.Drive
	content []byte

	mu   sync.Mutex
	asks []int64 // the offsets
}

func (b *breaking) offsets() []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.asks)
}

func breaks(t *testing.T, http2 bool, patience time.Duration, size int, reply func(w http.ResponseWriter, n int, rest []byte) (whole bool)) *breaking {
	b := &breaking{content: make([]byte, size)}
	rand.NewChaCha8([32]byte{1}).Read(b.content)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.ProtoMajor == 2) != http2 {
			t.Errorf("asked over %s", r.Proto)
		}
		if !strings.Contains(r.URL.Path, "/blocks/") {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"d"}`)
			return
		}
		offset, _ := strconv.ParseInt(r.FormValue("offset"), 10, 64)
		length, _ := strconv.ParseInt(r.FormValue("length"), 10, 64)
		rest := b.content[offset:]
		if length >= 0 {
			rest = rest[:min(length, int64(len(rest)))]
		}
		b.mu.Lock()
		n := len(b.asks)
		b.asks = append(b.asks, offset)
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/octet-stream")
		if !reply(w, n, rest) {
			http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
	}))
	s.EnableHTTP2 = http2
	if http2 {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	b.server = s
	d, err := New(Config{URL: s.URL, Token: token, Patience: patience, HTTP: s.Client()}).Open(t.Context(), "d")
	if err != nil {
		t.Fatal(err)
	}
	b.drive = d
	return b
}

func (b *breaking) manifest() api.Manifest {
	m := api.Manifest{Entry: api.Entry{Path: "f", Size: int64(len(b.content))}}
	for part := range slices.Chunk(b.content, api.BlockSize) {
		m.Blocks = append(m.Blocks, api.HashBlock(part))
	}
	return m
}

type reading struct {
	name string
	read func(ctx context.Context, b *breaking) ([]byte, error)
}

// readings are the ways a whole block is read: by the mount, by get, by the
// server's own file replies and thumbnails, and by cat and export.
var readings = []reading{
	{"ReadBlock", func(ctx context.Context, b *breaking) ([]byte, error) {
		r, err := b.drive.ReadBlock(ctx, api.HashBlock(b.content), 0, -1)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	}},
	{"Download", func(ctx context.Context, b *breaking) ([]byte, error) {
		out := make([]byte, len(b.content))
		err := Download(ctx, b.drive, b.manifest(), downloadWriter(func(p []byte, off int64) (int, error) { return copy(out[off:], p), nil }))
		return out, err
	}},
	{"Reader", func(ctx context.Context, b *breaking) ([]byte, error) {
		r := NewReader(ctx, b.drive, b.manifest())
		defer r.Close()
		return io.ReadAll(r)
	}},
	{"api.Reader", func(ctx context.Context, b *breaking) ([]byte, error) {
		r, err := api.OpenFile(ctx, listed{b.drive, b.manifest()}, "f", 0)
		if err != nil {
			return nil, err
		}
		out := make([]byte, len(b.content))
		_, err = r.ReadAt(out, 0)
		return out, err
	}},
}

type listed struct {
	api.Drive
	m api.Manifest
}

func (l listed) Manifest(context.Context, string, int64) (api.Manifest, error) { return l.m, nil }

func TestDroppedBlockGoesOnWhereItStopped(t *testing.T) {
	const size, part = 1 << 20, 100_000
	for _, http2 := range []bool{false, true} {
		for _, patience := range []time.Duration{0, -1} {
			for _, way := range readings {
				t.Run(way.name+"/http2="+strconv.FormatBool(http2)+"/patience="+patience.String(), func(t *testing.T) {
					t.Parallel()
					b := breaks(t, http2, patience, size, func(w http.ResponseWriter, _ int, rest []byte) bool {
						n, _ := w.Write(rest[:min(part, len(rest))])
						return n == len(rest)
					})
					got, err := way.read(t.Context(), b)
					if err != nil || !bytes.Equal(got, b.content) {
						t.Fatalf("%d bytes, %v, asks %v", len(got), err, b.offsets())
					}
					var want []int64
					for at := int64(0); at < size; at += part {
						want = append(want, at)
					}
					if asks := b.offsets(); !slices.Equal(asks, want) {
						t.Fatalf("asked from %v, want %v", asks, want)
					}
				})
			}
		}
	}
}

func TestDroppedPartOfABlock(t *testing.T) {
	b := breaks(t, false, 0, 10_000, func(w http.ResponseWriter, n int, rest []byte) bool {
		w.Write(rest[:min(1000, len(rest))])
		return n > 1
	})
	r, err := b.drive.ReadBlock(t.Context(), api.HashBlock(b.content), 500, 3000)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, b.content[500:3500]) || !slices.Equal(b.offsets(), []int64{500, 1500, 2500}) {
		t.Fatalf("%d bytes, %v, asks %v", len(got), err, b.offsets())
	}
}

func TestLostEndOfAReplyIsNotAskedFor(t *testing.T) {
	for _, length := range []int64{-1, 5000} {
		b := breaks(t, false, 0, 5000, func(w http.ResponseWriter, _ int, rest []byte) bool {
			w.Write(rest)
			return false
		})
		r, err := b.drive.ReadBlock(t.Context(), api.HashBlock(b.content), 0, length)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || !bytes.Equal(got, b.content) || len(b.offsets()) != 1 {
			t.Fatalf("length %d: %d bytes, %v, asks %v", length, len(got), err, b.offsets())
		}
	}
}

func TestDroppedBlockGivesUpWithoutProgress(t *testing.T) {
	for patience, asks := range map[time.Duration]int{0: 6, -1: 2} {
		b := breaks(t, false, patience, 5000, func(w http.ResponseWriter, n int, rest []byte) bool {
			if n == 0 {
				w.Write(rest[:1000])
			}
			return false
		})
		_, err := readings[0].read(t.Context(), b)
		clear(t, err, api.CodeUnavailable, "Cannot reach")
		if got := b.offsets(); len(got) != asks || got[len(got)-1] != 1000 {
			t.Fatalf("patience %s: asks %v, want %d", patience, got, asks)
		}
	}
}

func TestDroppedBlockIsNotAskedForAgainOnceRefused(t *testing.T) {
	for status, code := range map[int]api.Code{401: api.CodeUnauthorized, 403: api.CodeForbidden, 404: api.CodeNotFound, 410: api.CodeNotFound} {
		b := breaks(t, false, 0, 5000, func(w http.ResponseWriter, n int, rest []byte) bool {
			if n == 0 {
				w.Write(rest[:1000])
				return false
			}
			w.WriteHeader(status)
			io.WriteString(w, `{"error":{"code":"`+string(code)+`","message":"m"}}`)
			return true
		})
		_, err := readings[0].read(t.Context(), b)
		clear(t, err, code)
		if len(b.offsets()) != 2 {
			t.Fatalf("%d: asks %v", status, b.offsets())
		}
	}
}

func TestDroppedBlockStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var at time.Time
	b := breaks(t, false, 0, 5000, func(w http.ResponseWriter, n int, rest []byte) bool {
		if n == 0 {
			w.Write(rest[:1000])
		}
		if n == 4 { // the next pause is at least 400 ms
			time.AfterFunc(50*time.Millisecond, func() { at = time.Now(); cancel() })
		}
		return false
	})
	_, err := readings[0].read(ctx, b)
	if !errors.Is(err, context.Canceled) || time.Since(at) > 300*time.Millisecond || len(b.offsets()) != 5 {
		t.Fatalf("%v after %s, asks %v", err, time.Since(at), b.offsets())
	}
}

func TestResumedBlockIsStillChecked(t *testing.T) {
	for _, way := range readings {
		for _, c := range []struct {
			name string
			rest func(all, rest []byte) []byte
		}{
			{"the server ignores the range", func(all, _ []byte) []byte { return all }},
			{"the content changed", func(_, rest []byte) []byte { return bytes.Repeat([]byte("x"), len(rest)) }},
		} {
			t.Run(way.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				var b *breaking
				b = breaks(t, false, 0, 200_000, func(w http.ResponseWriter, n int, rest []byte) bool {
					if n == 0 {
						w.Write(rest[:50_000])
						return false
					}
					w.Write(c.rest(b.content, rest))
					return true
				})
				_, err := way.read(t.Context(), b)
				clear(t, err, api.CodeInternal, "damaged")
			})
		}
	}
}
