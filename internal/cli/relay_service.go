package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/relaypool"
	"github.com/bonito-labs/drive/internal/relayregistry"
	"github.com/bonito-labs/drive/internal/server"
)

func init() {
	for _, cmd := range []struct{ action, summary string }{
		{"add", "Reserve a drive and issue a one-time activation code"},
		{"remove", "Revoke a hosted drive by public port"},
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
	var host, bind, listen, crt, key string
	if action != "serve" {
		fs.IntVar(&port, "port", 0, "public drive TCP port")
	}
	switch action {
	case "add":
		fs.StringVar(&host, "host", "", "relay DNS name or IP address")
		fs.IntVar(&control, "control-port", 0, "drive registration TCP port")
	case "serve":
		fs.StringVar(&bind, "bind", "", "IP to bind for drive traffic (default all)")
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
	if action == "add" {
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
		if _, err := os.Lstat(*dir); errors.Is(err, os.ErrNotExist) {
			if err := privatefile.Mkdir(*dir); err != nil {
				return err
			}
		}
	}
	if err := privatefile.CheckCache(*dir); err != nil {
		return err
	}
	lock, err := tryLock(filepath.Join(*dir, "service.lock"))
	if err != nil {
		return fmt.Errorf("cannot lock service state (stop the service before changing drives): %w", err)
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
	case "remove":
		return relayregistry.Remove(*dir, port)
	}
	if crt == "" || key == "" {
		return Usagef("give --cert and --key for HTTPS enrollment")
	}
	public, err := tls.LoadX509KeyPair(crt, key)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer l.Close()
	return serveHosted(ctx, *dir, bind, l, public, func() { fmt.Fprintf(env.Stderr, "Serving relay enrollment on %s\n", l.Addr()) })
}

func serveHosted(ctx context.Context, dir, bind string, l net.Listener, public tls.Certificate, ready func()) error {
	tenants, err := relayregistry.Load(dir)
	if err != nil {
		return err
	}
	cert, pin, err := server.RelayIdentity(dir)
	if err != nil {
		return err
	}
	h := &http.Server{Handler: relayregistry.Handler(dir, pin), ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192, TLSConfig: &tls.Config{Certificates: []tls.Certificate{public}, MinVersion: tls.VersionTLS12}}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	started := make(chan struct{})
	poolDone := make(chan error, 1)
	go func() { poolDone <- relaypool.Serve(ctx, bind, tenants, cert, func() { close(started) }) }()
	select {
	case err := <-poolDone:
		return err
	case <-started:
	}
	httpDone := make(chan error, 1)
	go func() { httpDone <- h.ServeTLS(l, "", "") }()
	ready()
	select {
	case err := <-poolDone:
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if h.Shutdown(stop) != nil {
			h.Close()
		}
		<-httpDone
		return err
	case err := <-httpDone:
		cancel()
		h.Close()
		<-poolDone
		return err
	}
}
