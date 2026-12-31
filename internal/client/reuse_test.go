package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type reuseServer struct {
	*httptest.Server
	drive    api.Drive
	manifest api.Manifest
	content  []byte
	conns    atomic.Int32
	asks     atomic.Int32
}

// reused serves one file. reply, if set, answers for block request n in place of
// the server.
func reused(t *testing.T, size int, patience time.Duration, reply func(w http.ResponseWriter, r *http.Request, n int, part []byte)) *reuseServer {
	t.Helper()
	s := &reuseServer{content: make([]byte, size)}
	rand.NewChaCha8([32]byte{1}).Read(s.content)
	s.manifest.Entry = api.Entry{Path: "f", Size: int64(size)}
	blocks := map[string][]byte{}
	for at := 0; at < size; at += api.BlockSize {
		part := s.content[at:min(at+api.BlockSize, size)]
		blocks[api.HashBlock(part)] = part
		s.manifest.Blocks = append(s.manifest.Blocks, api.HashBlock(part))
	}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hash, ok := strings.Cut(r.URL.Path, "/blocks/")
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"d"}`)
			return
		}
		offset, _ := strconv.ParseInt(r.FormValue("offset"), 10, 64)
		length, _ := strconv.ParseInt(r.FormValue("length"), 10, 64)
		part := blocks[hash][offset:]
		if length >= 0 {
			part = part[:min(length, int64(len(part)))]
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		n := int(s.asks.Add(1))
		if reply != nil {
			reply(w, r, n, part)
			return
		}
		io.Copy(w, bytes.NewReader(part))
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			s.conns.Add(1)
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	d, err := New(Config{URL: s.URL, Token: token, Patience: patience}).Open(t.Context(), "d")
	if err != nil {
		t.Fatal(err)
	}
	s.drive = d
	return s
}

// part reads n bytes of block i and closes the reply.
func (s *reuseServer) part(ctx context.Context, i, n int) ([]byte, error) {
	r, err := s.drive.ReadBlock(ctx, s.manifest.Blocks[i], 0, int64(n))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	got := make([]byte, n)
	n, err = io.ReadFull(r, got)
	return got[:n], err
}

func TestBlockReadsShareAConnection(t *testing.T) {
	const size = 5*api.BlockSize + 100_000
	for name, read := range map[string]func(s *reuseServer) ([]byte, error){
		"cat and export": func(s *reuseServer) ([]byte, error) {
			r, err := api.OpenFile(t.Context(), manifestDrive{s.drive, s.manifest}, "f", 0)
			if err != nil {
				return nil, err
			}
			out := make([]byte, size)
			_, err = r.ReadAt(out, 0)
			return out, err
		},
		"ReadAt": func(s *reuseServer) ([]byte, error) {
			out := make([]byte, size)
			_, err := NewReader(t.Context(), s.drive, s.manifest).ReadAt(out, 0)
			return out, err
		},
		"Read": func(s *reuseServer) ([]byte, error) {
			r := NewReader(t.Context(), s.drive, s.manifest)
			defer r.Close()
			return io.ReadAll(r)
		},
		"get": func(s *reuseServer) ([]byte, error) {
			out := make([]byte, size)
			for i := range s.manifest.Blocks { // one block at a time, to need one connection
				at := i * api.BlockSize
				one := api.Manifest{Entry: api.Entry{Size: api.BlockLen(size, int64(i))}, Blocks: s.manifest.Blocks[i : i+1]}
				if err := Download(t.Context(), s.drive, one, downloadWriter(func(p []byte, off int64) (int, error) {
					return copy(out[int64(at)+off:], p), nil
				})); err != nil {
					return nil, err
				}
			}
			return out, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := reused(t, size, 0, nil)
			got, err := read(s)
			if err != nil || !bytes.Equal(got, s.content) {
				t.Fatalf("%d bytes, %v", len(got), err)
			}
			if n := s.conns.Load(); n != 1 {
				t.Errorf("%d connections for %d blocks", n, len(s.manifest.Blocks))
			}
		})
	}
}

type manifestDrive struct {
	api.Drive
	m api.Manifest
}

func (d manifestDrive) Manifest(context.Context, string, int64) (api.Manifest, error) {
	return d.m, nil
}

func TestClosingEarlyDoesNotWaitForTheRest(t *testing.T) {
	gone := make(chan struct{}, 1)
	s := reused(t, 1<<20, 0, func(w http.ResponseWriter, r *http.Request, n int, part []byte) {
		if n > 1 {
			w.Write(part)
			return
		}
		w.Write(part[:len(part)-1])
		w.(http.Flusher).Flush()
		<-r.Context().Done() // the last byte never comes
		gone <- struct{}{}
	})
	r, err := s.drive.ReadBlock(t.Context(), s.manifest.Blocks[0], 0, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, r, 1<<20-1); err != nil {
		t.Fatal(err)
	}
	r.Close()
	<-gone
	if got, err := s.part(t.Context(), 0, 1000); err != nil || !bytes.Equal(got, s.content[:1000]) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

type readCount struct {
	io.Reader
	reads, closes int
}

func (r *readCount) Read(p []byte) (int, error) { r.reads++; return r.Reader.Read(p) }
func (r *readCount) Close() error               { r.closes++; return nil }

func TestCloseReadsOnOnlyOnceAllIsHere(t *testing.T) {
	for _, c := range []struct{ asked, read, after int }{
		{100, 99, 0},
		{100, 0, 0},
		{-1, 100, 0},
		{100, 100, 1},
	} {
		body := &readCount{Reader: strings.NewReader(strings.Repeat("x", 1<<20))}
		r := &counted{body, int64(c.asked)}
		if c.read > 0 {
			if _, err := io.ReadFull(r, make([]byte, c.read)); err != nil {
				t.Fatal(err)
			}
		}
		before, left := body.reads, body.Reader.(*strings.Reader).Len()
		r.Close()
		if took := left - body.Reader.(*strings.Reader).Len(); body.reads-before != c.after || took != c.after || body.closes == 0 {
			t.Errorf("%+v: %d reads, %d bytes, %d closes", c, body.reads-before, took, body.closes)
		}
	}
}

func TestAReplyThatDoesNotEndIsLeft(t *testing.T) {
	for _, patience := range []time.Duration{0, -1} {
		s := reused(t, 100_000, patience, func(w http.ResponseWriter, r *http.Request, n int, part []byte) {
			w.Write(part)
			if n == 1 {
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
		})
		start := time.Now()
		for range 2 {
			if got, err := s.part(t.Context(), 0, 100_000); err != nil || !bytes.Equal(got, s.content) {
				t.Fatalf("%d bytes, %v", len(got), err)
			}
		}
		if took := time.Since(start); took < endWait || took > 5*time.Second || s.conns.Load() != 2 {
			t.Errorf("took %s with %d connections", took, s.conns.Load())
		}
	}
}

func TestCancelEndsTheWaitForTheEnd(t *testing.T) {
	stop := make(chan struct{})
	s := reused(t, 1000, 0, func(w http.ResponseWriter, r *http.Request, _ int, part []byte) {
		w.Write(part)
		w.(http.Flusher).Flush()
		<-stop
	})
	defer close(stop)
	ctx, cancel := context.WithCancel(t.Context())
	r, err := s.drive.ReadBlock(ctx, s.manifest.Blocks[0], 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(r, make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	cancel()
	body := r.(*block).ReadCloser.(*counted)
	if _, err := body.ReadCloser.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Errorf("read on after the cancel: %v", err)
	}
	r.Close()
}

func isDamaged(t *testing.T, err error) {
	t.Helper()
	clear(t, err, api.CodeInternal, "damaged or cut short")
}

func TestABadReplyLeavesNoConnectionBehind(t *testing.T) {
	for _, c := range []struct {
		name string
		bad  func(w http.ResponseWriter, part []byte)
		want func(t *testing.T, err error)
	}{
		{"longer than asked", func(w http.ResponseWriter, part []byte) { w.Write(part); w.Write(part) }, func(t *testing.T, err error) {
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"cut short", func(w http.ResponseWriter, part []byte) { w.Write(part[:5000]) }, isDamaged},
		{"cut off", func(w http.ResponseWriter, part []byte) {
			w.Write(part[:5000])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}, func(*testing.T, error) {}},
		{"other bytes", func(w http.ResponseWriter, part []byte) { w.Write(make([]byte, len(part))) }, isDamaged},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := reused(t, 100_000, 0, func(w http.ResponseWriter, _ *http.Request, n int, part []byte) {
				if n == 1 {
					c.bad(w, part)
					return
				}
				w.Write(part)
			})
			r := NewReader(t.Context(), s.drive, s.manifest)
			got := make([]byte, 100_000)
			_, err := r.ReadAt(got, 0)
			c.want(t, err)
			for range 3 {
				if _, err := r.ReadAt(got, 0); err != nil || !bytes.Equal(got, s.content) {
					t.Fatalf("the next read: %v", err)
				}
			}
		})
	}
}

func TestReadAfterTheServerClosedTheConnection(t *testing.T) {
	for _, patience := range []time.Duration{0, -1} {
		s := reused(t, 100_000, patience, nil)
		for i := range 20 {
			if got, err := s.part(t.Context(), 0, 100_000); err != nil || !bytes.Equal(got, s.content) {
				t.Fatalf("patience %s, read %d: %d bytes, %v", patience, i, len(got), err)
			}
			s.CloseClientConnections()
		}
	}
}
