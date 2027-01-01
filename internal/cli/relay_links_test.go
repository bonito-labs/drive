package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/server"
)

func TestRelayFileAndFollowerLinks(t *testing.T) {
	public, _, start := relayFixture(t)
	path, shutdown := start()
	host := newComputer(t)
	host.up(t, "--relay", path, "--remember-relay")
	if r := bonito(host, "hello", "put", "-", "report.txt"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	waitRelay(t, host, true)
	report := host.status(t)
	if s := report.Here; s == nil || !s.Relay || !s.RelayConnected || s.RelayPending || !s.RelayRemembered || s.URL != "https://"+public {
		t.Fatalf("unexpected local relay state: %+v", s)
	}
	var made struct {
		api.Link
		LocalURL string `json:"local_url"`
	}
	out := host.ok(t, "link", "report.txt", "--json").out
	if err := json.Unmarshal([]byte(out), &made); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(made.URL, "https://"+public+"/l/") || made.Fingerprint == "" || made.Fingerprint != report.Sharing.Fingerprint || !strings.HasPrefix(made.LocalURL, report.URL+"/l/") {
		t.Fatal("file link did not include both the pinned relay address and local alternative")
	}
	download := &http.Client{Transport: &http.Transport{TLSClientConfig: client.PinnedTLS(made.Fingerprint)}, Timeout: 5 * time.Second}
	defer download.CloseIdleConnections()
	resp, err := download.Get(made.URL)
	if err != nil {
		t.Fatal("could not download the file using the advertised certificate pin")
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || string(data) != "hello" {
		t.Fatal("pinned relay file download failed")
	}
	text := host.ok(t, "link", "report.txt")
	if !strings.Contains(text.errOut, "certificate") || !strings.Contains(text.errOut, report.URL+"/l/") {
		t.Fatal("file link did not explain certificate requirements and the local alternative")
	}
	if r := host.run("link", "revoke", strings.TrimSpace(text.out)); r.status != 0 {
		t.Fatal("could not revoke relay file link by URL")
	}
	line := host.ok(t, "follow", "add", "--yes")
	link, err := client.ParseLink(strings.Trim(strings.TrimPrefix(line.out, "bonito follow "), "'\n"))
	if err != nil || link.Kind != "follow" || link.URL != "https://"+public || link.Fingerprint != made.Fingerprint || strings.Contains(line.errOut, "bonito share on") {
		t.Fatal("follower link did not use the pinned relay address")
	}
	shutdown()
	waitRelay(t, host, false)
	report = host.status(t)
	if s := report.Here; s == nil || !s.Relay || s.RelayConnected || !s.RelayPending || !s.RelayRemembered || s.URL != report.URL {
		t.Fatalf("unexpected offline state: %+v", s)
	}
	for _, args := range [][]string{{"link", "report.txt"}, {"follow", "add"}, {"follow", "add", "--yes"}} {
		r := host.run(args...)
		if r.status == 0 || r.out != "" || !strings.Contains(r.errOut, "disconnected") || !strings.Contains(r.errOut, "bonito reach") || strings.Contains(r.errOut, "on this network") {
			t.Fatalf("%v offered a link or failed to explain the outage", args)
		}
	}
	// The relay can disconnect after the CLI has prompted for confirmation.
	// The local endpoint must also refuse to make the line.
	var follow server.FollowLine
	err = server.Local(t.Context(), report.Data, report.URL, "follow/add", map[string]bool{"share": true}, &follow, nil)
	if api.CodeOf(err) != api.CodeUnavailable || !strings.Contains(err.Error(), "bonito reach") || follow.Link != "" {
		t.Fatalf("follow/add while disconnected: %v", err)
	}
	if out := host.ok(t, "link", "list").out; !strings.Contains(out, made.ID) {
		t.Fatal("existing link unavailable during outage")
	}
	host.ok(t, "link", "revoke", made.ID)
	if out := host.ok(t, "link", "list").out; !strings.Contains(out, "No links.") {
		t.Fatal("offline request created a new file link")
	}
	host.ok(t, "share", "off")
	if s := host.status(t).Here; s == nil || !s.Relay || s.RelayConnected || s.RelayPending || s.RelayRemembered {
		t.Fatalf("unexpected sharing-off state: %+v", s)
	}
	if r := host.run("follow", "add", "--yes"); r.status == 0 || !strings.Contains(r.errOut, "Relay sharing is off") {
		t.Fatal("follow add did not explain disabled relay sharing")
	}
}

func TestLocalOnlyFileAndFollowerLinks(t *testing.T) {
	host := newComputer(t)
	local := host.up(t).URL
	if r := bonito(host, "hello", "put", "-", "report.txt"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	if out := host.ok(t, "link", "report.txt").out; !strings.HasPrefix(out, local+"/l/") {
		t.Fatal("ordinary local-only file link unavailable")
	}
	if r := host.ok(t, "follow", "add", "--yes"); !strings.Contains(r.out, local+"/follow#") || !strings.Contains(r.errOut, "only works on this computer") {
		t.Fatal("ordinary local-only follower line unavailable")
	}
}
