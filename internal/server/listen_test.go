package server

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/privatefile"
)

// listening serves a data folder on free ports of 127.0.0.1 until stop is called.
func listening(t *testing.T, data string, opt Listen) (s *Server, local string, stop func()) {
	t.Helper()
	s, err := New(Config{Data: data, Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan string, 1)
	opt.Local, opt.Ready = "127.0.0.1:0", func(url string) error { ready <- url; return nil }
	switch opt.LAN {
	case "":
		opt.LAN = "127.0.0.1:0"
	case "-":
		opt.LAN = ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, opt) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(stopWait + 3*time.Second):
			t.Fatal("did not stop")
		}
	}
	t.Cleanup(stop)
	select {
	case local = <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	return s, local, stop
}

func TestLocalOnlyOnThisComputer(t *testing.T) {
	s, err := New(Config{Data: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// A context that has ended, so that a wrong answer cannot leave it listening.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, address := range []string{"0.0.0.0:0", ":0", "192.0.2.7:0", "example.com:0"} {
		if err := s.Serve(ctx, Listen{Local: address}); err == nil || !strings.Contains(err.Error(), "--lan") {
			t.Errorf("%s: %v", address, err)
		}
	}
	if _, err := s.Share(context.Background(), true); api.CodeOf(err) != api.CodeUnavailable {
		t.Errorf("shared a server that does not listen: %v", err)
	}
}

func TestShare(t *testing.T) {
	data := t.TempDir()
	ctx := context.Background()
	s, local, stop := listening(t, data, Listen{Instance: "run-1"})
	if p := s.Place(); p.URL != local || p.Fingerprint != "" {
		t.Fatalf("place before sharing: %+v", p)
	}
	resp, err := http.Get(local + "/v1/me")
	if err != nil || resp.Header.Get(InstanceHeader) != "run-1" {
		t.Fatalf("instance: %v %v", resp, err)
	}
	resp.Body.Close()

	place, err := s.Share(ctx, true)
	if err != nil || !strings.HasPrefix(place.URL, "https://127.0.0.1:") || place.Fingerprint == "" {
		t.Fatalf("share: %+v %v", place, err)
	}
	for _, name := range []string{localKey, "tls.key", "tls.crt"} {
		if err := privatefile.CheckFile(filepath.Join(data, name)); err != nil {
			t.Error(err)
		}
	}
	address := strings.TrimPrefix(place.URL, "https://")
	conn, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	cert := conn.ConnectionState().PeerCertificates[0]
	if client.Fingerprint(cert) != place.Fingerprint || cert.NotAfter.Before(time.Now().AddDate(10, 0, 0)) || conn.ConnectionState().NegotiatedProtocol != "h2" {
		t.Errorf("certificate or protocol: %v %q", cert.NotAfter, conn.ConnectionState().NegotiatedProtocol)
	}
	conn.Close()
	if old, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS11}); err == nil {
		old.Close()
		t.Error("TLS 1.1 was accepted")
	}

	if _, err := s.Share(ctx, false); err != nil {
		t.Fatal(err)
	}
	if c, err := net.Dial("tcp", address); err == nil {
		c.Close()
		t.Error("still listening after share off")
	}
	if s.Place().URL != local {
		t.Errorf("place after share off: %+v", s.Place())
	}
	again, err := s.Share(ctx, true)
	if err != nil || again != place {
		t.Fatalf("shared again elsewhere: %+v %v", again, err)
	}

	// Someone else has the port at the next start: another is taken and kept.
	stop()
	taken, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	s, _, stop = listening(t, data, Listen{})
	moved := s.Place()
	if !s.Shared() || moved.URL == place.URL || moved.Fingerprint != place.Fingerprint {
		t.Fatalf("after a restart with the port taken: %+v", moved)
	}
	stop()
	s, _, stop = listening(t, data, Listen{LAN: "-"})
	if p := s.Place(); !strings.HasPrefix(p.URL, "https://127.0.0.1:") {
		t.Fatalf("the chosen address was forgotten: %+v", p)
	}
	stop()
	s, _, _ = listening(t, data, Listen{URL: "https://drive.example.com"})
	if p := s.Place(); p.URL != "https://drive.example.com" || p.Fingerprint != "" || !s.Shared() {
		t.Fatalf("with a public address: %+v", p)
	}
}

func TestStopEndsStreams(t *testing.T) {
	ctx := context.Background()
	s, local, stop := listening(t, t.TempDir(), Listen{})
	made, err := s.Store.Setup(ctx, "Ann", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	account := client.New(client.Config{URL: local, Token: made.Secret})
	if _, err := account.CreateDrive(ctx, "Drive"); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, local+"/v1/drives/Drive/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+made.Secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("events: %v %v", resp, err)
	}
	defer resp.Body.Close()
	ended := make(chan struct{})
	go func() { io.Copy(io.Discard, resp.Body); close(ended) }()
	start := time.Now()
	stop()
	<-ended
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("an open stream held up the stop for %v", took)
	}
}

func TestShareIsForTheAdmin(t *testing.T) {
	ctx := context.Background()
	s, local, _ := listening(t, t.TempDir(), Listen{})
	admin, err := s.Store.Setup(ctx, "Ann", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	guest, err := s.Store.AddUser(ctx, api.User{Name: "Bo"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Store.Issue(ctx, guest.ID, api.TokenRequest{Label: "bo", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.Account(admin.Secret)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := account.CreateToken(ctx, api.TokenRequest{Label: "bot", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		token, method, body string
		status              int
	}{
		{"", "POST", `{"share":true}`, 401},
		{other.Secret, "GET", "", 403},
		{other.Secret, "POST", `{"share":true}`, 403},
		{agent.Secret, "POST", `{"share":true}`, 403},
		{admin.Secret, "POST", `{}`, 400},
		{admin.Secret, "GET", "", 200},
	} {
		req, err := http.NewRequest(tt.method, local+"/v1/server", strings.NewReader(tt.body))
		if err != nil {
			t.Fatal(err)
		}
		if tt.token != "" {
			req.Header.Set("Authorization", "Bearer "+tt.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tt.status {
			t.Errorf("%+v: got %d", tt, resp.StatusCode)
		}
	}
	if s.Shared() {
		t.Error("someone who may not turned sharing on")
	}
}

func TestBehindAProxy(t *testing.T) {
	for in, want := range map[string]string{"0.0.0.0:7": "127.0.0.1:7", "[::]:7": "127.0.0.1:7", "10.0.0.1:7": "10.0.0.1:7"} {
		if got := reachable(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	s, local, _ := listening(t, t.TempDir(), Listen{BehindProxy: true, URL: "https://drive.example.com"})
	ctx := context.Background()
	if _, err := s.Share(ctx, true); api.CodeOf(err) != api.CodeInvalid {
		t.Error("shared past the proxy:", err)
	}
	token, err := s.Store.Setup(ctx, "Ada", "server")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		host, origin string
		status       int
	}{
		{"drive.example.com", "https://drive.example.com", http.StatusNoContent},
		{"drive.example.com", "http://drive.example.com", http.StatusForbidden},
		{"drive.example.com", "https://evil.example.com", http.StatusForbidden},
		{"localhost", "https://localhost", http.StatusForbidden},
	} {
		link, err := client.SignInLink(ctx, client.Config{URL: local, Token: token.Secret}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		l, err := client.ParseLink(link.URL)
		if err != nil || l.URL != "https://drive.example.com" {
			t.Fatal(link.URL, err)
		}
		r, _ := http.NewRequest("POST", local+"/v1/session", strings.NewReader(`{"code":"`+l.Code+`"}`))
		r.Host = x.host
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", x.origin)
		r.Header.Set("Bonito-Console", "1")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != x.status {
			t.Errorf("%v: %s", x, resp.Status)
		}
		for _, c := range resp.Cookies() {
			if !c.Secure {
				t.Error("the cookie may travel without encryption")
			}
		}
	}
}
