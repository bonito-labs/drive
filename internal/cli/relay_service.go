package cli

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/bonito-labs/drive/internal/relay"
	"github.com/bonito-labs/drive/internal/relaypool"
	"github.com/bonito-labs/drive/internal/relayregistry"
	"github.com/bonito-labs/drive/internal/server"
)

func init() {
	for _, cmd := range []struct{ action, summary string }{
		{"add", "Reserve a drive and issue a one-time activation code"},
		{"remove", "Revoke a hosted drive by public port"},
		{"list", "List hosted drive public and control addresses"},
		{"metrics", "Print Prometheus metrics for a running relay"},
		{"serve", "Run a hosted Bonito relay service"},
	} {
		register(Command{Name: "relay-service " + cmd.action, Summary: cmd.summary, Run: func(ctx context.Context, env Env, args []string) error {
			return operateRelay(ctx, env, cmd.action, args)
		}})
	}
}

func operateRelay(ctx context.Context, env Env, action string, args []string) error {
	name := "relay-service " + action
	fs := flags(name)
	dir := fs.String("data", "", "private service state directory")
	var port, control int
	var host, listen, crt, key, domain string
	var cfg hostedOptions
	if action == "add" || action == "remove" {
		fs.IntVar(&port, "port", 0, "public drive TCP port")
	}
	switch action {
	case "add":
		fs.StringVar(&host, "host", "", "relay DNS name or IP address")
		fs.IntVar(&control, "control-port", 0, "drive registration TCP port")
	case "serve":
		fs.StringVar(&domain, "domain", "", "accept the ACME subscriber terms and manage HTTPS for this DNS name on port 443")
		fs.StringVar(&cfg.host, "signup-host", "", "enable open registration using this advertised host")
		fs.IntVar(&cfg.first, "first-port", 17000, "first port reserved for self-service drives")
		fs.IntVar(&cfg.capacity, "max-drives", 32, "maximum self-service port pairs")
		fs.IntVar(&cfg.connections, "max-connections", relay.DefaultMaxConnections, "maximum concurrent public connections per drive (default 256)")
		fs.Int64Var(&cfg.rate, "bytes-per-second", 10485760, "per-drive bytes per second across both directions (0 unlimited)")
		fs.StringVar(&cfg.bind, "bind", "", "IP to bind for drive traffic (default all)")
		fs.StringVar(&listen, "listen", ":443", "HTTPS enrollment address")
		fs.StringVar(&crt, "cert", "", "enrollment certificate chain PEM")
		fs.StringVar(&key, "key", "", "enrollment TLS private key PEM")
	}
	if _, ok, err := parse(env, fs, args, name+" --data DIR [options]", 0); !ok {
		return err
	}
	if *dir == "" {
		return Usagef("give --data DIR for the relay service")
	}
	if action == "serve" {
		if cfg.connections < 1 || cfg.connections > relay.MaxConnectionsLimit {
			return Usagef("--max-connections must be between 1 and %d", relay.MaxConnectionsLimit)
		}
		if cfg.rate < 0 {
			return Usagef("invalid bandwidth limit")
		}
		if cfg.host != "" {
			if cfg.first < 1024 || cfg.first > 65534 || cfg.capacity < 1 || cfg.capacity > (65536-cfg.first)/2 {
				return Usagef("invalid signup port range")
			}
			host = cfg.host
		}
	}
	if action == "add" || action == "serve" && host != "" {
		if ip, err := netip.ParseAddr(host); err == nil {
			if ip.IsUnspecified() || ip.Zone() != "" {
				return Usagef("give a reachable --host")
			}
			host = ip.String()
		} else {
			host, err = server.CleanDomain(host)
			if err != nil {
				return err
			}
		}
		if action == "serve" {
			cfg.host = host
		}
	}
	if err := checkRelayDir(*dir, action == "serve" || action == "add"); err != nil {
		return err
	}
	lock, err := tryLock(filepath.Join(*dir, "service.lock"))
	if err != nil {
		if action != "serve" {
			return relayRequestLive(ctx, env, *dir, operatorRequest{action, host, port, control})
		}
		return fmt.Errorf("cannot lock service state: %w", err)
	}
	defer lock.Close()
	switch action {
	case "add":
		code, err := relayregistry.Add(*dir, host, port, control)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(env.Stdout, code)
		return err
	case "list":
		return listHosted(*dir, env.Stdout)
	case "metrics":
		return errors.New("relay service is not running")
	case "remove":
		return relayregistry.Remove(*dir, port)
	}
	if domain != "" {
		if crt != "" || key != "" || listen != ":443" {
			return Usagef("--domain requires :443 and cannot be combined with --cert or --key")
		}
		name, err := server.CleanDomain(domain)
		if err != nil {
			return err
		}
		manager := &autocert.Manager{Cache: autocert.DirCache(filepath.Join(*dir, "acme")), Prompt: autocert.AcceptTOS, HostPolicy: autocert.HostWhitelist(name)}
		cfg.tls = manager.TLSConfig()
	} else {
		if crt == "" || key == "" {
			return Usagef("give --domain or --cert and --key for HTTPS enrollment")
		}
		public, err := tls.LoadX509KeyPair(crt, key)
		if err != nil {
			return err
		}
		cfg.tls = &tls.Config{Certificates: []tls.Certificate{public}}
	}
	cfg.tls.MinVersion = tls.VersionTLS12
	l, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer l.Close()
	return serveHosted(ctx, *dir, l, cfg, func() { fmt.Fprintf(env.Stderr, "Serving relay enrollment on %s\n", l.Addr()) })
}

type hostedOptions struct {
	bind, host                   string
	first, capacity, connections int
	rate                         int64
	tls                          *tls.Config
}

func serveHosted(ctx context.Context, dir string, l net.Listener, cfg hostedOptions, ready func()) error {
	tenants, err := relayregistry.Load(dir)
	if err != nil {
		return err
	}
	cert, pin, err := server.RelayIdentity(dir)
	if err != nil {
		return err
	}
	var metrics relay.Metrics
	live, err := relaypool.NewLive(ctx, cfg.bind, cert, tenants, relay.Options{MaxConnections: cfg.connections, BytesPerSecond: cfg.rate, Metrics: &metrics})
	if err != nil {
		return err
	}
	defer live.Close()
	mux := http.NewServeMux()
	mux.Handle("/v1/relay", relayregistry.Handler(dir, pin))
	if cfg.host != "" {
		mux.Handle("/v1/signup", relayregistry.Signup(dir, cfg.host, pin, cfg.first, cfg.capacity, live.Add, live.Remove))
	}
	admin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer admin.Close()
	endpoint := operatorEndpoint{admin.Addr().String(), pin, rand.Text()}
	path := filepath.Join(dir, "operator.json")
	if err := endpoint.save(path); err != nil {
		return err
	}
	defer os.Remove(path)
	failures := make(chan error, 2)
	serve := func(l net.Listener, t *tls.Config, handler http.Handler) *http.Server {
		h := &http.Server{Handler: handler, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192, TLSConfig: t}
		go func() { failures <- h.ServeTLS(l, "", "") }()
		return h
	}
	private := serve(admin, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, endpoint.handler(dir, live, &metrics))
	public := serve(l, cfg.tls, mux)
	ready()
	select {
	case err = <-live.Done():
	case err = <-failures:
	}
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, h := range []*http.Server{public, private} {
		if h.Shutdown(stop) != nil {
			h.Close()
		}
	}
	return err
}
