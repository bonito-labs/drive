package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/client"
)

// The server started by these tests gets its public ports from here, and an
// authority nothing listens on, so that no test can ever ask Let's Encrypt.
func init() {
	httpsAddress, httpAddress = os.Getenv("BONITO_TEST_HTTPS"), os.Getenv("BONITO_TEST_HTTP")
}

func freeLoopback(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestUpWithDomain(t *testing.T) {
	if managed() {
		t.Skip("this computer runs the service")
	}
	c := newComputer(t)
	t.Setenv("BONITO_ACME_URL", "http://127.0.0.1:1/dir")
	t.Setenv("BONITO_TEST_HTTPS", freeLoopback(t))
	t.Setenv("BONITO_TEST_HTTP", freeLoopback(t))
	c["BONITO_ACME_URL"] = "http://127.0.0.1:1/dir"
	if r := c.run("up", "--domain", "https://drive.example.test"); r.status != ExitUsage {
		t.Fatalf("an address for a domain: %+v", r)
	}
	// On Linux this is the service's work, which the container test covers.
	r := c.run("up", "--domain", "Drive.Example.test")
	if strings.Contains(r.errOut, "systemd") || strings.Contains(r.errOut, "sudo ") {
		t.Skip("up --domain sets up the service here")
	}
	if r.status != 0 {
		t.Fatalf("up: %+v", r)
	}
	for _, want := range []string{"https://drive.example.test", "bonito join 'https://drive.example.test/signin#", "does not come back"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("up does not say %q:\n%s", want, r.out)
		}
	}
	if r = c.ok(t, "share", "off"); r.status != 0 {
		t.Error(r)
	}
	if r = c.run("share", "on"); r.status == 0 || !strings.Contains(r.errOut, "already reachable at https://drive.example.test") {
		t.Errorf("share on: %+v", r)
	}
	r = c.ok(t, "invite", "--me")
	if _, err := client.ParseLink(strings.Split(r.out, "'")[1]); err != nil || !strings.Contains(r.out, "https://drive.example.test/signin#") {
		t.Errorf("invite: %+v", r)
	}
	if r = c.run("invite", "--me", "--at", "100.64.1.2"); r.status == 0 || !strings.Contains(r.errOut, "Leave --at out") {
		t.Errorf("--at with a domain: %+v", r)
	}
	r = c.ok(t, "reach")
	if !strings.Contains(r.out, "https://drive.example.test") || strings.Contains(r.out, "share on") {
		t.Errorf("reach: %s", r.out)
	}

	if r = c.ok(t, "status"); !strings.Contains(r.out, "Reachable at: https://drive.example.test") || strings.Contains(r.out, "share on") {
		t.Errorf("status: %s", r.out)
	}

	// A plain up remembers it, and none forgets it.
	c.ok(t, "down")
	c.ok(t, "up")
	if r = c.ok(t, "invite", "--me"); !strings.Contains(r.out, "https://drive.example.test/") {
		t.Errorf("not remembered: %s", r.out)
	}
	c.ok(t, "down")
	c.ok(t, "up", "--domain", "none")
	if r = c.run("invite", "--me", "--yes"); strings.Contains(r.out, "example.test") {
		t.Errorf("not forgotten: %+v", r)
	}
}

func TestInviteAt(t *testing.T) {
	c := newComputer(t)
	c.ok(t, "up")
	if r := c.run("invite", "--me"); r.status == 0 {
		t.Fatalf("a link from a server nobody can reach: %+v", r)
	}
	r := c.ok(t, "invite", "--me", "--yes", "--at", "100.101.102.103")
	link, err := client.ParseLink(strings.Split(r.out, "'")[1])
	if err != nil || !strings.HasPrefix(link.URL, "https://100.101.102.103:") || link.Fingerprint == "" {
		t.Errorf("--at: %+v %v", link, err)
	}
	for _, bad := range []string{"host.example.com", "1.2.3.4'; rm -rf /", "a b.local"} {
		if r := c.run("invite", "--me", "--at", bad); r.status != ExitUsage {
			t.Errorf("--at %q: %+v", bad, r)
		}
	}
}

func TestReach(t *testing.T) {
	c := newComputer(t)
	if r := c.ok(t, "reach"); !strings.Contains(r.out, "bonito up") {
		t.Errorf("with no server: %s", r.out)
	}
	c.ok(t, "up")
	old, oldLook, oldStatus := netAddresses, lookPath, tailscaleStatus
	t.Cleanup(func() { netAddresses, lookPath, tailscaleStatus = old, oldLook, oldStatus })
	netAddresses = func() []netAddress {
		return []netAddress{
			{"eth0", netip.MustParseAddr("192.168.1.5")}, {"tailscale0", netip.MustParseAddr("100.64.0.9")},
			{"wg0", netip.MustParseAddr("10.8.0.1")}, {"utun3", netip.MustParseAddr("fe80::1")},
		}
	}
	lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	tailscaleStatus = func(context.Context) ([]byte, error) {
		return []byte(`{"Self":{"DNSName":"box.tail1.ts.net.","TailscaleIPs":["100.64.0.9"]}}`), nil
	}
	r := c.ok(t, "reach")
	for _, want := range []string{"Local network: not shared", "bonito share on", "bonito invite --at 100.64.0.9", "tailscale serve --bg ",
		"--url https://box.tail1.ts.net\n", "Private network on wg0", "--at 10.8.0.1", "cloudflared tunnel --url http://127.0.0.1:", "ngrok http http://127.0.0.1:"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("reach does not say %q:\n%s", want, r.out)
		}
	}
	if strings.Contains(r.out, "192.168.1.5") || strings.Contains(r.out, "utun3") {
		t.Errorf("reach says too much:\n%s", r.out)
	}
	var report reachReport
	if err := json.Unmarshal([]byte(c.ok(t, "reach", "--json").out), &report); err != nil || !report.Running || len(report.Ways) != 6 {
		t.Errorf("json: %+v %v", report, err)
	}

	// A name that is not one must not reach a line to paste.
	tailscaleStatus = func(context.Context) ([]byte, error) {
		return []byte(`{"Self":{"DNSName":"$(boom).ts.net.","TailscaleIPs":[]}}`), nil
	}
	lookPath = func(name string) (string, error) {
		if name == "tailscale" {
			return "tailscale", nil
		}
		return "", os.ErrNotExist
	}
	netAddresses = func() []netAddress { return []netAddress{{"utun4", netip.MustParseAddr("100.64.0.9")}} }
	if r = c.ok(t, "reach"); strings.Contains(r.out, "boom") || strings.Contains(r.out, "cloudflared") || !strings.Contains(r.out, "--at 100.64.0.9") {
		t.Errorf("reach:\n%s", r.out)
	}
}

func TestCertificateNotRenewed(t *testing.T) {
	c := newComputer(t)
	up := c.up(t)
	dir := filepath.Join(up.Data, "acme")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const name = "drive.example.test"
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name},
		NotBefore: time.Now().Add(-85 * 24 * time.Hour), NotAfter: time.Now().Add(5*24*time.Hour + time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string][]byte{
		name: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), "renewal-domain": []byte(name + "\n"), "renewal": []byte("no route\x1b[31m\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, file), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range []string{"status", "reach"} {
		r := c.ok(t, command)
		for _, want := range []string{"Warning: The certificate of " + name + " could not be renewed. It runs out in 5 days.", "no route[31m"} {
			if !strings.Contains(r.out, want) {
				t.Errorf("%s does not say %q:\n%s", command, want, r.out)
			}
		}
	}
}
