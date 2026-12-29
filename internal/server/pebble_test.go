package server

// A real ACME conversation with a local Pebble, never with Let's Encrypt:
//
//	GOBIN=$TMPDIR/pebble go install github.com/letsencrypt/pebble/v2/cmd/pebble@latest \
//	  github.com/letsencrypt/pebble/v2/cmd/pebble-challtestsrv@latest
//	BONITO_TEST_PEBBLE=$TMPDIR/pebble go test -run Pebble ./internal/server

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type pebble struct {
	directory, ca, management string
	log                       *syncBuffer
	tlsPort, httpPort         string
}

// orders counts the certificates that were asked for.
func (p *pebble) orders() int { return strings.Count(p.log.String(), "POST /order-plz") }

// roots are what the certificates Pebble issues lead to. It makes new ones each run.
func (p *pebble) roots(t *testing.T) *x509.CertPool {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := c.Get(p.management + "/roots/0")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		t.Fatalf("no root: %q", data)
	}
	return pool
}

// startPebble issues certificates that last validity. It checks tls-alpn-01 at
// tlsPort and http-01 at httpPort of 127.0.0.1, where every name leads.
func startPebble(t *testing.T, validity time.Duration, tlsPort, httpPort string) *pebble {
	t.Helper()
	bin := os.Getenv("BONITO_TEST_PEBBLE")
	if bin == "" {
		t.Skip("set BONITO_TEST_PEBBLE to the folder with pebble and pebble-challtestsrv")
	}
	dir := t.TempDir()
	port := func(address string) string { _, p, _ := net.SplitHostPort(address); return p }

	// The certificate of Pebble's own API, which is what BONITO_ACME_CA names.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "pebble api"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, _ := x509.MarshalECPrivateKey(key)
	crt, keyFile := filepath.Join(dir, "api.crt"), filepath.Join(dir, "api.key")
	os.WriteFile(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), 0o600)

	api, management, dns, control := freePort(t), freePort(t), freePort(t), freePort(t)
	config := filepath.Join(dir, "pebble.json")
	os.WriteFile(config, fmt.Appendf(nil, `{"pebble":{"listenAddress":%q,"managementListenAddress":%q,"certificate":%q,"privateKey":%q,
		"httpPort":%s,"tlsPort":%s,"profiles":{"default":{"description":"d","validityPeriod":%d}}}}`,
		api, management, crt, keyFile, port(httpPort), port(tlsPort), int(validity/time.Second)), 0o600)

	log := &syncBuffer{}
	for _, c := range []*exec.Cmd{
		exec.Command(filepath.Join(bin, "pebble-challtestsrv"), "-dnsserver", dns, "-management", control, "-defaultIPv6", "", "-http01", "", "-https01", "", "-tlsalpn01", "", "-doh", ""),
		exec.Command(filepath.Join(bin, "pebble"), "-config", config, "-dnsserver", dns),
	} {
		c.Stdout, c.Stderr = log, log
		c.Env = append(os.Environ(), "PEBBLE_VA_NOSLEEP=1", "PEBBLE_AUTHZREUSE=0", "PEBBLE_WFE_NONCEREJECT=0")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	}
	eventually(t, "pebble did not start: "+log.String(), func() bool {
		c, err := net.Dial("tcp", api)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	return &pebble{directory: "https://" + api + "/dir", ca: crt, management: "https://" + management, log: log, tlsPort: tlsPort, httpPort: httpPort}
}

func (p *pebble) listen() Listen {
	return Listen{Domain: testDomain, HTTPS: p.tlsPort, HTTP: p.httpPort, ACME: ACME{URL: p.directory, CA: p.ca, Lookup: here}, LAN: "-"}
}

func serial(t *testing.T, address string, roots *x509.CertPool) string {
	t.Helper()
	conn, err := tls.Dial("tcp", address, &tls.Config{ServerName: testDomain, RootCAs: roots})
	if err != nil {
		return ""
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0].SerialNumber.String()
}

func TestPebbleTLSALPNAndRestart(t *testing.T) {
	p := startPebble(t, 90*24*time.Hour, freePort(t), freePort(t))
	opt := p.listen()
	// Port 80 is someone else's, so only tls-alpn-01 is left.
	taken, err := net.Listen("tcp", opt.HTTP)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	data, roots := t.TempDir(), p.roots(t)
	_, _, stop := listening(t, data, opt)
	eventually(t, "no certificate:\n"+p.log.String(), func() bool { return handshake(opt.HTTPS, testDomain, roots) == nil })
	first, orders := serial(t, opt.HTTPS, roots), p.orders()
	if orders != 1 {
		t.Errorf("%d orders", orders)
	}
	info, err := os.Stat(filepath.Join(data, "acme", testDomain))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("cache: %v %v", info, err)
	}
	stop()
	listening(t, data, opt)
	eventually(t, "no certificate after a restart", func() bool { return serial(t, opt.HTTPS, roots) != "" })
	if got := serial(t, opt.HTTPS, roots); got != first || p.orders() != orders {
		t.Errorf("after a restart: serial %s then %s, %d orders", first, got, p.orders())
	}
}

func TestPebbleHTTP01AndRenewal(t *testing.T) {
	// Pebble looks for tls-alpn-01 where nothing is, so only http-01 can succeed.
	httpsAt := freePort(t)
	p := startPebble(t, 40*time.Second, freePort(t), freePort(t))
	opt := p.listen()
	opt.HTTPS = httpsAt
	opt.ACME.RenewBefore = 35 * time.Second
	roots := p.roots(t)
	listening(t, t.TempDir(), opt)
	eventually(t, "no certificate:\n"+p.log.String(), func() bool { return handshake(opt.HTTPS, testDomain, roots) == nil })
	first := serial(t, opt.HTTPS, roots)
	eventually(t, "not renewed:\n"+p.log.String(), func() bool {
		now := serial(t, opt.HTTPS, roots)
		return now != "" && now != first
	})
}

// A certificate that cannot be had must not be asked for again by each visitor,
// also after autocert has forgotten its failure, a minute later.
func TestPebbleFailureIsNotRetriedByVisitors(t *testing.T) {
	if testing.Short() {
		t.Skip("takes over a minute")
	}
	p := startPebble(t, time.Hour, freePort(t), freePort(t))
	opt := p.listen()
	opt.HTTPS, opt.HTTP = freePort(t), freePort(t) // neither is where Pebble looks
	data := t.TempDir()
	listening(t, data, opt)
	eventually(t, "no problem reported", func() bool { return CertificateProblem(data) != "" })
	for end := time.Now().Add(75 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		for range 3 {
			handshake(opt.HTTPS, testDomain, nil)
		}
	}
	// One order for tls-alpn-01, one for http-01, and one more that finds no
	// challenge left to try.
	if n := p.orders(); n > 3 {
		t.Errorf("%d orders from visitors' handshakes:\n%s", n, CertificateProblem(data))
	}
}
