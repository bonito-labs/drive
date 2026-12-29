package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
)

func TestLoginAgainEndsTheEarlierSignIn(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	to, err := url.Parse(a.saved(t).URL)
	if err != nil {
		t.Fatal(err)
	}
	var broken atomic.Bool
	ahead := httputil.NewSingleHostReverseProxy(to)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() && r.Method == http.MethodDelete {
			http.Error(w, "broken", http.StatusBadRequest)
			return
		}
		ahead.ServeHTTP(w, r)
	}))
	defer front.Close()

	b := newComputer(t)
	login := func() (config.Server, string) {
		t.Helper()
		var said safeBuffer
		status := make(chan int, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		env := Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &said, Getenv: func(k string) string { return b[k] }}
		go func() { status <- run(ctx, env, []string{"login", front.URL}) }()
		var found []string
		for found == nil {
			select {
			case s := <-status:
				t.Fatalf("login ended early with %d: %s", s, said.String())
			case <-time.After(10 * time.Millisecond):
			}
			found = regexp.MustCompile(`bonito approve (\S+)`).FindStringSubmatch(said.String())
		}
		a.ok(t, "approve", found[1], "--yes")
		if s := <-status; s != 0 {
			t.Fatalf("login: %d %s", s, said.String())
		}
		if n := len(b.config(t).Servers); n != 1 {
			t.Fatalf("%d servers are saved", n)
		}
		return b.saved(t), said.String()
	}
	works := func(s config.Server) bool {
		t.Helper()
		_, err := client.New(clientConfig(s)).Me(context.Background())
		if err != nil && api.CodeOf(err) != api.CodeUnauthorized {
			t.Fatal(err)
		}
		return err == nil
	}

	first, _ := login()
	made, err := client.New(clientConfig(first)).CreateToken(context.Background(), api.TokenRequest{Label: "helper", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	agent := first
	agent.Token = made.Secret

	second, said := login()
	if works(first) || !works(second) || !works(agent) || strings.Contains(said, "earlier sign-in") {
		t.Fatalf("after the second login the first works: %v, the second: %v, the agent: %v\n%s", works(first), works(second), works(agent), said)
	}

	broken.Store(true)
	third, said := login()
	if !works(third) || !works(second) || strings.Count(said, "The earlier sign-in of this computer may still work") != 1 {
		t.Fatalf("a login that could not end the earlier one: %s", said)
	}
}
