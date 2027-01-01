package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/net/idna"

	"github.com/bonito-labs/drive/internal/privatefile"
)

const (
	defaultHTTPS  = ":443"
	defaultHTTP   = ":80"
	domainSetting = "domain"

	// NoDomain as Listen.Domain forgets the remembered domain.
	NoDomain = "none"

	// Let's Encrypt allows 5 failed validations an hour, and one order here can
	// spend two of them: tls-alpn-01, then http-01.
	triesPerHour = 2
	retrySoon    = 2 * time.Minute
	recheck      = time.Minute // for what costs the authority nothing
)

// ACME says who issues the certificate of a domain.
type ACME struct {
	URL         string        // directory; Let's Encrypt if empty
	CA          string        // file of extra roots that vouch for URL
	RenewBefore time.Duration // 0 means autocert's choice
	// Lookup finds the addresses of the domain; nil uses the system's resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// CertificateProblem is why the server of a data folder has no certificate yet,
// or "" when nothing is wrong or nothing is known.
func CertificateProblem(data string) string {
	text, _ := os.ReadFile(filepath.Join(data, "acme", "problem"))
	return strings.TrimSpace(string(text))
}

// renewalFile holds why the authority last did not do what was asked of it.
const renewalFile = "renewal"

// RenewalProblem is why the certificate of a data folder, due to be renewed, was
// not, and how long it still holds. It is "" when nothing is known to be wrong.
func RenewalProblem(data string) string {
	dir := filepath.Join(data, "acme")
	noted, err := os.Stat(filepath.Join(dir, renewalFile))
	if err != nil {
		return ""
	}
	why, _ := os.ReadFile(filepath.Join(dir, renewalFile))
	domain, _ := os.ReadFile(filepath.Join(dir, renewalFile+"-domain"))
	name := strings.TrimSpace(string(domain))
	leaf := certificateIn(filepath.Join(dir, filepath.Base(name)), name)
	if leaf == nil {
		return ""
	}
	// autocert's own rule. A note from before it applied is about an earlier one.
	due := leaf.NotAfter.Add(-min(leaf.NotAfter.Sub(leaf.NotBefore)/3, 30*24*time.Hour))
	if time.Now().Before(due) || noted.ModTime().Before(due) {
		return ""
	}
	left := time.Until(leaf.NotAfter)
	when := "It has run out."
	switch {
	case left >= 48*time.Hour:
		when = fmt.Sprintf("It runs out in %d days.", left/(24*time.Hour))
	case left > 0:
		when = fmt.Sprintf("It runs out in %d hours.", left/time.Hour)
	}
	return fmt.Sprintf("The certificate of %s could not be renewed. %s The server keeps trying. The authority said: %s", name, when, strings.TrimSpace(string(why)))
}

// noteRefusals keeps what went wrong with the authority. autocert renews on its
// own and tells nobody why it could not.
type noteRefusals struct {
	next        http.RoundTripper
	dir, domain string
}

func (n noteRefusals) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := n.next.RoundTrip(r)
	if err != nil {
		n.note(err.Error())
		return nil, err
	}
	if t := resp.Header.Get("Content-Type"); !strings.Contains(t, "json") {
		return resp, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	type problem struct{ Type, Detail string }
	var answer struct {
		problem
		Error      *problem
		Challenges []struct{ Error *problem }
	}
	if json.Unmarshal(body, &answer) != nil {
		return resp, nil
	}
	// A stale nonce is asked again at once.
	if resp.StatusCode >= http.StatusBadRequest && !strings.HasSuffix(answer.Type, ":badNonce") {
		n.note(answer.Detail)
	}
	if answer.Error != nil {
		n.note(answer.Error.Detail)
	}
	for _, c := range answer.Challenges {
		if c.Error != nil {
			n.note(c.Error.Detail)
		}
	}
	return resp, nil
}

func (n noteRefusals) note(why string) {
	why = strings.Join(strings.Fields(why), " ")
	if why == "" {
		return
	}
	why = strings.ToValidUTF8(why[:min(len(why), 300)], "")
	writeSecret(filepath.Join(n.dir, renewalFile+"-domain"), []byte(n.domain+"\n"))
	writeSecret(filepath.Join(n.dir, renewalFile), []byte(why+"\n"))
}

// HasCertificate reports whether the data folder holds a certificate for name
// that has not run out.
func HasCertificate(data, name string) bool {
	return cached(filepath.Join(data, "acme", name), name, time.Now())
}

// CleanDomain is name as certificates spell it, or an error that says what a
// domain looks like.
func CleanDomain(name string) (string, error) {
	clean, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.TrimSpace(name), "."))
	_, notIP := netip.ParseAddr(clean)
	if err != nil || notIP == nil || !strings.Contains(clean, ".") || strings.ContainsAny(clean, "/:@ *_") || strings.HasSuffix(clean, ".local") {
		return "", fmt.Errorf("%q is not a domain name. Give only the name, such as drive.example.com.", name)
	}
	return clean, nil
}

// Domain is the name Serve answers to on the public ports, or "".
func (s *Server) Domain() string {
	s.net.mu.Lock()
	defer s.net.mu.Unlock()
	return s.net.opt.Domain
}

// public is what Serve has open for a domain.
type public struct {
	domain  string
	dir     string
	acme    ACME
	manager *autocert.Manager
	ready   atomic.Bool

	https, http *http.Server // http is nil when port 80 is taken
	tlsListener net.Listener
	listener    net.Listener
}

// openPublic settles which domain to serve, remembers it and binds its ports.
// It returns nil when there is none. Nothing is answered before start.
func (s *Server) openPublic(ctx context.Context, opt *Listen) (*public, error) {
	given := opt.Domain
	if given == NoDomain {
		opt.Domain = ""
		return nil, s.setSetting(ctx, domainSetting, "")
	}
	if given == "" {
		kept, err := s.setting(ctx, domainSetting)
		if err != nil || kept == "" {
			return nil, err
		}
		given = kept
	}
	name, err := CleanDomain(given)
	if err != nil {
		return nil, err
	}
	opt.Domain = name
	if opt.RequireLAN || opt.Relay != nil {
		return nil, fmt.Errorf("This server has a public domain. To switch to private sharing, first start it with --domain %s and stop it again.", NoDomain)
	}
	if opt.URL != "" || opt.BehindProxy {
		return nil, fmt.Errorf("This server answers to %s itself, so it takes no --url or --behind-proxy. To stop using the domain, add --domain %s.", name, NoDomain)
	}
	p, err := newPublic(name, s.net.data, opt.ACME)
	if err != nil {
		return nil, err
	}
	address := cmpOr(opt.HTTPS, defaultHTTPS)
	if p.tlsListener, err = net.Listen("tcp", address); err != nil {
		return nil, listenError(address, name, err)
	}
	p.https = newHTTP(s)
	p.https.TLSConfig = &tls.Config{GetCertificate: p.certificate, NextProtos: []string{"h2", "http/1.1", acme.ALPNProto}, MinVersion: tls.VersionTLS12}
	p.https.ErrorLog = quietHandshakes()

	address = cmpOr(opt.HTTP, defaultHTTP)
	if p.listener, err = net.Listen("tcp", address); err != nil {
		slog.Warn("port 80 is not available, so http:// addresses do not forward; the certificate is checked on port 443 only", "address", address, "error", err)
	} else {
		p.http = newHTTP(p.manager.HTTPHandler(redirect(name)))
	}
	if err := s.setSetting(ctx, domainSetting, name); err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func listenError(address, name string, err error) error {
	fix := "Stop what is using it (often another web server), or keep that in front and start with --url https://" + name + " instead."
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) {
		fix = "Low ports need permission. On Linux run sudo bonito up --domain " + name + "."
	}
	return fmt.Errorf("Cannot listen on %s for https://%s: %w. %s To stop using the domain, add --domain %s.", address, name, err, fix, NoDomain)
}

func newPublic(name, data string, a ACME) (*public, error) {
	dir := filepath.Join(data, "acme")
	if err := privatefile.Mkdir(dir); err != nil {
		return nil, err
	}
	p := &public{domain: name, dir: dir, acme: a}
	client := &acme.Client{DirectoryURL: cmpOr(a.URL, autocert.DefaultACMEDirectory)}
	transport := http.DefaultTransport
	if a.CA != "" {
		pem, err := os.ReadFile(a.CA)
		if err != nil {
			return nil, fmt.Errorf("Cannot read the certificate authority file: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s holds no certificate. Give a PEM file.", a.CA)
		}
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSClientConfig = &tls.Config{RootCAs: roots}
		transport = t
	}
	client.HTTPClient = &http.Client{Transport: noteRefusals{transport, dir, name}}
	p.manager = &autocert.Manager{
		Prompt: autocert.AcceptTOS, Cache: autocert.DirCache(dir), Client: client, RenewBefore: a.RenewBefore,
		HostPolicy: func(_ context.Context, host string) error {
			if !sameHost(host, name) {
				return fmt.Errorf("This server answers to %s only.", name)
			}
			return nil
		},
	}
	return p, nil
}

func sameHost(host, name string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.EqualFold(strings.TrimSuffix(host, "."), name)
}

// redirect is all that port 80 does besides answering the authority: nothing of
// the server is ever sent without encryption.
func redirect(name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			http.Error(w, "Use https://"+name, http.StatusBadRequest)
		case !sameHost(r.Host, name):
			http.NotFound(w, r)
		default:
			http.Redirect(w, r, (&url.URL{Scheme: "https", Host: name, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}).String(), http.StatusMovedPermanently)
		}
	})
}

// certificate answers handshakes and never orders a certificate: autocert
// would start a new order for each handshake a minute after a failed one, and
// anyone can open a connection. Only obtain orders.
func (p *public) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto {
		return p.manager.GetCertificate(hello)
	}
	if !sameHost(hello.ServerName, p.domain) {
		return nil, fmt.Errorf("this server answers to %s only", p.domain)
	}
	if !p.ready.Load() {
		return nil, errors.New("there is no certificate yet")
	}
	return p.manager.GetCertificate(ecdsaHello(p.domain))
}

// ecdsaHello asks autocert for the one kind of certificate obtain ordered. A
// client that looks too old for it would otherwise start an order of its own.
func ecdsaHello(name string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName:       name,
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:  []tls.CurveID{tls.CurveP256},
		CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
	}
}

// start answers on the public ports and gets the certificate, until ctx ends.
func (p *public) start(ctx context.Context, failed chan<- error) {
	go func() {
		if err := p.https.ServeTLS(p.tlsListener, "", ""); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	if p.http != nil {
		go func() {
			if err := p.http.Serve(p.listener); !errors.Is(err, http.ErrServerClosed) {
				slog.Error("port 80 stopped", "error", err)
			}
		}()
	}
	o := obtainer{
		domain: p.domain, dir: p.dir, now: time.Now,
		cached: func() bool { return cached(filepath.Join(p.dir, p.domain), p.domain, time.Now()) },
		points: p.points,
		order: func() error {
			_, err := p.manager.GetCertificate(ecdsaHello(p.domain))
			return err
		},
		ready: func() {
			p.ready.Store(true)
			// This loads it, which starts autocert's renewal.
			if _, err := p.manager.GetCertificate(ecdsaHello(p.domain)); err != nil {
				slog.Error("cannot load the certificate", "domain", p.domain, "error", err)
			}
		},
		wait: func(ctx context.Context, d time.Duration) bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(d):
				return true
			}
		},
	}
	go o.run(ctx)
}

func (p *public) close() {
	for _, l := range []net.Listener{p.tlsListener, p.listener} {
		if l != nil {
			l.Close()
		}
	}
}

func (p *public) servers() []*http.Server {
	if p == nil {
		return nil
	}
	return []*http.Server{p.https, p.http}
}

// points checks, before the authority is asked, that the domain leads somewhere.
// A problem with ok set is only a warning.
func (p *public) points(ctx context.Context) (problem string, ok bool) {
	lookup := p.acme.Lookup
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	found, err := lookup(ctx, p.domain)
	if err != nil || len(found) == 0 {
		return fmt.Sprintf("%s has no address. Add a DNS record for it that points to this server; this is checked again every minute.", p.domain), false
	}
	own, _ := net.InterfaceAddrs()
	list := make([]string, len(found))
	for i, ip := range found {
		list[i] = ip.Unmap().String()
		for _, a := range own {
			if n, isNet := a.(*net.IPNet); isNet && n.IP.Equal(net.IP(ip.Unmap().AsSlice())) {
				return "", true
			}
		}
	}
	return fmt.Sprintf("%s points to %s, which is no address of this computer. Behind a router that is fine if ports 80 and 443 are forwarded here; if not, change the DNS record.", p.domain, strings.Join(list, ", ")), true
}

// cached reports whether a certificate that still holds is in file, which is
// autocert's own: the key, then the chain.
func cached(file, name string, now time.Time) bool {
	leaf := certificateIn(file, name)
	return leaf != nil && now.Before(leaf.NotAfter)
}

// certificateIn is the certificate for name in file, or nil.
func certificateIn(file, name string) *x509.Certificate {
	rest, err := os.ReadFile(file)
	for err == nil {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		if leaf, err := x509.ParseCertificate(b.Bytes); err == nil && leaf.VerifyHostname(name) == nil {
			return leaf
		}
		break
	}
	return nil
}

// obtainer gets the first certificate, or a new one for one that ran out while
// the server was off. After that autocert renews it.
type obtainer struct {
	domain, dir string
	now         func() time.Time
	cached      func() bool
	points      func(context.Context) (string, bool)
	order       func() error
	ready       func()
	wait        func(context.Context, time.Duration) bool
}

func (o *obtainer) run(ctx context.Context) {
	said := ""
	problem := func(text string, args ...any) {
		os.WriteFile(filepath.Join(o.dir, "problem"), []byte(text+"\n"), 0o600)
		if text != said {
			slog.Warn(text, args...)
			said = text
		}
	}
	done := func() {
		o.ready()
		os.Remove(filepath.Join(o.dir, "problem"))
		os.Remove(filepath.Join(o.dir, "tries"))
		slog.Info("certificate ready", "address", "https://"+o.domain)
	}
	for ctx.Err() == nil {
		if o.cached() {
			done()
			return
		}
		warning, ok := o.points(ctx)
		if !ok {
			problem(warning)
			if !o.wait(ctx, recheck) {
				return
			}
			continue
		}
		// The tries are on disk, so that restarting over and over asks no more often.
		tries := o.tries()
		if next := nextTry(tries, o.now()); next.After(o.now()) {
			if said == "" {
				problem(fmt.Sprintf("No certificate for %s yet. The next try is at %s, so as not to use up the authority's limit.", o.domain, next.Format("15:04 MST")))
			}
			if !o.wait(ctx, next.Sub(o.now())) {
				return
			}
			continue
		}
		if warning != "" {
			slog.Warn(warning)
		}
		o.keep(append(tries, o.now()))
		err := o.order()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			done()
			return
		}
		var unreached *url.Error
		if errors.As(err, &unreached) {
			// The authority never answered, so it counted nothing.
			o.keep(tries)
			problem(fmt.Sprintf("Cannot reach the certificate authority. Check that this server can connect to the internet; it is tried again. (%v)", unreached))
			if !o.wait(ctx, recheck) {
				return
			}
			continue
		}
		next := nextTry(o.tries(), o.now())
		why := "The certificate authority could not reach this server. Check that the DNS record points here and that the firewall lets ports 80 and 443 in."
		var refused *acme.Error
		if errors.As(err, &refused) && (refused.StatusCode == http.StatusTooManyRequests || strings.HasSuffix(refused.ProblemType, ":rateLimited")) {
			why = "The certificate authority's limit is reached. Wait; it is tried again."
			next = o.now().Add(time.Hour)
		}
		if warning != "" {
			why += " " + warning
		}
		problem(fmt.Sprintf("No certificate for %s yet. %s Next try at %s; restarting the server tries sooner if the limit allows. (%v)", o.domain, why, next.Format("15:04 MST"), err))
		if !o.wait(ctx, next.Sub(o.now())) {
			return
		}
	}
}

func (o *obtainer) tries() []time.Time {
	var tries []time.Time
	data, _ := os.ReadFile(filepath.Join(o.dir, "tries"))
	json.Unmarshal(data, &tries)
	recent := tries[:0]
	for _, t := range tries {
		if o.now().Sub(t) < time.Hour && !t.After(o.now()) {
			recent = append(recent, t)
		}
	}
	return recent
}

func (o *obtainer) keep(tries []time.Time) {
	data, err := json.Marshal(tries)
	if err == nil {
		err = os.WriteFile(filepath.Join(o.dir, "tries"), data, 0o600)
	}
	if err != nil {
		slog.Warn("cannot note the try for a certificate", "error", err)
	}
}

// nextTry is when another order may be made, given those of the last hour.
func nextTry(recent []time.Time, now time.Time) time.Time {
	switch {
	case len(recent) == 0:
		return now
	case len(recent) < triesPerHour:
		return recent[len(recent)-1].Add(retrySoon)
	}
	return recent[len(recent)-triesPerHour].Add(time.Hour)
}

// quietHandshakes drops the lines every scanner of a public server causes.
func quietHandshakes() *log.Logger {
	return log.New(writerFunc(func(line []byte) {
		if !strings.Contains(string(line), "TLS handshake error") {
			slog.Warn(strings.TrimSpace(string(line)))
		}
	}), "", 0)
}

type writerFunc func([]byte)

func (f writerFunc) Write(p []byte) (int, error) { f(p); return len(p), nil }
