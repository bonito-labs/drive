package cli

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/server"
)

func TestCloudProvision(t *testing.T) {
	s, err := server.New(server.Config{Data: t.TempDir(), Name: "hosted"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewTLSServer(s)
	defer web.Close()
	s.SetPlace(server.Place{URL: web.URL})
	token, err := s.Store.Setup(t.Context(), "Admin", "test")
	if err != nil {
		t.Fatal(err)
	}
	pin := client.Fingerprint(web.Certificate())
	operator := &desk{t: t, vars: map[string]string{"BONITO_HOME": t.TempDir()}}
	if err := config.Update(operator.getenv, func(c *config.Config) error {
		c.Set(config.Server{Name: "hosted", URL: web.URL, Token: token.Secret, Fingerprint: pin})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	operator.ok("drive", "create", "team")
	r := operator.ok("cloud", "provision", "Workshop", "--json")
	var invite api.Invite
	if err := json.Unmarshal([]byte(r.out), &invite); err != nil || invite.Role != api.Owner || invite.Drive == "" {
		t.Fatal("missing owner invite", err)
	}
	link, err := client.ParseLink(invite.URL)
	if err != nil || link.URL != web.URL || link.Fingerprint != "" || link.Kind != "join" {
		t.Fatal("wrong invite address or type", err)
	}
	if r := operator.run("cloud", "provision", "workshop"); r.status == 0 {
		t.Fatal("reissued access to existing drive")
	}
	// Trust the test certificate locally, after checking the advertised link.
	invite.URL += "." + pin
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

func TestCloudProvisionRejectsLAN(t *testing.T) {
	operator, _ := overTLS(t)
	operator.fails("public HTTPS", "cloud", "provision", "Nope")
	if strings.Contains(operator.ok("drive", "list").out, "Nope") {
		t.Fatal("created a drive on a LAN host")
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
