package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestLinkCommands(t *testing.T) {
	d := newDesk(t)
	d.at("team", "docs/a b.txt", "hello")
	made := d.ok("link", "docs/a b.txt", "--for", "2h")
	address := strings.TrimSpace(made.out)
	if strings.Count(made.out, "\n") != 1 || !strings.Contains(address, "/l/") || !strings.HasSuffix(address, "/a%20b.txt") || !strings.Contains(made.errOut, "bonito link revoke lnk_") {
		t.Fatalf("%+v", made)
	}
	// The test server has no listener of its own, so its links have the default address.
	at := address[strings.Index(address, "/l/"):]
	if !strings.Contains(made.errOut, "on this computer can also use "+d.url+at) {
		t.Fatalf("no address for this computer: %+v", made)
	}
	get := func() (int, string) {
		resp, err := http.Get(d.url + at)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if status, body := get(); status != 200 || body != "hello" {
		t.Fatal(status, body)
	}
	if r := d.ok("link", "list"); !strings.Contains(r.out, "docs/a b.txt") || strings.Contains(r.out, "/l/") {
		t.Fatalf("%+v", r)
	}
	d.ok("drive", "create", "other")
	d.exits(ExitUsage, "--for is from 1m to 168h", "link", "docs/a b.txt", "--drive", "team", "--for", "200h")
	d.exits(ExitUsage, "give one file", "link", "--drive", "team")
	d.exits(ExitNotFound, "nothing.txt", "link", "nothing.txt", "--drive", "team")
	d.ok("link", "revoke", address)
	if status, _ := get(); status != 404 {
		t.Fatal(status)
	}
	d.exits(ExitNotFound, "no such link", "link", "revoke", address)
}

func TestTokenRevokeSaysWhatElseEnded(t *testing.T) {
	d := newDesk(t)
	d.at("team", "a.txt", "hello")
	made, err := d.owner.CreateToken(t.Context(), api.TokenRequest{Label: "old laptop", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	laptop := client.New(client.Config{URL: d.url, Token: made.Secret})
	for range 2 {
		if _, err := laptop.CreateInvite(t.Context(), "team", api.Editor, 0); err != nil {
			t.Fatal(err)
		}
	}
	drive, err := laptop.Open(t.Context(), "team")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drive.(api.Links).CreateLink(t.Context(), api.LinkRequest{Path: "a.txt"}); err != nil {
		t.Fatal(err)
	}
	if r := d.ok("token", "revoke", made.Info.ID); !strings.Contains(r.out, "Also ended, as it had made them: 2 invitations, 1 link to a file.\n") {
		t.Fatalf("%q", r.out)
	}
}
