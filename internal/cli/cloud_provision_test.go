package cli

import (
	"encoding/json"
	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"strings"
	"testing"
)

func TestCloudProvision(t *testing.T) {
	operator, place := overTLS(t)
	r := operator.ok("cloud", "provision", "Workshop", "--json")
	var invite api.Invite
	if err := json.Unmarshal([]byte(r.out), &invite); err != nil || invite.Role != api.Owner || invite.Drive == "" {
		t.Fatal("missing owner invite", err)
	}
	link, err := client.ParseLink(invite.URL)
	if err != nil || link.URL != place.URL || link.Fingerprint != place.Fingerprint || link.Kind != "join" {
		t.Fatal("wrong invite address or type", err)
	}
	if r := operator.run("cloud", "provision", "workshop"); r.status == 0 {
		t.Fatal("reissued access to existing drive")
	}
	customer := newComputer(t)
	customer.ok(t, "join", "--name", "Customer", invite.URL)
	if got := customer.ok(t, "drive", "list").out; !strings.Contains(got, "Workshop") || strings.Contains(got, "team") {
		t.Fatal("unexpected membership", got)
	}
	if r := customer.run("cloud", "provision", "other"); r.status != ExitDenied {
		t.Fatalf("non-admin provision: %d %s", r.status, r.errOut)
	}
	if r := bonito(customer, "persistent", "put", "-", "note.txt"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	if got := operator.ok("cat", "--drive", "Workshop", "note.txt").out; got != "persistent" {
		t.Fatal(got)
	}
	if r := newComputer(t).run("join", invite.URL); r.status == 0 {
		t.Fatal("reused owner invitation")
	}
}
func TestCloudProvisionRequiresHTTPS(t *testing.T) {
	c := newComputer(t)
	c.up(t)
	if r := c.run("cloud", "provision", "Nope"); r.status == 0 || !strings.Contains(r.errOut, "HTTPS") {
		t.Fatal(r.errOut)
	}
	if strings.Contains(c.ok(t, "drive", "list").out, "Nope") {
		t.Fatal("left an unreachable drive")
	}
}
