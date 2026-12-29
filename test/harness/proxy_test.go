//go:build unix

package harness

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func proxied(t *testing.T) (*Proxy, *http.Client, *atomic.Int32) {
	t.Helper()
	handled := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		handled.Add(1)
		if r.URL.Path == "/big" {
			w.Write([]byte(strings.Repeat("x", 1<<20)))
			return
		}
		w.Write(append([]byte("got "), body...))
	}))
	t.Cleanup(server.Close)
	p, err := NewProxy(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return p, &http.Client{Transport: transport, Timeout: 10 * time.Second}, handled
}

func post(c *http.Client, url, body string) (string, error) {
	r, err := c.Post(url, "text/plain", strings.NewReader(body))
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	return string(data), err
}

func want(t *testing.T, c *http.Client, url string) {
	t.Helper()
	got, err := post(c, url, "a")
	if err != nil || got != "got a" {
		t.Fatalf("request through the proxy: %q, %v", got, err)
	}
}

func TestProxyForwardsAndCounts(t *testing.T) {
	p, c, _ := proxied(t)
	want(t, c, p.URL)
	sent, received := p.Bytes(FromClient), p.Bytes(FromServer)
	if sent == 0 || received == 0 {
		t.Fatalf("counted %d sent, %d received", sent, received)
	}
	if _, err := post(c, p.URL+"/big", ""); err != nil {
		t.Fatal(err)
	}
	if got := p.Bytes(FromServer) - received; got < 1<<20 || got > 1<<20+4096 {
		t.Fatalf("a 1 MiB reply counted as %d bytes", got)
	}
}

func TestProxyCutAndHeal(t *testing.T) {
	p, c, handled := proxied(t)
	want(t, c, p.URL)
	p.Cut()
	if got, err := post(c, p.URL, "b"); err == nil {
		t.Fatalf("a cut proxy answered %q", got)
	}
	if handled.Load() != 1 {
		t.Fatalf("a request crossed a cut proxy")
	}
	p.Heal()
	want(t, c, p.URL)
}

func TestProxyLosesOneReply(t *testing.T) {
	p, c, handled := proxied(t)
	for _, after := range []int64{0, 7} {
		before := handled.Load()
		p.CutAfter(FromServer, after)
		// POST is not retried by the transport, so the loss shows.
		if got, err := post(c, p.URL, "lost"); err == nil {
			t.Fatalf("the reply arrived: %q", got)
		}
		if handled.Load() != before+1 {
			t.Fatalf("the server handled %d requests, want one more than %d", handled.Load(), before)
		}
		want(t, c, p.URL)
	}
}

func TestProxyCutsARequest(t *testing.T) {
	p, c, handled := proxied(t)
	p.CutAfter(FromClient, 10)
	if _, err := post(c, p.URL, "never"); err == nil {
		t.Fatal("a cut request was answered")
	}
	if handled.Load() != 0 || p.Bytes(FromClient) != 10 {
		t.Fatalf("handled %d, forwarded %d bytes", handled.Load(), p.Bytes(FromClient))
	}
}

func TestProxyDelay(t *testing.T) {
	p, c, _ := proxied(t)
	p.Delay(100 * time.Millisecond)
	start := time.Now()
	want(t, c, p.URL)
	if took := time.Since(start); took < 200*time.Millisecond {
		t.Fatalf("a round trip with 100ms each way took %s", took)
	}
	// Delay must not throttle: 1 MiB is many chunks.
	start = time.Now()
	if _, err := post(c, p.URL+"/big", ""); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("1 MiB with a delay took %s", took)
	}
}

func TestProxyBlackhole(t *testing.T) {
	p, c, handled := proxied(t)
	want(t, c, p.URL) // leaves an open connection for reuse
	p.Blackhole()
	for _, client := range []*http.Client{c, {Transport: &http.Transport{DisableKeepAlives: true}}} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		request, _ := http.NewRequestWithContext(ctx, "GET", p.URL, nil)
		_, err := client.Do(request)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a blackholed request ended with %v", err)
		}
	}
	if handled.Load() != 1 {
		t.Fatal("a request crossed a blackhole")
	}
	p.Heal()
	want(t, c, p.URL)
}

func TestProxyUnderLoad(t *testing.T) {
	p, c, _ := proxied(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					post(c, p.URL, "x")
					p.Bytes(FromServer)
				}
			}
		})
	}
	for range 20 {
		p.Cut()
		p.Heal()
		p.Delay(time.Millisecond)
		p.CutAfter(FromServer, 3)
		p.Blackhole()
		time.Sleep(2 * time.Millisecond)
		p.Heal()
	}
	close(stop)
	c.CloseIdleConnections()
	wg.Wait()
	want(t, c, p.URL)
}

func TestProxyCloseEndsHeldConnections(t *testing.T) {
	p, _, _ := proxied(t)
	p.Blackhole()
	conn, err := net.Dial("tcp", strings.TrimPrefix(p.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(50 * time.Millisecond)
	p.Close()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("read after Close: %v", err)
	}
	var timeout net.Error
	if _, err := conn.Read(make([]byte, 1)); errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatal("Close left a held connection open")
	}
}
