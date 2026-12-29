package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/bonito-labs/drive/internal/server"
)

func init() {
	register(Command{Name: "health", Summary: "Check that a server answers, for a container or a monitor", Run: health})
}

func health(ctx context.Context, env Env, args []string) error {
	fs := flags("health")
	rest, ok, err := parse(env, fs, args, "health [ADDRESS]", -1)
	if !ok {
		return err
	}
	address := localAddress
	if len(rest) == 1 {
		address = rest[0]
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || len(rest) > 1 {
		return Usagef("give the address the server listens on, such as %s.", localAddress)
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	address = net.JoinHostPort(host, port)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/v1/me", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("No server answers at %s.", clean(address))
	}
	resp.Body.Close()
	// Without a sign-in the right answer is a refusal, from Bonito.
	// A server that follows or has moved refuses in its own way.
	refused := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusMisdirectedRequest
	if !refused || resp.Header.Get(server.InstanceHeader) == "" {
		return fmt.Errorf("What answers at %s is not a Bonito server.", clean(address))
	}
	fmt.Fprintln(env.Stdout, "ok")
	return nil
}
