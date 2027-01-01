package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/server"
)

func init() {
	register(Command{Name: "reach", Summary: "Show how other computers can get to this server", Run: reach})
}

type way struct {
	Way      string   `json:"way"` // "address", "lan", "tailscale", "private" or "tunnel"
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
	lookPath        = exec.LookPath
	tailscaleStatus = func(ctx context.Context) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		cmd := withoutKeys(exec.CommandContext(ctx, "tailscale", "status", "--json"))
		cmd.WaitDelay = time.Second
		return cmd.Output()
	}
)

var (
	sharedAddresses = netip.MustParsePrefix("100.64.0.0/10") // what Tailscale hands out
	dnsName         = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)
)

const tailscaleHelp = "share over HTTPS on this computer's Tailscale IPv4 only (remembered until bonito share off)"

type tailStatus struct {
	BackendState string
	Self         struct {
		DNSName      string
		TailscaleIPs []netip.Addr
	}
}

// A 100.64/10 interface on its own could belong to an ISP. Require an
// address reported by the running client and assigned on this host.
var tailscaleAddress = func(ctx context.Context) (string, error) {
	if _, err := lookPath("tailscale"); err != nil {
		return "", fmt.Errorf("Install the Tailscale CLI on this computer and sign in before using --tailscale.")
	}
	raw, err := tailscaleStatus(ctx)
	var status tailStatus
	if err != nil || json.Unmarshal(raw, &status) != nil || status.BackendState != "Running" {
		return "", fmt.Errorf("Tailscale is not ready. Check tailscale status and sign in before using --tailscale.")
	}
	for _, a := range netAddresses() {
		if sharedAddresses.Contains(a.ip) && slices.Contains(status.Self.TailscaleIPs, a.ip) {
			return net.JoinHostPort(a.ip.String(), "7421"), nil
		}
	}
	return "", fmt.Errorf("No local Tailscale IPv4 address. Use --tailscale on a computer with a Tailscale network interface.")
}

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
		report.Ways = ways(ctx, run.URL, state, server.CertificateProblem(dir))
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

func ways(ctx context.Context, local string, state shareState, problem string) []way {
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

	var status tailStatus
	_, missing := lookPath("tailscale")
	if missing == nil {
		if data, err := tailscaleStatus(ctx); err == nil {
			json.Unmarshal(data, &status)
		}
	}
	var tailscale netip.Addr
	if i := slices.IndexFunc(status.Self.TailscaleIPs, netip.Addr.Is4); i >= 0 {
		tailscale = status.Self.TailscaleIPs[i]
	}
	var private []netAddress
	for _, a := range netAddresses() {
		switch {
		case !a.ip.Is4():
		case sharedAddresses.Contains(a.ip):
			if status.BackendState == "Running" && slices.Contains(status.Self.TailscaleIPs, a.ip) {
				if u, err := url.Parse(state.URL); err == nil && state.Share && u.Hostname() == a.ip.String() && state.Fingerprint != "" {
					return []way{{Way: "tailscale", Say: "Tailscale: shared at " + state.URL + ". Invite with:", Commands: []string{"bonito invite", "bonito invite --me"}}}
				}
				if !state.Share {
					out = append(out, way{Way: "tailscale", Say: "To share only on Tailscale, restart the server after saving your work:", Commands: []string{"bonito down", "bonito up --tailscale"}})
				}
			}
			tailscale = cmp.Or(tailscale, a.ip)
		case a.ip.IsPrivate() && slices.ContainsFunc([]string{"wg", "zt", "tun", "utun", "nebula", "ppp"}, func(prefix string) bool { return strings.HasPrefix(a.name, prefix) }):
			private = append(private, a)
		}
	}
	if tailscale.IsValid() {
		out = append(out, way{Way: "tailscale", Say: "Tailscale: for your devices on it, make links with:", Commands: []string{"bonito invite --at " + tailscale.String()}})
		if name := strings.ToLower(strings.TrimSuffix(status.Self.DNSName, ".")); dnsName.MatchString(name) {
			out = append(out, way{Way: "tailscale", Say: "Or with a certificate browsers accept, over Tailscale Serve:", Commands: []string{
				"tailscale serve --bg " + port, "bonito down && bonito serve --url https://" + name}})
		}
	}
	for _, a := range private {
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
