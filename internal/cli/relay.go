package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/server"
)

const rememberRelayHelp = "with --hosted or --relay, reconnect whenever this server starts until bonito share off"

const relayHelp = "connect outward to a Bonito relay using a private relay.json FILE for this run"

func init() {
	register(Command{Name: "relay", Summary: "Run a single-host Bonito relay on a reachable machine", Run: runRelay})
}

func runRelay(ctx context.Context, env Env, args []string) error {
	fs := flags("relay")
	host := fs.String("host", "", "DNS name or IP reachable from both computers")
	dir := fs.String("data", "bonito-relay", "private relay directory, separate from your drive")
	port := fs.Uint("port", 7421, "public TCP port for Bonito clients")
	control := fs.Uint("control-port", 7422, "TLS registration port for the drive host")
	if _, ok, err := parse(env, fs, args, "relay --host HOST [options]", 0); !ok {
		return err
	}
	if *host == "" || *dir == "" || *port == 0 || *control == 0 || *port > 65535 || *control > 65535 || *port == *control {
		return Usagef("give --host, a private directory and two different ports from 1 to 65535")
	}
	if err := checkRelayDir(*dir, true); err != nil {
		return err
	}
	lock, err := tryLock(filepath.Join(*dir, "service.lock"))
	if err != nil {
		return fmt.Errorf("cannot lock relay state: %w", err)
	}
	defer lock.Close()
	address := func(n uint) string { return net.JoinHostPort(*host, strconv.Itoa(int(n))) }
	return server.RunRelay(ctx, *dir, address(*port), address(*control), func(path string) {
		fmt.Fprintf(env.Stderr, "Relay listening on TCP ports %d and %d. Transfer only %s privately to your drive computer. There, run bonito up --relay /path/to/relay.json\n", *port, *control, clean(path))
	})
}

func checkRelayDir(dir string, create bool) error {
	if _, err := os.Lstat(dir); create && errors.Is(err, os.ErrNotExist) {
		if err := privatefile.Mkdir(dir); err != nil {
			return err
		}
	}
	return privatefile.CheckCache(dir)
}
