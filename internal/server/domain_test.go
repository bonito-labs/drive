package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/privatefile"
)

const testDomain = "drive.example.test"

// noAuthority is an ACME address nothing listens on. Every test with a domain
// names one, so that none can ever ask Let's Encrypt.
const noAuthority = "http://127.0.0.1:1/dir"

func here(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func domainListen(t *testing.T) Listen {
	return Listen{Domain: testDomain, HTTPS: freePort(t), HTTP: freePort(t), ACME: ACME{URL: noAuthority, Lookup: here}, LAN: "-"}
}

// seed puts a certificate where autocert would have put one it was given.
func seed(t *testing.T, data string, notAfter time.Time) *x509.CertPool {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: testDomain}, DNSNames: []string{testDomain},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file := append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	p, err := newPublic(testDomain, data, ACME{URL: noAuthority, Lookup: here})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.manager.Cache.Put(t.Context(), testDomain, file); err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return pool
}

// visit is a client that finds the test domain at address and follows no redirects.
func visit(address string, roots *x509.CertPool) *http.Client {
	t := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	}
	return &http.Client{Transport: t, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func handshake(address, name string, roots *x509.CertPool) error {
	conn, err := tls.Dial("tcp", address, &tls.Config{ServerName: name, RootCAs: roots})
	if err == nil {
		conn.Close()
	}
	return err
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func TestDomainServes(t *testing.T) {
	data := t.TempDir()
	roots := seed(t, data, time.Now().Add(90*24*time.Hour))
	opt := domainListen(t)
	ctx := context.Background()
	s, local, stop := listening(t, data, opt)

	if p := s.Place(); p.URL != "https://"+testDomain || p.Fingerprint != "" {
		t.Fatalf("place: %+v", p)
	}
	eventually(t, "no certificate from the cache", func() bool { return handshake(opt.HTTPS, testDomain, roots) == nil })
	if HasCertificate(data, testDomain) != true || HasCertificate(data, "other.example.test") {
		t.Error("HasCertificate")
	}

	resp, err := visit(opt.HTTPS, roots).Get("https://" + testDomain + "/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusUnauthorized || resp.Header.Get(InstanceHeader) != "" {
		t.Errorf("https: %s %d", resp.Proto, resp.StatusCode)
	}
	for name, ask := range map[string]string{"another name": "other.example.test", "no name": ""} {
		conn, err := tls.Dial("tcp", opt.HTTPS, &tls.Config{ServerName: ask, InsecureSkipVerify: true})
		if err == nil {
			conn.Close()
			t.Errorf("%s got a certificate", name)
		}
	}

	// Events arrive over HTTP/2 as they happen.
	token, err := s.Store.Setup(ctx, "Owner", "here")
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.Account(token.Secret)
	if err != nil {
		t.Fatal(err)
	}
	info, err := account.CreateDrive(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "https://"+testDomain+"/v1/drives/"+info.ID+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+token.Secret)
	stream, err := visit(opt.HTTPS, roots).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.ProtoMajor != 2 || stream.StatusCode != http.StatusOK {
		t.Fatalf("events: %s %d", stream.Proto, stream.StatusCode)
	}
	first := make([]byte, 1)
	if _, err := io.ReadFull(stream.Body, first); err != nil {
		t.Errorf("nothing arrived on the stream: %v", err)
	}

	// Port 80 forwards to https and serves nothing itself.
	clear := visit(opt.HTTP, nil)
	for _, c := range []struct {
		method, url string
		status      int
		location    string
	}{
		{"GET", "http://" + testDomain + "/v1/me?a=1", 301, "https://" + testDomain + "/v1/me?a=1"},
		{"HEAD", "http://DRIVE.example.test./join", 301, "https://" + testDomain + "/join"},
		{"GET", "http://other.example.test/v1/me", 404, ""},
		{"GET", "http://127.0.0.1/", 404, ""},
		{"POST", "http://" + testDomain + "/v1/session", 400, ""},
		{"DELETE", "http://" + testDomain + "/v1/session", 400, ""},
		{"GET", "http://" + testDomain + "/.well-known/acme-challenge/none", 404, ""},
		{"GET", "http://other.example.test/.well-known/acme-challenge/none", 403, ""},
	} {
		req, _ := http.NewRequest(c.method, c.url, strings.NewReader("{}"))
		resp, err := clear.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.status || resp.Header.Get("Location") != c.location {
			t.Errorf("%s %s: %d %q", c.method, c.url, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	// The local listener is as it was.
	if resp, err := http.Get(local + "/v1/me"); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("local: %v %v", resp, err)
	}
	if _, err := s.Share(ctx, true); api.CodeOf(err) != api.CodeInvalid || !strings.Contains(err.Error(), "https://"+testDomain) || s.Shared() {
		t.Errorf("share with a domain: %v", err)
	}
	stop()
	for _, address := range []string{opt.HTTPS, opt.HTTP} {
		if c, err := net.Dial("tcp", address); err == nil {
			c.Close()
			t.Errorf("still listening on %s", address)
		}
	}
}

func TestDomainRemembered(t *testing.T) {
	data := t.TempDir()
	opt := domainListen(t)
	_, _, stop := listening(t, data, opt)
	stop()

	again := opt
	again.Domain = ""
	s, _, stop := listening(t, data, again)
	if s.Domain() != testDomain || s.Place().URL != "https://"+testDomain {
		t.Fatalf("not remembered: %q %+v", s.Domain(), s.Place())
	}
	stop()

	// With the domain remembered, a proxy address contradicts it.
	s, err := New(Config{Data: data})
	if err != nil {
		t.Fatal(err)
	}
	soon, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Serve(soon, Listen{Local: "127.0.0.1:0", LAN: "127.0.0.1:0", RequireLAN: true}); err == nil || !strings.Contains(err.Error(), "--domain none") {
		t.Errorf("LAN listener beside a domain: %v", err)
	}
	if err := s.Serve(soon, Listen{Local: "127.0.0.1:0", Relay: &RelayConfig{}}); err == nil || !strings.Contains(err.Error(), "--domain none") {
		t.Errorf("private listener beside a domain: %v", err)
	}
	if err := s.Serve(soon, Listen{Local: "127.0.0.1:0", URL: "https://proxy.example.test"}); err == nil || !strings.Contains(err.Error(), "--domain none") {
		t.Errorf("--url beside a domain: %v", err)
	}
	s.Close()

	none := again
	none.Domain = NoDomain
	s, local, stop := listening(t, data, none)
	if s.Domain() != "" || s.Place().URL != local {
		t.Fatalf("not forgotten: %q %+v", s.Domain(), s.Place())
	}
	stop()
	s, local, _ = listening(t, data, again)
	if s.Domain() != "" || s.Place().URL != local {
		t.Errorf("came back: %q", s.Domain())
	}
}

func TestDomainPortsTaken(t *testing.T) {
	opt := domainListen(t)
	web, err := net.Listen("tcp", opt.HTTP)
	if err != nil {
		t.Fatal(err)
	}
	defer web.Close()
	data := t.TempDir()
	roots := seed(t, data, time.Now().Add(90*24*time.Hour))
	_, _, stop := listening(t, data, opt)
	eventually(t, "port 80 taken stopped https", func() bool { return handshake(opt.HTTPS, testDomain, roots) == nil })
	stop()

	taken, err := net.Listen("tcp", opt.HTTPS)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	s, err := New(Config{Data: data})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	opt.Local, opt.LAN = "127.0.0.1:0", ""
	if err := s.Serve(ended, opt); err == nil || !strings.Contains(err.Error(), "--url https://"+testDomain) {
		t.Errorf("port 443 taken: %v", err)
	}
}

func TestDomainWithoutCertificate(t *testing.T) {
	data := t.TempDir()
	opt := domainListen(t)
	opt.ACME.URL = "http://" + freePort(t) + "/dir"
	// One that ran out while the server was off is not a certificate.
	seed(t, data, time.Now().Add(-time.Hour))
	s, local, _ := listening(t, data, opt)
	eventually(t, "no problem reported", func() bool { return strings.Contains(CertificateProblem(data), "certificate authority") })
	for range 20 {
		if err := handshake(opt.HTTPS, testDomain, nil); err == nil {
			t.Fatal("handshake with no certificate")
		}
	}
	if s.Place().URL != "https://"+testDomain {
		t.Errorf("place: %+v", s.Place())
	}
	if _, err := http.Get(local + "/v1/me"); err != nil {
		t.Errorf("the server must stay up: %v", err)
	}
	for _, name := range []string{"acme", "acme/problem", "acme/" + testDomain} {
		if err := privatefile.CheckCache(filepath.Join(data, name)); err != nil {
			t.Error(err)
		}
	}
}

// run lets the obtainer work against a clock that only its own waiting moves.
func run(t *testing.T, o *obtainer, start time.Time, span time.Duration) {
	t.Helper()
	now := start
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.domain, o.dir = testDomain, t.TempDir()
	o.now = func() time.Time { return now }
	o.wait = func(_ context.Context, d time.Duration) bool {
		if d <= 0 {
			t.Fatalf("waited %v", d)
		}
		now = now.Add(d)
		return now.Sub(start) < span
	}
	if o.cached == nil {
		o.cached = func() bool { return false }
	}
	if o.ready == nil {
		o.ready = func() {}
	}
	if o.points == nil {
		o.points = func(context.Context) (string, bool) { return "", true }
	}
	o.run(ctx)
}

func TestOrdersStayWithinTheLimit(t *testing.T) {
	start := time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	refused := errors.New("acme/autocert: unable to satisfy: no viable challenge type found")
	var at []time.Time
	o := &obtainer{}
	o.order = func() error { at = append(at, o.now()); return refused }
	run(t, o, start, 6*time.Hour)

	if len(at) < 6 || at[0] != start || at[1].Sub(at[0]) != retrySoon {
		t.Fatalf("orders at %v", at)
	}
	for i := triesPerHour; i < len(at); i++ {
		if gap := at[i].Sub(at[i-triesPerHour]); gap < time.Hour {
			t.Errorf("order %d is the %dth within %v", i, triesPerHour+1, gap)
		}
	}
	if text := readProblem(o.dir); !strings.Contains(text, "80 and 443") {
		t.Errorf("problem: %q", text)
	}

	// A restart straight after does not get fresh tries.
	dir, before := o.dir, len(at)
	again := &obtainer{}
	now := at[len(at)-1].Add(time.Second)
	ordered := 0
	again.domain, again.dir, again.now = testDomain, dir, func() time.Time { return now }
	again.cached, again.points = func() bool { return false }, func(context.Context) (string, bool) { return "", true }
	again.order = func() error { ordered++; return refused }
	var waited time.Duration
	again.wait = func(_ context.Context, d time.Duration) bool { waited = d; return false }
	again.run(context.Background())
	if ordered != 0 || waited < time.Minute || before == 0 {
		t.Errorf("after a restart: %d orders, waits %v", ordered, waited)
	}
}

func readProblem(dir string) string {
	text, _ := os.ReadFile(filepath.Join(dir, "problem"))
	return string(text)
}

func TestOrderOnlyWhenItCanWork(t *testing.T) {
	start := time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	var at []time.Time
	o := &obtainer{}
	o.points = func(context.Context) (string, bool) {
		if o.now().Sub(start) < 3*time.Hour {
			return "no record yet", false
		}
		return "points elsewhere", true
	}
	o.order = func() error { at = append(at, o.now()); return nil }
	ready := 0
	o.ready = func() { ready++ }
	run(t, o, start, 24*time.Hour)
	if !slices.Equal(at, []time.Time{start.Add(3 * time.Hour)}) || ready != 1 || readProblem(o.dir) != "" {
		t.Errorf("orders %v, ready %d, problem %q", at, ready, readProblem(o.dir))
	}

	// An authority that cannot be reached counts nothing, so it is asked again soon.
	at = nil
	o = &obtainer{}
	o.order = func() error {
		at = append(at, o.now())
		return &url.Error{Op: "Get", URL: noAuthority, Err: errors.New("refused")}
	}
	run(t, o, start, 10*time.Minute)
	if len(at) != 10 {
		t.Errorf("unreachable authority: %d tries in 10 minutes", len(at))
	}

	// The authority's own limit is waited out.
	at = nil
	o = &obtainer{}
	o.order = func() error {
		at = append(at, o.now())
		return &acme.Error{StatusCode: http.StatusTooManyRequests, ProblemType: "urn:ietf:params:acme:error:rateLimited"}
	}
	run(t, o, start, 3*time.Hour)
	if len(at) != 3 || at[1].Sub(at[0]) != time.Hour {
		t.Errorf("rate limited: %v", at)
	}

	// With a certificate already there nothing is ordered.
	o = &obtainer{cached: func() bool { return true }, order: func() error { t.Error("ordered"); return nil }}
	run(t, o, start, time.Hour)
}

func TestCleanDomain(t *testing.T) {
	for in, want := range map[string]string{
		"drive.example.com": "drive.example.com", " Drive.Example.COM. ": "drive.example.com", "bücher.example": "xn--bcher-kva.example",
		"": "", "localhost": "", "drive": "", "192.0.2.1": "", "::1": "", "https://drive.example.com": "",
		"drive.example.com:443": "", "drive.example.com/x": "", "*.example.com": "", "nas.local": "", "a b.example.com": "",
	} {
		got, err := CleanDomain(in)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

// A certificate that is due and that the authority refuses to renew is said,
// with the authority's reason and the time left.
func TestRenewalProblem(t *testing.T) {
	authority := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"type":"urn:ietf:params:acme:error:unauthorized","detail":"port 80 is closed"}`)
	}))
	defer authority.Close()
	data := t.TempDir()
	roots := seed(t, data, time.Now().Add(10*24*time.Hour-time.Hour))
	opt := domainListen(t)
	opt.ACME.URL = authority.URL
	// Seeded certificates live for 12 days here, so this one is not due yet.
	if RenewalProblem(data) != "" {
		t.Fatal("a problem before anything was tried")
	}
	_, _, stop := listening(t, data, opt)
	defer stop()
	eventually(t, "the certificate is not served", func() bool { return handshake(opt.HTTPS, testDomain, roots) == nil })
	if got := RenewalProblem(data); got != "" {
		t.Fatalf("not due yet: %s", got)
	}
	stop()

	seed(t, data, time.Now().Add(10*time.Hour+time.Minute))
	_, _, stop = listening(t, data, opt)
	defer stop()
	eventually(t, "no renewal problem", func() bool { return RenewalProblem(data) != "" })
	got := RenewalProblem(data)
	for _, want := range []string{testDomain, "could not be renewed", "It runs out in 10 hours.", "port 80 is closed"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not say %q", got, want)
		}
	}
	// A new certificate ends it.
	seed(t, data, time.Now().Add(90*24*time.Hour))
	if got := RenewalProblem(data); got != "" {
		t.Errorf("after renewal: %s", got)
	}
}

// Whoever asks while the authority refuses once more still hears its reason.
func TestRenewalProblemIsWhole(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file that is being replaced cannot be read there for a moment")
	}
	data := t.TempDir()
	seed(t, data, time.Now().Add(10*time.Hour))
	n := noteRefusals{dir: filepath.Join(data, "acme"), domain: testDomain}
	n.note("port 80 is closed")
	done := make(chan struct{})
	defer func() { <-done }()
	go func() {
		defer close(done)
		for range 200 {
			n.note("port 80 is closed")
		}
	}()
	for {
		if got := RenewalProblem(data); !strings.Contains(got, "port 80 is closed") {
			t.Fatalf("%q does not say why", got)
		}
		select {
		case <-done:
			return
		default:
		}
	}
}
