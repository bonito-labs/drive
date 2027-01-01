package cli

import (
	"context"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/client"
)

func TestTailscaleAddress(t *testing.T) {
	oldLook, oldStatus, oldAddresses := lookPath, tailscaleStatus, netAddresses
	t.Cleanup(func() { lookPath, tailscaleStatus, netAddresses = oldLook, oldStatus, oldAddresses })
	lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	if _, err := tailscaleAddress(t.Context()); err == nil {
		t.Fatal("no CLI")
	}
	lookPath = func(string) (string, error) { return "tailscale", nil }
	netAddresses = func() []netAddress {
		return []netAddress{{"eth0", netip.MustParseAddr("192.168.1.2")}, {"vpn", netip.MustParseAddr("100.64.1.7")}}
	}
	for _, tt := range []struct{ status, want string }{
		{`{"BackendState":"Stopped","Self":{"TailscaleIPs":["100.64.1.7"]}}`, ""},
		{`{"BackendState":"Running","Self":{"TailscaleIPs":["100.64.1.9"]}}`, ""},
		{`{"BackendState":"Running","Self":{"TailscaleIPs":["192.168.1.2"]}}`, ""},
		{`{"BackendState":"Running","Self":{"TailscaleIPs":["::1","100.64.1.7"]}}`, "100.64.1.7:7421"},
	} {
		tailscaleStatus = func(context.Context) ([]byte, error) { return []byte(tt.status), nil }
		got, err := tailscaleAddress(t.Context())
		if got != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("status %s: got %q, %v", tt.status, got, err)
		}
	}
	tailscaleStatus = func(context.Context) ([]byte, error) {
		return []byte(`{"BackendState":"Running","Self":{"TailscaleIPs":["100.64.1.7"]}}`), nil
	}
	active := shareState{Share: true, URL: "https://100.64.1.7:7421", Fingerprint: "pin"}
	if got := ways(t.Context(), "", active, ""); len(got) != 1 || got[0].Way != "tailscale" {
		t.Fatalf("private listener advertised other routes: %+v", got)
	}
}

func TestTailscaleUp(t *testing.T) {
	a := newComputer(t)
	old := tailscaleAddress
	t.Cleanup(func() { tailscaleAddress = old })
	// Exercise a real private listener, without accessing a tailnet.
	tailscaleAddress = func(context.Context) (string, error) { return "127.0.0.1:0", nil }
	for _, args := range [][]string{
		{"up", "--tailscale", "--domain", "drive.example.com"},
		{"serve", "--tailscale", "--url", "https://drive.example.com"},
		{"serve", "--tailscale", "--lan", "127.0.0.1:0"},
		{"serve", "--tailscale", "--behind-proxy"},
	} {
		if r := a.run(args...); r.status == 0 || !strings.Contains(r.errOut, "--tailscale") {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	up := a.up(t, "--tailscale")
	if !strings.HasPrefix(up.Tailscale, "https://127.0.0.1:") {
		t.Fatal(up.Tailscale)
	}
	for _, args := range [][]string{{"invite"}, {"invite", "--me"}} {
		raw := linkIn(t, a.ok(t, args...).out)
		link, err := client.ParseLink(raw)
		if err != nil || link.URL != up.Tailscale || link.Fingerprint == "" {
			t.Fatalf("wrong pinned address for %v: %v", args, err)
		}
		if len(args) == 2 {
			laptop := newComputer(t)
			laptop.ok(t, "join", raw)
			if laptop.saved(t).Fingerprint != link.Fingerprint {
				t.Fatal("join did not keep the certificate pin")
			}
		}
	}
	a.ok(t, "down")
	a.up(t)
	if state := a.status(t).Sharing; state == nil || !state.Share || state.URL != up.Tailscale {
		t.Fatalf("restart lost the private listener: %+v", state)
	}
	a.ok(t, "share", "off")
	if r := a.run("up", "--tailscale"); r.status == 0 || !strings.Contains(r.errOut, "bonito down") {
		t.Fatalf("unexpected success or no restart hint: %+v", r)
	}
	if a.status(t).Sharing.Share {
		t.Fatal("unexpected sharing")
	}
}
