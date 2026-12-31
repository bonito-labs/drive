package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestWaitsWhileTheServerWorks(t *testing.T) {
	was := silentFor
	silentFor = 300 * time.Millisecond
	defer func() { silentFor = was }()
	for _, says := range []bool{true, false} {
		_, a := serve(t, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			if r.Header.Get(api.WaitHeader) == "" {
				t.Error("the client did not say that it can wait")
			}
			for range 20 {
				if says {
					w.WriteHeader(http.StatusProcessing)
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"d"}`)
		})
		d, err := a.CreateDrive(t.Context(), "d")
		if says && (err != nil || d.ID != "d") {
			t.Fatalf("gave up on a server that was still working: %+v, %v", d, err)
		}
		if !says {
			clear(t, err, api.CodeUnavailable, "Lost the connection")
		}
	}
}

// uploader is a transport whose first connection turns out to be closed, and
// that then takes long to send the request on another one.
type uploader struct{ next http.RoundTripper }

func (u uploader) RoundTrip(r *http.Request) (*http.Response, error) {
	httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrClosedPipe})
	select {
	case <-time.After(3 * silentFor):
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	return u.next.RoundTrip(r)
}

func TestWaitsWhileARequestIsSentAgain(t *testing.T) {
	was := silentFor
	silentFor = 100 * time.Millisecond
	defer func() { silentFor = was }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"d"}`)
	}))
	defer server.Close()
	a := New(Config{URL: server.URL, Token: "t", Patience: -1, HTTP: &http.Client{Transport: uploader{http.DefaultTransport}}})
	if d, err := a.CreateDrive(t.Context(), "d"); err != nil || d.ID != "d" {
		t.Fatal(d, err)
	}
}
