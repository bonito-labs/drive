package server

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/privatefile"
)

// Listen says where Serve takes connections.
type Listen struct {
	RequireLAN bool         // an explicit --lan must not open a previously saved public domain
	Local      string       // plain HTTP, on this computer only unless BehindProxy; "" means 127.0.0.1:7420
	LAN        string       // HTTPS while sharing; "" means port 7421 on all interfaces
	Relay      *RelayConfig // only for this process, never saved as LAN sharing
	URL        string       // public address of a proxy or tunnel in front, used in links
	// BehindProxy lets Local reach further than this computer. Whatever is in
	// front, such as a container's published port, has to keep others out.
	BehindProxy bool

	// Domain serves https://Domain with a certificate from ACME, on HTTPS (":443"
	// if empty) with HTTP (":80") forwarding there. It is remembered; NoDomain forgets it.
	Domain, HTTPS, HTTP string
	ACME                ACME

	Instance string                      // sent as InstanceHeader by the Local listener
	Ready    func(localURL string) error // called once Local is listening, before it answers
}

// InstanceHeader tells whoever started a server that it is the one answering.
const InstanceHeader = "Bonito-Instance"

const (
	defaultLocal = "127.0.0.1:7420"
	defaultLAN   = "0.0.0.0:7421"
	recheckPlace = 30 * time.Second
	stopWait     = 5 * time.Second

	shareSetting   = "share"
	addressSetting = "share_address"
	portSetting    = "share_port"
)

// network is what Serve has open.
type network struct {
	data string

	mu            sync.Mutex
	opt           Listen
	local         string // URL of the Local listener; "" when Serve is not running
	lan           *http.Server
	relay         *relayListener // enabled, even when awaiting registration
	rememberRelay bool
	lanHost       string // fixed address of the LAN listener; "" when it is on all of them
	lanPort       string
	fingerprint   string
}

func newHTTP(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
}

// Serve listens until ctx ends, then closes the server.
func (s *Server) Serve(ctx context.Context, opt Listen) error {
	if opt.Relay != nil && (opt.RequireLAN || opt.URL != "" || opt.BehindProxy || opt.Domain != "") {
		return errors.New("relay sharing requires a local server without a public domain or proxy")
	}
	if opt.Local == "" {
		opt.Local = defaultLocal
	}
	host, _, err := net.SplitHostPort(opt.Local)
	if err != nil {
		return fmt.Errorf("%s is not an address to listen on. Use one like %s.", opt.Local, defaultLocal)
	}
	if !loopback(host) && !opt.BehindProxy {
		return fmt.Errorf("%s can be reached from other computers, without encryption. Use 127.0.0.1:PORT and share with --lan ADDRESS. If a proxy or a container keeps others out, add --behind-proxy.", opt.Local)
	}
	public, err := url.Parse(opt.URL)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", opt.Local)
	if err != nil {
		return fmt.Errorf("Cannot listen on %s: %w. Stop what is using it, or pick another address, such as --listen 127.0.0.1:7430.", opt.Local, err)
	}
	defer l.Close()
	local := "http://" + reachable(l.Addr().String())
	pub, err := s.openPublic(ctx, &opt)
	if err != nil {
		return err
	}
	if pub != nil {
		defer pub.close()
	}

	s.behindProxy.Store(opt.BehindProxy)
	n := &s.net
	n.mu.Lock()
	n.opt, n.local = opt, local
	s.refreshPlaceLocked()
	n.mu.Unlock()

	h := newHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opt.Instance != "" {
			w.Header().Set(InstanceHeader, opt.Instance)
		}
		if public.Scheme == "https" && strings.EqualFold(httpsHost(r.Host), httpsHost(public.Host)) {
			r = r.WithContext(context.WithValue(r.Context(), encrypted{}, true))
		}
		s.ServeHTTP(w, r)
	}))
	defer func() {
		n.mu.Lock()
		s.stopLANLocked()
		n.local = ""
		n.mu.Unlock()
	}()

	if on, err := s.setting(ctx, shareSetting); err != nil {
		return err
	} else if opt.Relay != nil {
		if on == "on" {
			return errors.New("stop existing network sharing with bonito share off before switching to a relay")
		}
	} else if on == "on" && !opt.BehindProxy && pub == nil {
		// The server is still of use on this computer when the network is not.
		if _, err := s.Share(ctx, true); err != nil {
			slog.Warn("not shared on the network", "error", err)
		}
	}
	if err := s.writeLocalKey(); err != nil {
		return err
	}
	s.begin()
	if opt.Ready != nil {
		if err := opt.Ready(local); err != nil {
			return err
		}
	}

	failed := make(chan error, 1)
	go func() { failed <- h.Serve(l) }()
	if pub != nil {
		pub.start(ctx, failed)
	}
	tick := time.NewTicker(recheckPlace)
	defer tick.Stop()
	for {
		select {
		case err := <-failed:
			return err
		case <-tick.C:
			s.refreshPlace()
		case <-ctx.Done():
			// Closing the store ends the open streams, so the rest can finish.
			err := s.Close()
			stop, cancel := context.WithTimeout(context.Background(), stopWait)
			defer cancel()
			n.mu.Lock()
			lan := n.lan
			n.stopRelayLocked()
			n.lan = nil
			n.mu.Unlock()
			var wg sync.WaitGroup
			for _, h := range append(pub.servers(), h, lan) {
				if h != nil {
					wg.Go(func() {
						if h.Shutdown(stop) != nil {
							h.Close()
						}
					})
				}
			}
			wg.Wait()
			return err
		}
	}
}

// Share starts or stops taking connections from the local network, while Serve
// runs, and remembers the choice.
func (s *Server) Share(ctx context.Context, on bool) (Place, error) {
	n := &s.net
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.local == "" {
		return Place{}, api.Errorf(api.CodeUnavailable, "This server is not listening, so it cannot be shared.")
	}
	value := "off"
	if on && n.opt.Domain != "" {
		return Place{}, api.Errorf(api.CodeInvalid, "This server is already reachable at https://%s, so there is nothing to share.", n.opt.Domain)
	}
	if on && n.opt.BehindProxy {
		return Place{}, api.Errorf(api.CodeInvalid, "This server is behind a proxy, so it cannot tell how others reach it. Start it with --url and the address they use.")
	}
	if on {
		value = "on"
		if err := s.startLANLocked(ctx); err != nil {
			return Place{}, err
		}
	} else {
		s.stopLANLocked()
	}
	s.refreshPlaceLocked()
	var restartErr error
	if !on {
		restartErr = s.clearRelayRestart()
	}
	if n.opt.Relay != nil {
		return s.Place(), restartErr
	}
	if err := s.setSetting(ctx, shareSetting, value); err != nil {
		return Place{}, errors.Join(restartErr, err)
	}
	return s.Place(), restartErr
}

// Shared reports whether LAN or relay sharing is enabled.
func (s *Server) Shared() bool {
	s.net.mu.Lock()
	defer s.net.mu.Unlock()
	return s.net.lan != nil
}

func (s *Server) startLANLocked(ctx context.Context) error {
	n := &s.net
	if n.lan != nil {
		return nil
	}
	// An address someone chose also holds for later starts, which must not
	// reach further than they asked.
	address := n.opt.LAN
	if address == "" {
		kept, err := s.setting(ctx, addressSetting)
		if err != nil {
			return err
		}
		address = cmp.Or(kept, defaultLAN)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return api.Errorf(api.CodeInvalid, "%s is not an address to share on. Use one like %s.", address, defaultLAN)
	}
	cert, err := certificate(n.data)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return err
	}

	if n.opt.Relay != nil {
		return s.startRelayLocked(ctx, cert, client.Fingerprint(leaf))
	}
	// The same port as last time keeps saved addresses working.
	ports := []string{port, "0"}
	if _, def, _ := net.SplitHostPort(defaultLAN); port == def || port == "0" {
		last, err := s.setting(ctx, portSetting)
		if err != nil {
			return err
		}
		if last != "" {
			ports = append([]string{last}, ports...)
		}
	}
	var l net.Listener
	for _, p := range ports {
		if l, err = net.Listen("tcp", net.JoinHostPort(host, p)); err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("Cannot listen on %s: %w. Pick another address with --lan.", address, err)
	}
	_, port, _ = net.SplitHostPort(l.Addr().String())
	err = s.setSetting(ctx, portSetting, port)
	if err == nil && n.opt.LAN != "" {
		err = s.setSetting(ctx, addressSetting, n.opt.LAN)
	}
	if err != nil {
		l.Close()
		return err
	}

	h := newHTTP(s)
	h.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	n.lan, n.lanPort, n.fingerprint, n.lanHost = h, port, client.Fingerprint(leaf), ""
	if ip := net.ParseIP(host); host != "" && (ip == nil || !ip.IsUnspecified()) {
		n.lanHost = host
	}
	go func() {
		if err := h.ServeTLS(l, "", ""); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("sharing stopped", "error", err)
		}
		l.Close()
	}()
	return nil
}

// stopLANLocked stops new connections at once and gives the open ones a moment,
// as one of them may be the request that turned sharing off.
func (s *Server) stopLANLocked() {
	s.net.stopRelayLocked()
	h := s.net.lan
	if h == nil {
		return
	}
	s.net.lan = nil
	closed := make(chan struct{})
	h.RegisterOnShutdown(func() { close(closed) })
	go func() {
		stop, cancel := context.WithTimeout(context.Background(), stopWait)
		defer cancel()
		if h.Shutdown(stop) != nil {
			h.Close()
		}
	}()
	// Shutdown has closed the listeners by the time it runs these.
	<-closed
}

func (s *Server) refreshPlace() {
	s.net.mu.Lock()
	defer s.net.mu.Unlock()
	s.refreshPlaceLocked()
}

// refreshPlaceLocked leaves a Place set by hand alone when Serve is not running.
func (s *Server) refreshPlaceLocked() {
	n := &s.net
	switch {
	case n.local == "":
	case n.opt.URL != "":
		s.SetPlace(Place{URL: n.opt.URL})
	case n.opt.Domain != "":
		s.SetPlace(Place{URL: "https://" + n.opt.Domain})
	case n.lan != nil && n.opt.Relay != nil:
		if n.relay != nil && n.relay.connected {
			s.SetPlace(Place{URL: "https://" + n.opt.Relay.Public, Fingerprint: n.fingerprint})
		} else {
			s.SetPlace(Place{URL: n.local})
		}
	case n.lan != nil:
		host := n.lanHost
		if host == "" {
			host = lanAddress()
		}
		s.SetPlace(Place{URL: "https://" + net.JoinHostPort(host, n.lanPort), Fingerprint: n.fingerprint})
	default:
		s.SetPlace(Place{URL: n.local})
	}
}

// lanAddress is the address other computers on the network most likely reach
// this one at.
func lanAddress() string {
	var routed net.IP
	// Connecting a UDP socket sends nothing; it only picks the route.
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		routed = c.LocalAddr().(*net.UDPAddr).IP
		c.Close()
	}
	if routed.IsPrivate() {
		return routed.String()
	}
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && ip.IP.IsPrivate() {
				return ip.IP.String()
			}
		}
	}
	if routed != nil {
		return routed.String()
	}
	return "127.0.0.1"
}

// reachable is a listener's address as this computer can dial it.
func reachable(address string) string {
	host, port, _ := net.SplitHostPort(address)
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return address
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// certificate loads the server's own certificate, making it the first time.
// Computers that joined remember it, so it is never replaced.
func certificate(dir string) (tls.Certificate, error) {
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if _, err := os.Stat(crt); errors.Is(err, fs.ErrNotExist) {
		// The certificate is written last: until it is there nobody has seen either.
		if err := makeCertificate(crt, key); err != nil {
			return tls.Certificate{}, fmt.Errorf("Cannot make the server's certificate: %w", err)
		}
	}
	cert, err := tls.LoadX509KeyPair(crt, key)
	if err != nil {
		return cert, fmt.Errorf("Cannot read the server's certificate in %s. Restore tls.crt and tls.key from a backup. (%w)", dir, err)
	}
	return cert, nil
}

func makeCertificate(crt, key string) error {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}
	name, _ := os.Hostname()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Bonito Drive"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	if name != "" {
		template.DNSNames = append(template.DNSNames, name)
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		return err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return err
	}
	if err := writeSecret(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})); err != nil {
		return err
	}
	return writeSecret(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// writeSecret replaces a file at once, readable by its owner only.
func writeSecret(path string, data []byte) error {
	f, err := privatefile.CreateTemp(path)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
