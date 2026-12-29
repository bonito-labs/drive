// Command dev serves the console over a real server with seeded data in a
// temporary folder, so the browser app can be built and tested.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/web"
)

type options struct {
	addr, static, seed string
	latency            time.Duration
	busy               bool
}

func main() {
	var opt options
	flag.StringVar(&opt.addr, "addr", "127.0.0.1:0", "address to listen on")
	flag.StringVar(&opt.static, "static", "", "serve static files from this folder instead of the built-in copy")
	flag.StringVar(&opt.seed, "seed", "demo", "demo, empty, many or team")
	flag.BoolVar(&opt.busy, "busy", false, "with -seed team, keep two agents saving files")
	flag.DurationVar(&opt.latency, "latency", 0, "delay before every answer")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, opt, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// run serves until ctx ends, then removes the data.
func run(ctx context.Context, opt options, out io.Writer) error {
	console := web.Handler()
	if opt.static != "" {
		root, err := os.OpenRoot(opt.static)
		if err != nil {
			return err
		}
		defer root.Close()
		console = web.HandlerFS(root.FS())
	}
	data, err := os.MkdirTemp("", "bonito-dev-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(data)
	clock := &clock{}
	srv, err := server.New(server.Config{Data: data, Name: "Bonito dev", Console: console, Now: clock.Now})
	if err != nil {
		return err
	}
	defer srv.Close()
	listener, err := net.Listen("tcp", opt.addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	base := "http://" + listener.Addr().String()
	srv.SetPlace(server.Place{URL: base})
	start, err := seed(srv, clock, base, opt.seed)
	if err != nil {
		return err
	}

	if opt.busy {
		if start.busy == nil {
			return errors.New("-busy needs -seed team")
		}
		defer keepBusy(ctx, start.busy, 4*time.Second)()
	}

	httpServer := &http.Server{Handler: delayed(srv, opt.latency), ReadHeaderTimeout: 10 * time.Second}
	stopped := context.AfterFunc(ctx, func() { httpServer.Close() })
	defer stopped()
	if err := json.NewEncoder(out).Encode(start); err != nil {
		return err
	}
	if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func delayed(h http.Handler, latency time.Duration) http.Handler {
	if latency == 0 {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(latency):
			h.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	})
}
