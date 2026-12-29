package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestRenameMeInBrowser(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	cookie := x.browser()
	me, err := x.boss.Me(ctx)
	x.must(err)
	d, err := x.boss.Open(ctx, x.drive.ID)
	x.must(err)
	save := func(path string) int64 {
		t.Helper()
		res, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: path}}})
		x.must(err)
		return res.Seq
	}
	before := save("before")

	body := `{"user":"` + me.User.ID + `","previous":"Boss","name":"  Ada  "}`
	status, reply, _ := x.page("PATCH", "/v1/me", body, cookie)
	var got api.User
	want := me.User
	want.Name = "Ada"
	if status != 200 || json.Unmarshal([]byte(reply), &got) != nil || got != want {
		t.Fatalf("rename: %d %s, want %+v", status, reply, want)
	}
	if status, reply, _ := x.page("PATCH", "/v1/me", body, cookie); status != 409 || !strings.Contains(reply, `"stale"`) {
		t.Fatalf("old form: %d %s", status, reply)
	}

	after := save("after")
	for seq, user := range map[int64]api.User{before: me.User, after: want} {
		commit, err := d.CommitAt(ctx, seq)
		x.must(err)
		if commit.Actor.User != user.ID || commit.Actor.Name != user.Name {
			t.Errorf("commit %d: got %+v, want %+v", seq, commit.Actor, user)
		}
	}
	current, err := x.boss.Me(ctx)
	x.must(err)
	if current.User != want || current.Token.ID != me.Token.ID {
		t.Error("the other signed-in device did not keep its identity and see the new name")
	}
}

func TestRenameMeAsViewer(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	viewer, err := x.s.Store.AddUser(ctx, api.User{Name: "Nora"})
	x.must(err)
	x.must(x.boss.SetMember(ctx, x.drive.ID, viewer.ID, api.Viewer))
	device, err := x.s.Store.Issue(ctx, viewer.ID, api.TokenRequest{Kind: api.DeviceToken, Label: "phone"})
	x.must(err)
	profile, ok := client.New(x.as(device.Secret)).(api.Profile)
	if !ok {
		t.Fatal("the Go client does not offer profile changes")
	}
	user, err := profile.RenameMe(ctx, api.NameChange{User: viewer.ID, Previous: viewer.Name, Name: "Nóra"})
	x.must(err)
	viewer.Name = "Nóra"
	if user != viewer {
		t.Fatalf("got %+v, want %+v", user, viewer)
	}
	members, err := x.boss.Members(ctx, x.drive.ID)
	x.must(err)
	for _, member := range members {
		if member.User == viewer && member.Role == api.Viewer {
			return
		}
	}
	t.Fatalf("missing renamed viewer in %+v", members)
}

func TestRenameMeRequiresPersonalDevice(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	me, err := x.boss.Me(ctx)
	x.must(err)
	for _, req := range []api.TokenRequest{
		{Kind: api.AgentToken, Label: "agent"},
		{Kind: api.SandboxToken, Label: "sandbox"},
		{Kind: api.AgentToken, Label: "scoped", Grants: []api.Grant{{Drive: x.drive.ID, Write: true}}},
	} {
		made, err := x.boss.CreateToken(ctx, req)
		x.must(err)
		profile, ok := client.New(x.as(made.Secret)).(api.Profile)
		if !ok {
			t.Fatal("the Go client does not offer profile changes")
		}
		_, err = profile.RenameMe(ctx, api.NameChange{User: me.User.ID, Previous: me.User.Name, Name: "Ada"})
		if api.CodeOf(err) != api.CodeForbidden {
			t.Errorf("%s: want forbidden, got %v", req.Label, err)
		}
	}
	current, err := x.boss.Me(ctx)
	x.must(err)
	if current.User != me.User {
		t.Fatalf("unexpected change from %+v to %+v", me.User, current.User)
	}
}
