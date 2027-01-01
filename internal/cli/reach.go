package cli

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os/exec"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/server"
)

func init() {
	register(Command{Name: "reach", Summary: "Show how other computers can get to this server", Run: reach})
}

type way struct {
	Way      string   `json:"way"` // "address", "lan", "private" or "tunnel"
	Say      string   `json:"say"`
	Commands []string `json:"commands,omitempty"`
}

type reachReport struct {
	Running bool  `json:"running"`
	Ways    []way `json:"ways"`
}

type netAddress struct {
	name string
	ip   netip.Addr
}

// What reach looks at. Tests replace them.
var (
	netAddresses = func() []netAddress {
		var out []netAddress
		interfaces, _ := net.Interfaces()
		for _, i := range interfaces {
			if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
				continue
			}
			addresses, _ := i.Addrs()
			for _, a := range addresses {
				if n, ok := a.(*net.IPNet); ok {
					if ip, ok := netip.AddrFromSlice(n.IP); ok {
						out = append(out, netAddress{i.Name, ip.Unmap()})
					}
				}
			}
		}
		return out
	}
	lookPath = exec.LookPath
)

func reach(ctx context.Context, env Env, args []string) error {
	fs := flags("reach")
	data := fs.String("data", "", "`FOLDER` of the server (default: the Bonito folder of this computer)")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, ok, err := parse(env, fs, args, "reach [options]", 0); !ok {
		return err
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	report := reachReport{Ways: []way{}}
	run, ok := running(ctx, dir)
	if report.Running = ok; ok {
		saved, _, err := localAccount(ctx, env, run.URL)
		if err != nil {
			return err
		}
		state, err := serverShare(ctx, saved, nil)
		if err != nil {
			return err
		}
		report.Ways = ways(run.URL, state, server.CertificateProblem(dir))
		if warning := server.RenewalProblem(dir); warning != "" {
			report.Ways = append(report.Ways, way{Way: "address", Say: "Warning: " + warning})
		}
	}
	if *asJSON {
		return printJSON(env.Stdout, report)
	}
	if !report.Running {
		fmt.Fprintln(env.Stdout, "The server here is not running. Start it with bonito up.")
		return nil
	}
	for _, w := range report.Ways {
		fmt.Fprintln(env.Stdout, clean(w.Say))
		for _, c := range w.Commands {
			fmt.Fprintf(env.Stdout, "  %s\n", clean(c))
		}
	}
	return nil
}

func ways(local string, state shareState, problem string) []way {
	if state.Relay {
		if !state.Share {
			return []way{{Way: "relay", Say: "Bonito relay: sharing is off.", Commands: []string{"bonito share on"}}}
		}
		if state.relayPending() {
			return []way{{Way: "relay", Say: pendingRelay + " If this continues, check whether your registration expired or was revoked. For a hosted relay, repeat bonito relay-connect with --replace and restart with --hosted."}}
		}
		return []way{{Way: "relay", Say: "Bonito relay: " + state.URL, Commands: []string{"bonito invite --me"}}}
	}
	// An https address with no certificate of its own to pin already works from
	// elsewhere, and its links carry it.
	if strings.HasPrefix(state.URL, "https://") && state.Fingerprint == "" && !onThisComputer(state.URL) {
		out := []way{{Way: "address", Say: "Address: links lead to " + state.URL + ". Invite with:", Commands: []string{"bonito invite"}}}
		if problem != "" {
			out = append(out, way{Way: "address", Say: "Not ready: " + problem})
		}
		return out
	}
	port := "7420"
	if u, err := url.Parse(local); err == nil && u.Port() != "" {
		port = u.Port()
	}
	var out []way
	if state.Share {
		out = append(out, way{Way: "lan", Say: "Local network: shared at " + state.URL + ". Invite with:", Commands: []string{"bonito invite"}})
	} else {
		out = append(out, way{Way: "lan", Say: "Local network: not shared. To share:", Commands: []string{"bonito share on"}})
	}

	for _, a := range netAddresses() {
		if !a.ip.Is4() || !a.ip.IsPrivate() || !slices.ContainsFunc([]string{"wg", "zt", "tun", "utun", "nebula", "ppp"}, func(prefix string) bool { return strings.HasPrefix(a.name, prefix) }) {
			continue
		}
		out = append(out, way{Way: "private", Say: "Private network on " + a.name + ": for computers on it, make links with:", Commands: []string{"bonito invite --at " + a.ip.String()}})
	}
	for _, tunnel := range []struct{ program, start, host string }{
		{"cloudflared", "cloudflared tunnel --url http://127.0.0.1:" + port, "NAME.trycloudflare.com"},
		{"ngrok", "ngrok http http://127.0.0.1:" + port, "NAME.ngrok-free.app"},
	} {
		if _, err := lookPath(tunnel.program); err == nil {
			out = append(out, way{Way: "tunnel", Say: "Tunnel from anywhere with " + tunnel.program + ". Put the name it prints in the second command:", Commands: []string{
				tunnel.start, "bonito down && bonito serve --url https://" + tunnel.host}})
		}
	}
	return out
}
