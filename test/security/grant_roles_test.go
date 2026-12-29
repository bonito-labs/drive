package security

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func grantRolesFolder(r *rig, d api.Drive, p string) api.Entry {
	done, err := r.commit(d, mkdir(p))
	r.must(err)
	return done.Results[0].Entry
}

func grantRolesMove(r *rig, d api.Drive, e api.Entry, to string) api.Entry {
	done, err := r.commit(d, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
	r.must(err)
	return done.Results[0].Entry
}

func grantRolesPick(r *rig, by, path, id string, write bool) (api.NewToken, error) {
	return r.account(by).CreateToken(r.ctx, api.TokenRequest{
		Label:  "folder agent",
		Kind:   api.AgentToken,
		Grants: []api.Grant{{Drive: r.drive, Folder: path, FolderID: id, Write: write}},
	})
}

// grantRolesShown leaves out FolderID, which api.Grant documents for creation only.
func grantRolesShown(r *rig, what string, info api.TokenInfo, folder string, write bool) {
	if info.Kind != api.AgentToken || info.Label != "folder agent" || len(info.Grants) != 1 {
		r.failf("%s: got %+v, want one grant of the agent", what, info)
		return
	}
	if g := info.Grants[0]; g.Drive != r.drive || g.Folder != folder || g.Write != write {
		r.failf("%s: got %+v, want folder %s of %s with write %v", what, g, folder, r.drive, write)
	}
}

func grantRolesListed(r *rig, by, id, folder string, write bool) {
	all, err := r.account(by).Tokens(r.ctx)
	r.must(err)
	for _, info := range all {
		if info.ID == id {
			grantRolesShown(r, "listed token", info, folder, write)
			return
		}
	}
	r.failf("token %s is not listed", id)
}

func grantRolesReach(r *rig, d api.Drive, folder string, write bool) {
	info, err := d.Info(r.ctx)
	if err != nil {
		r.failf("info of the drive: %v", err)
		return
	}
	if info.Prefix != folder || info.Write != write {
		r.failf("the token covers %q with write %v, want %q with write %v", info.Prefix, info.Write, folder, write)
	}
}

func grantRolesReads(r *rig, d api.Drive, p, want string) {
	e, err := d.Stat(r.ctx, p)
	if err != nil {
		r.failf("stat %s: %v", p, err)
		return
	}
	if data, err := apitest.ReadAll(r.ctx, d, e.ID, 0); err != nil || string(data) != want {
		r.failf("read %s: got %q %v, want %q", p, data, err, want)
	}
}

func grantRolesWrites(r *rig, d api.Drive, p string, allowed bool) {
	_, err := r.commit(d, put(p, "from the agent", 0))
	if !allowed {
		if api.CodeOf(err) != api.CodeForbidden {
			r.failf("write %s with a read-only token: got %v, want forbidden", p, err)
		}
		return
	}
	if err != nil {
		r.failf("write %s: %v", p, err)
		return
	}
	grantRolesReads(r, d, p, "from the agent")
}

func grantRolesWorks(r *rig, by string) {
	mine := r.open(by)
	for folder, write := range map[string]bool{"Invoices": true, "Reports": false} {
		chosen := grantRolesFolder(r, mine, folder)
		r.write(mine, folder+"/a.txt", "a")
		made, err := grantRolesPick(r, by, chosen.Path, chosen.ID, write)
		r.must(err)
		grantRolesShown(r, "created token", made.Info, folder, write)
		grantRolesListed(r, by, made.Info.ID, folder, write)

		agent := r.open(made.Secret)
		grantRolesReach(r, agent, folder, write)
		grantRolesReads(r, agent, folder+"/a.txt", "a")
		grantRolesWrites(r, agent, folder+"/b.txt", write)
	}
}

func grantRolesFollows(r *rig, by string) {
	mine := r.open(by)
	chosen := grantRolesFolder(r, mine, "Invoices")
	r.write(mine, "Invoices/a.txt", "a")
	made, err := grantRolesPick(r, by, chosen.Path, chosen.ID, true)
	r.must(err)
	agent := r.open(made.Secret)

	grantRolesMove(r, mine, chosen, "Paid")
	grantRolesReach(r, agent, "Paid", true)
	grantRolesReads(r, agent, "Paid/a.txt", "a")
	grantRolesWrites(r, agent, "Paid/b.txt", true)
	if e, err := agent.StatID(r.ctx, chosen.ID); err != nil || e.Path != "Paid" {
		r.failf("the granted folder: got %+v %v, want it at Paid", e, err)
	}
	grantRolesListed(r, by, made.Info.ID, "Invoices", true)
}

func grantRolesChanged(r *rig, by string) {
	mine := r.open(by)
	chosen := grantRolesFolder(r, mine, "Invoices")
	moved := grantRolesMove(r, mine, chosen, "Paid")
	if _, err := grantRolesPick(r, by, chosen.Path, chosen.ID, false); api.CodeOf(err) != api.CodeNotFound {
		r.failf("picking a folder renamed since: got %v, want not found", err)
	}
	replacement := grantRolesFolder(r, mine, "Invoices")
	if _, err := grantRolesPick(r, by, chosen.Path, chosen.ID, false); api.CodeOf(err) != api.CodeStale {
		r.failf("picking a folder replaced since: got %v, want stale", err)
	}
	for _, again := range []api.Entry{moved, replacement} {
		made, err := grantRolesPick(r, by, again.Path, again.ID, false)
		if err != nil {
			r.failf("picking %s again: %v", again.Path, err)
			continue
		}
		grantRolesShown(r, "token after choosing again", made.Info, again.Path, false)
	}
}

func grantRolesAs(role api.Role, run func(r *rig, by string)) func(*rig) {
	return func(r *rig) {
		by := r.owner.Secret
		if role != api.Owner {
			person, _ := r.person("Eddie", role)
			by = person.Secret
		}
		run(r, by)
	}
}

var grantRolesChecks = []serverCheck{
	{"OwnerGrantsAPickedFolder", grantRolesAs(api.Owner, grantRolesWorks)},
	{"EditorGrantsAPickedFolder", grantRolesAs(api.Editor, grantRolesWorks)},
	{"OwnerGrantFollowsARename", grantRolesAs(api.Owner, grantRolesFollows)},
	{"EditorGrantFollowsARename", grantRolesAs(api.Editor, grantRolesFollows)},
	{"OwnerPicksAChangedFolder", grantRolesAs(api.Owner, grantRolesChanged)},
	{"EditorPicksAChangedFolder", grantRolesAs(api.Editor, grantRolesChanged)},
	{"ViewerGrantsReadingOnly", func(r *rig) {
		owner := r.open(r.owner.Secret)
		chosen := grantRolesFolder(r, owner, "Invoices")
		r.write(owner, "Invoices/a.txt", "a")
		viewer, _ := r.person("Vera", api.Viewer)

		if _, err := grantRolesPick(r, viewer.Secret, chosen.Path, chosen.ID, true); api.CodeOf(err) != api.CodeForbidden {
			r.failf("a viewer grants writing: got %v, want forbidden", err)
		}
		made, err := grantRolesPick(r, viewer.Secret, chosen.Path, chosen.ID, false)
		r.must(err)
		grantRolesShown(r, "created token", made.Info, "Invoices", false)
		grantRolesListed(r, viewer.Secret, made.Info.ID, "Invoices", false)
		agent := r.open(made.Secret)
		grantRolesReach(r, agent, "Invoices", false)
		grantRolesReads(r, agent, "Invoices/a.txt", "a")
		grantRolesWrites(r, agent, "Invoices/b.txt", false)
	}},
}

func TestGrantRoles(t *testing.T) { attackServer(t, grantRolesChecks) }
