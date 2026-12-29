package security

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type browseRolesFile struct {
	ID, Path string
	Actor    api.Actor
}

type browseRolesFolder struct{ ID, Name, Path string }

type browseRolesPage struct {
	ID, Cursor string
	Seq        int64
	Entries    []browseRolesFolder
}

type browseRolesMember struct{ name, secret string }

type browseRolesTeam struct {
	*rig
	members         []browseRolesMember
	agent           string
	owner, editor   api.Drive
	olive, eve, bot api.Actor

	old, todo, top, helper, plan, notes api.Entry
}

func browseRolesSetup(r *rig) *browseRolesTeam {
	eve, eveID := r.person("Eve", api.Editor)
	vic, _ := r.person("Vic", api.Viewer)
	b := &browseRolesTeam{
		rig:     r,
		members: []browseRolesMember{{"owner", r.owner.Secret}, {"editor", eve.Secret}, {"viewer", vic.Secret}},
		owner:   r.open(r.owner.Secret),
		editor:  r.open(eve.Secret),
		olive:   api.Actor{User: r.ownerID, Name: "Olive", Label: "Olive's laptop", Kind: api.DeviceToken},
		eve:     api.Actor{User: eveID, Name: "Eve", Label: "Eve's computer", Kind: api.DeviceToken},
	}
	b.old = r.write(b.owner, "Archive/old.md", "old")
	r.write(b.owner, "Team/Red/Alpha/plan.md", "first plan")
	b.todo = r.write(b.editor, "Team/Blue/todo.md", "todo")
	b.top = r.write(b.owner, "top.md", "top")
	_, err := r.commit(b.owner, api.Op{Kind: api.OpMkdir, Path: "Team/Red/Empty"})
	r.must(err)
	made := r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "Team/Red", Write: true})
	b.agent = made.Secret
	b.bot = api.Actor{User: r.ownerID, Name: "Olive", Label: made.Info.Label, Kind: api.AgentToken}
	b.helper = r.write(r.open(made.Secret), "Team/Red/helper.md", "helper")
	b.plan = r.write(b.editor, "Team/Red/Alpha/plan.md", "second plan")
	b.notes = r.write(b.owner, "Team/Red/Beta/notes.md", "notes")
	return b
}

func (b *browseRolesTeam) get(secret, route string, query url.Values, into any) string {
	status, said := b.send("GET", "/v1/drives/"+b.drive+route+"?"+query.Encode(), secret, "")
	if status != 200 {
		b.must(fmt.Errorf("GET %s %v: %d %.300s", route, query, status, said))
	}
	b.must(json.Unmarshal([]byte(said), into))
	return said
}

func (b *browseRolesTeam) recent(who, secret, folder, id string, want ...browseRolesFile) string {
	var body struct {
		Files []struct {
			browseRolesFile
			Time time.Time
		}
	}
	said := b.get(secret, "/recent", url.Values{"folder": {folder}, "id": {id}}, &body)
	var got []browseRolesFile
	for _, f := range body.Files {
		got = append(got, f.browseRolesFile)
		if f.Time.IsZero() {
			b.failf("%s: recent file %s has no time", who, f.Path)
		}
	}
	if !slices.Equal(got, want) {
		b.failf("%s: recent files in %q:\ngot  %+v\nwant %+v", who, folder, got, want)
	}
	return said
}

func (b *browseRolesTeam) page(secret, folder, id, cursor string, limit int) (browseRolesPage, string) {
	query := url.Values{"folder": {folder}, "id": {id}, "cursor": {cursor}, "limit": {strconv.Itoa(limit)}}
	var page browseRolesPage
	said := b.get(secret, "/folders", query, &page)
	return page, said
}

func (b *browseRolesTeam) folders(who, secret, folder, id, wantID string, names ...string) {
	info, err := b.owner.Info(b.ctx)
	b.must(err)
	page, _ := b.page(secret, folder, id, "", 0)
	if page.ID != wantID || page.Seq != info.Seq || page.Cursor != "" {
		b.failf("%s: page of %q: %+v, want id %q at seq %d and no cursor", who, folder, page, wantID, info.Seq)
	}
	if want := b.choices(folder, names...); !slices.Equal(page.Entries, want) {
		b.failf("%s: folders in %q:\ngot  %+v\nwant %+v", who, folder, page.Entries, want)
	}
}

func (b *browseRolesTeam) choices(folder string, names ...string) (all []browseRolesFolder) {
	for _, name := range names {
		p := name
		if folder != "" {
			p = folder + "/" + name
		}
		all = append(all, browseRolesFolder{b.entry(b.owner, p).ID, name, p})
	}
	return all
}

func (b *browseRolesTeam) rename(e api.Entry, to string) api.Entry {
	result, err := b.commit(b.editor, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
	b.must(err)
	return result.Results[0].Entry
}

var browseRolesChecks = []serverCheck{
	{"MembersBrowseTheSameDrive", func(r *rig) {
		b := browseRolesSetup(r)
		team, red := b.entry(b.owner, "Team").ID, b.entry(b.owner, "Team/Red").ID
		inRed := []browseRolesFile{{b.notes.ID, b.notes.Path, b.olive}, {b.plan.ID, b.plan.Path, b.eve}, {b.helper.ID, b.helper.Path, b.bot}}
		all := append(slices.Clone(inRed), browseRolesFile{b.top.ID, b.top.Path, b.olive},
			browseRolesFile{b.todo.ID, b.todo.Path, b.eve}, browseRolesFile{b.old.ID, b.old.Path, b.olive})
		var first []string
		for _, m := range b.members {
			answers := []string{b.recent(m.name, m.secret, "", "", all...), b.recent(m.name, m.secret, "Team/Red", red, inRed...)}
			b.folders(m.name, m.secret, "", "", api.RootID, "Archive", "Team")
			b.folders(m.name, m.secret, "Team", team, team, "Blue", "Red")
			b.folders(m.name, m.secret, "Team/Red", red, red, "Alpha", "Beta", "Empty")
			cursor := ""
			for i, want := range b.choices("Team/Red", "Alpha", "Beta", "Empty") {
				page, said := b.page(m.secret, "Team/Red", red, cursor, 1)
				if !slices.Equal(page.Entries, []browseRolesFolder{want}) || (page.Cursor == "") != (i == 2) {
					b.failf("%s: page %d of Team/Red: %+v, want %+v", m.name, i+1, page, want)
				}
				answers, cursor = append(answers, said), page.Cursor
			}
			if first == nil {
				first = answers
			} else if !slices.Equal(answers, first) {
				b.failf("the %s and the owner get different answers:\n%q\n%q", m.name, answers, first)
			}
		}
	}},
	{"RenamesShowForEveryRole", func(r *rig) {
		b := browseRolesSetup(r)
		red := b.rename(b.entry(b.owner, "Team/Red"), "Team/Rust")
		summary := b.rename(b.top, "summary.md")
		inRust := []browseRolesFile{{b.notes.ID, "Team/Rust/Beta/notes.md", b.olive}, {b.plan.ID, "Team/Rust/Alpha/plan.md", b.eve},
			{b.helper.ID, "Team/Rust/helper.md", b.bot}}
		all := slices.Concat([]browseRolesFile{{summary.ID, "summary.md", b.eve}}, inRust,
			[]browseRolesFile{{b.todo.ID, b.todo.Path, b.eve}, {b.old.ID, b.old.Path, b.olive}})
		for _, m := range b.members {
			b.recent(m.name, m.secret, "", "", all...)
			b.recent(m.name, m.secret, "Team/Rust", red.ID, inRust...)
			b.folders(m.name, m.secret, "Team", "", red.Parent, "Blue", "Rust")
			b.folders(m.name, m.secret, "Team/Rust", red.ID, red.ID, "Alpha", "Beta", "Empty")
		}
		b.recent("agent", b.agent, "", "", inRust...)
		b.folders("agent", b.agent, "Team", "", "", "Rust")
		b.folders("agent", b.agent, "Team/Rust", red.ID, red.ID, "Alpha", "Beta", "Empty")
	}},
	{"FolderTokenBrowsesItsFolder", func(r *rig) {
		b := browseRolesSetup(r)
		red := b.entry(b.owner, "Team/Red").ID
		inRed := []browseRolesFile{{b.notes.ID, b.notes.Path, b.olive}, {b.plan.ID, b.plan.Path, b.eve}, {b.helper.ID, b.helper.Path, b.bot}}
		b.recent("agent", b.agent, "", "", inRed...)
		b.recent("agent", b.agent, "Team", "", inRed...)
		b.recent("agent", b.agent, "Team/Red", red, inRed...)
		alpha := b.entry(b.owner, "Team/Red/Alpha").ID
		b.recent("agent", b.agent, "Team/Red/Alpha", alpha, inRed[1])

		listed, err := r.open(b.agent).List(r.ctx, api.ListOptions{})
		r.must(err)
		var top []string
		for _, e := range listed.Entries {
			if e.Kind == api.Folder {
				top = append(top, e.Name)
			}
		}
		b.folders("agent", b.agent, "", "", api.RootID, top...)
		b.folders("agent", b.agent, "Team", "", "", "Red")
		b.folders("agent", b.agent, "Team/Red", red, red, "Alpha", "Beta", "Empty")
	}},
}

func TestBrowseRoles(t *testing.T) { attackServer(t, browseRolesChecks) }
