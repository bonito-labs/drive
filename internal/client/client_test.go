package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

const token = "bon_secret"

func serve(t *testing.T, h http.HandlerFunc) (*httptest.Server, api.Account) {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s, New(Config{URL: s.URL, Token: token})
}

func open(t *testing.T, events http.HandlerFunc) api.Drive {
	_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			events(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"d"}`)
	})
	d, err := a.Open(t.Context(), "d")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func clear(t *testing.T, err error, code api.Code, words ...string) {
	t.Helper()
	if api.CodeOf(err) != code || strings.Contains(err.Error(), token) {
		t.Fatalf("got %v, want %s", err, code)
	}
	for _, word := range words {
		if !strings.Contains(err.Error(), word) {
			t.Fatalf("%v does not say %q", err, word)
		}
	}
}

func TestRedirectKeepsTheToken(t *testing.T) {
	var reached atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer other.Close()
	_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	_, err := a.Me(t.Context())
	clear(t, err, api.CodeInvalid, "redirects to "+other.URL)
	if reached.Load() {
		t.Fatal("followed the redirect")
	}
}

func TestNotBonito(t *testing.T) {
	for _, status := range []int{200, 404, 502} {
		_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(status)
			io.WriteString(w, "<html>"+r.Header.Get("Authorization"))
		})
		b := a.(*conn)
		b.patience = -1
		_, err := a.Me(t.Context())
		code := api.CodeInvalid
		if status >= 500 {
			code = api.CodeUnavailable
		}
		clear(t, err, code, "not as a Bonito server", fmt.Sprint(status))
	}
}

func TestRefusalKeepsItsFields(t *testing.T) {
	_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		io.WriteString(w, `{"error":{"code":"stale","message":"m","op":2,"current":{"rev":7},"blocks":["h"]}}`)
	})
	_, err := a.Me(t.Context())
	var refusal *api.Error
	if !errors.As(err, &refusal) || refusal.Op != 2 || refusal.Current.Rev != 7 || len(refusal.Blocks) != 1 {
		t.Fatalf("%#v", err)
	}
}

func TestRetries(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(api.Account) error
		want int32
	}{
		{"get", func(a api.Account) error { _, err := a.Me(context.Background()); return err }, 3},
		{"post", func(a api.Account) error { _, err := a.CreateDrive(context.Background(), "x"); return err }, 1},
		{"delete", func(a api.Account) error { return a.DeleteDrive(context.Background(), "x") }, 1},
	} {
		var tries atomic.Int32
		_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if tries.Add(1) < 3 {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, "{}")
		})
		c.call(a)
		if tries.Load() != c.want {
			t.Errorf("%s: %d tries, want %d", c.name, tries.Load(), c.want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	var tries atomic.Int32
	_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
	})
	start := time.Now()
	if _, err := a.Me(t.Context()); err != nil || time.Since(start) < time.Second {
		t.Fatal(err, time.Since(start))
	}
}

func TestUnreachable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	start := time.Now()
	_, err = New(Config{URL: "http://" + addr, Token: token, Patience: 300 * time.Millisecond}).Me(t.Context())
	clear(t, err, api.CodeUnavailable, addr, "Check")
	var refusal *api.Error
	if !errors.As(err, &refusal) || !refusal.NoAnswer {
		t.Errorf("not marked as no answer: %#v", err)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Error("did not retry")
	}
	err = New(Config{URL: "http://" + addr, Token: token, Patience: -1}).DeleteDrive(t.Context(), "x")
	clear(t, err, api.CodeUnavailable, addr)
	if strings.Contains(err.Error(), "may or may not") {
		t.Error("nothing was sent:", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := New(Config{URL: "http://" + addr, Token: token}).Me(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}

	// A change sent before the server came up is sent once it has.
	go func() {
		time.Sleep(200 * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			return
		}
		s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}
		t.Cleanup(func() { s.Close() })
		s.Serve(l)
	}()
	if err := New(Config{URL: "http://" + addr, Token: token}).DeleteDrive(t.Context(), "x"); err != nil {
		t.Error(err)
	}
}

func TestLostReplyIsNotCalledSafe(t *testing.T) {
	var s *httptest.Server
	s, a := serve(t, func(http.ResponseWriter, *http.Request) {
		s.Listener.Close()
		panic(http.ErrAbortHandler)
	})
	a.(*conn).patience = 300 * time.Millisecond
	d := &remote{c: a.(*conn), path: "/v1/drives/d"}
	_, err := d.Commit(t.Context(), api.CommitRequest{Key: "k"})
	clear(t, err, api.CodeUnavailable, "may or may not")
}

func TestBadTokenStaysOutOfErrors(t *testing.T) {
	_, err := New(Config{URL: "http://localhost:1", Token: token + "\n"}).Me(t.Context())
	clear(t, err, api.CodeInvalid)
}

func event(w http.ResponseWriter, seq int) {
	fmt.Fprintf(w, "id: %d\nevent: seq\ndata: {\"seq\":%d}\n\n", seq, seq)
}

func closes(t *testing.T, seqs <-chan int64) {
	t.Helper()
	select {
	case seq, ok := <-seqs:
		if ok {
			t.Fatal("got", seq)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still open")
	}
}

func TestWatchKeepsOnlyTheNewest(t *testing.T) {
	sent := make(chan struct{})
	d := open(t, func(w http.ResponseWriter, r *http.Request) {
		for seq := 1; seq <= 100; seq++ {
			event(w, seq)
		}
		io.WriteString(w, "data: "+strings.Repeat("x", 1<<20)+"\n")
		event(w, 101)
		close(sent)
	})
	seqs, err := d.Watch(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	<-sent
	time.Sleep(200 * time.Millisecond)
	if seq := <-seqs; seq != 101 {
		t.Fatal("got", seq)
	}
	closes(t, seqs)
}

func TestWatchGivesUpOnSilence(t *testing.T) {
	old := silence
	silence = 100 * time.Millisecond
	defer func() { silence = old }()
	d := open(t, func(w http.ResponseWriter, r *http.Request) {
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	seqs, err := d.Watch(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	closes(t, seqs)
}

func TestWatchSaysWhyItCannotStart(t *testing.T) {
	d := open(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(403)
		io.WriteString(w, `{"error":{"code":"forbidden","message":"no"}}`)
	})
	_, err := d.Watch(t.Context(), 0)
	clear(t, err, api.CodeForbidden)
}

func TestRefusalSizeLimit(t *testing.T) {
	const reply = `{"error":{"code":"not_found","message":"missing"}}`
	body := reply + strings.Repeat(" ", maxRefusal-len(reply))
	for name, extra := range map[string]string{"at limit": "", "extra whitespace": " ", "trailing data": "!"} {
		t.Run(name, func(t *testing.T) {
			_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, body+extra)
			})
			_, err := a.Me(t.Context())
			if extra == "" {
				clear(t, err, api.CodeNotFound, "missing")
			} else {
				clear(t, err, api.CodeInvalid, "not as a Bonito server")
			}
		})
	}
}
