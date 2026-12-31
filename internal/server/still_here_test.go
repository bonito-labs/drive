package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// slowAccounts takes its time over every request.
type slowAccounts struct{ Backend }

func (s slowAccounts) Account(secret, session string) (api.Account, error) {
	time.Sleep(200 * time.Millisecond)
	return s.Backend.Account(secret, session)
}

func TestSaysThatALongChangeIsStillBeingMade(t *testing.T) {
	was := stillHereEvery
	stillHereEvery = 20 * time.Millisecond
	defer func() { stillHereEvery = was }()
	s, _ := start(t)
	owner, err := s.Store.Setup(t.Context(), "Boss", "setup")
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(newHandler(slowAccounts{serverBackend{storeBackend{s.Store, s.live}, s}}))
	defer web.Close()
	for _, asks := range []bool{true, false} {
		var said atomic.Int32
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			if code != http.StatusProcessing {
				t.Errorf("got %d", code)
			}
			said.Add(1)
			return nil
		}})
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, web.URL+"/v1/drives", strings.NewReader(fmt.Sprintf(`{"name":"asks %v"}`, asks)))
		r.Header.Set("Authorization", "Bearer "+owner.Secret)
		r.Header.Set("Content-Type", "application/json")
		if asks {
			r.Header.Set(api.WaitHeader, "1")
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("got %s with %v", resp.Status, resp.Header)
		}
		if (said.Load() > 1) != asks {
			t.Fatalf("asked %v, and heard %d times that it still works", asks, said.Load())
		}
	}
}

// Some proxies, such as nginx, take the first 102 for the answer.
func TestSaysNothingEarlyToAProxy(t *testing.T) {
	was := stillHereEvery
	stillHereEvery = time.Millisecond
	defer func() { stillHereEvery = was }()
	s, _ := start(t)
	web := httptest.NewServer(s)
	defer web.Close()
	heard := func(headers ...string) (early bool) {
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{Got1xxResponse: func(int, textproto.MIMEHeader) error {
			early = true
			return nil
		}})
		body, more := io.Pipe()
		time.AfterFunc(100*time.Millisecond, func() { more.Close() })
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, web.URL+"/v1/join/preview", body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(api.WaitHeader, "1")
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return early
	}
	if !heard() {
		t.Error("nothing without a proxy")
	}
	for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "Forwarded", "Via"} {
		if heard(name, "x") {
			t.Errorf("early answer with %s", name)
		}
	}
	s.behindProxy.Store(true)
	if heard() {
		t.Error("early answer with --behind-proxy")
	}
}
