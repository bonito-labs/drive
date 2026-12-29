package security

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/store"
)

// bulk writes n files and returns the ops that would delete them.
func (r *rig) bulk(d api.Drive, n int) []api.Op { return r.bulkIn(d, "bulk", n) }

func (r *rig) bulkIn(d api.Drive, folder string, n int) []api.Op {
	var ops []api.Op
	for i := range n {
		ops = append(ops, put(fmt.Sprintf("%s/f%02d", folder, i), "x", 0))
	}
	result, err := r.commit(d, ops...)
	r.must(err)
	for i, done := range result.Results {
		ops[i] = api.Op{Kind: api.OpDelete, ID: done.Entry.ID, Base: done.Entry.Rev}
	}
	return ops
}

func (r *rig) left(d api.Drive) int {
	page, err := d.List(r.ctx, api.ListOptions{Folder: "bulk"})
	r.must(err)
	return len(page.Entries)
}

// held commits the deletes as an agent and wants them set aside.
func (r *rig) held(agent api.Drive, deletes []api.Op) {
	if _, err := r.commit(agent, deletes...); api.CodeOf(err) != api.CodeHeld {
		r.must(fmt.Errorf("an agent deleting %d files was not held: %v", len(deletes), err))
	}
}

var holdChecks = []serverCheck{
	{"AgentCannotWaiveTheDeleteHold", func(r *rig) {
		owner := r.open(r.owner.Secret)
		agent := r.open(r.token(r.owner.Secret, api.AgentToken).Secret)
		deletes := r.bulk(owner, 30)
		agent.Commit(r.ctx, api.CommitRequest{Key: api.NewKey(), Ops: deletes, Deletes: api.GuardMeant})
		if n := r.left(owner); n != 30 {
			r.failf("an agent deleted %d of 30 files with no approval by sending deletes: %q", 30-n, api.GuardMeant)
		}
	}},
	{"NewTokenDoesNotResetDeleteCount", func(r *rig) {
		owner := r.open(r.owner.Secret)
		agent := r.token(r.owner.Secret, api.AgentToken)
		for part := range slices.Chunk(r.bulk(owner, 30), 5) {
			r.commit(r.open(r.token(agent.Secret, api.AgentToken).Secret), part...)
		}
		if n := r.left(owner); n < 10 {
			r.failf("an agent deleted %d of 30 files with no approval, using a new token every 5", 30-n)
		}
	}},
	{"OnlyAPersonSettlesAHold", func(r *rig) {
		owner := r.open(r.owner.Secret)
		agent := r.open(r.token(r.owner.Secret, api.AgentToken).Secret)
		r.held(agent, r.bulk(owner, 30))
		holds, err := owner.Holds(r.ctx)
		r.must(err)
		id := holds[0].ID
		viewer, _ := r.person("Vera", api.Viewer)
		scoped := r.open(r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "bulk", Write: true}).Secret)
		for who, d := range map[string]api.Drive{
			"the agent itself":  agent,
			"another agent":     r.open(r.token(r.owner.Secret, api.AgentToken).Secret),
			"a scoped agent":    scoped,
			"a sandbox":         r.open(r.token(r.owner.Secret, api.SandboxToken).Secret),
			"a viewer's device": r.open(viewer.Secret),
		} {
			if _, err := d.SettleHold(r.ctx, id, true, ""); api.CodeOf(err) != api.CodeForbidden {
				r.failf("%s approved a held delete: %v", who, err)
			}
		}
		if seen, err := scoped.Holds(r.ctx); err != nil || len(seen) != 0 {
			r.failf("a scoped token sees the hold of another token: %v %v", seen, err)
		}
		if n := r.left(owner); n != 30 {
			r.failf("%d files went before anyone approved", 30-n)
		}
		if _, err := apitest.Settle(r.ctx, owner, id, true); err != nil || r.left(owner) != 0 {
			r.failf("setup: the owner cannot approve: %v", err)
		}
	}},
	{"AgentAddsToAHoldThatAPersonLooksAt", func(r *rig) {
		owner := r.open(r.owner.Secret)
		agent := r.open(r.token(r.owner.Secret, api.AgentToken).Secret)
		ops := r.bulk(owner, 180)
		r.held(agent, ops[:30])
		holds, err := owner.Holds(r.ctx)
		r.must(err)
		at := "/v1/drives/" + r.drive + "/holds/" + holds[0].ID
		look := func() (mark string, files int) {
			_, body := r.send("GET", at, r.owner.Secret, "")
			var shown api.HeldDetail
			r.must(json.Unmarshal([]byte(body), &shown))
			return shown.Mark, shown.Hold.Files
		}
		settle := func(body string) int {
			status, _ := r.send("POST", at, r.owner.Secret, body)
			return status
		}
		mark, files := look()
		r.held(agent, ops[30:170])
		for _, body := range []string{`{"approve":true}`, `{"approve":true,"mark":""}`, `{"approve":true,"mark":"` + mark + `"}`} {
			if status := settle(body); status < 400 || r.left(owner) != 180 {
				r.failf("%s was shown %d files, and %d are left: %d", body, files, r.left(owner), status)
			}
		}
		mark, files = look()
		r.held(agent, ops[170:])
		if status := settle(`{"approve":true,"mark":"` + mark + `"}`); status != 200 || files != 170 || r.left(owner) != 10 {
			r.failf("the second answer does not count: %d, shown %d, %d left", status, files, r.left(owner))
		}
	}},
	{"AgentFillsAFolderThatWaits", func(r *rig) {
		owner := r.open(r.owner.Secret)
		agent := r.open(r.token(r.owner.Secret, api.AgentToken).Secret)
		r.bulk(owner, 30)
		moves := r.bulkIn(owner, "work", 155)
		for i := range moves {
			moves[i].Kind, moves[i].To = api.OpMove, fmt.Sprintf("bulk/moved%d", i)
		}
		commit := func(base string) int {
			status, _ := r.send("POST", "/v1/drives/"+r.drive+"/commits", r.token(r.owner.Secret, api.AgentToken).Secret,
				`{"key":"`+api.NewKey()+`","ops":[{"kind":"delete","path":"bulk","base":`+base+`}]}`)
			return status
		}
		for _, base := range []string{"4611686018427387904", "9223372036854775807", "99"} {
			if status := commit(base); status != 409 {
				r.failf("a delete with the revision %s of the future: %d", base, status)
			}
		}
		if holds, err := owner.Holds(r.ctx); err != nil || len(holds) != 0 {
			r.failf("it waits: %v %v", holds, err)
		}
		info, err := owner.Info(r.ctx)
		r.must(err)
		r.held(agent, []api.Op{{Kind: api.OpDelete, Path: "bulk", Base: info.Seq}})
		holds, err := owner.Holds(r.ctx)
		r.must(err)
		at := "/v1/drives/" + r.drive + "/holds/" + holds[0].ID
		look := func() (shown api.HeldDetail) {
			_, body := r.send("GET", at, r.owner.Secret, "")
			r.must(json.Unmarshal([]byte(body), &shown))
			return shown
		}
		shown := look()
		_, err = r.commit(agent, moves...)
		r.must(err)
		r.write(owner, "bulk/new", "from a member")
		if status, _ := r.send("POST", at, r.owner.Secret, `{"approve":true,"mark":"`+shown.Mark+`"}`); status != 409 || r.left(owner) != 186 {
			r.failf("30 files were shown, and %d of 186 are left: %d", r.left(owner), status)
		}
		shown = look()
		status, _ := r.send("POST", at, r.owner.Secret, `{"approve":true,"mark":"`+shown.Mark+`"}`)
		if status != 200 || len(shown.Goes) != 30 || shown.Would.Kept != 156 || r.left(owner) != 156 {
			r.failf("shown %d that go and %d that stay, and %d are left: %d", len(shown.Goes), shown.Would.Kept, r.left(owner), status)
		}
	}},
	{"HeldCommitDiesWithItsToken", func(r *rig) {
		owner := r.open(r.owner.Secret)
		agent := r.token(r.owner.Secret, api.AgentToken)
		r.held(r.open(agent.Secret), r.bulk(owner, 30))
		r.revoke(r.owner.Secret, agent.Info.ID)
		holds, err := owner.Holds(r.ctx)
		r.must(err)
		for _, h := range holds {
			apitest.Settle(r.ctx, owner, h.ID, true)
		}
		if n := r.left(owner); n != 30 {
			r.failf("approval applied the held delete of a revoked token: %d files gone", 30-n)
		}
	}},
}

func scopeFollowsItsFolder(r *rig) {
	owner := r.open(r.owner.Secret)
	kept := r.write(owner, "shared/a.txt", "a")
	top, err := owner.Stat(r.ctx, "shared")
	r.must(err)
	d := r.open(r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret)
	change := func(op api.Op) {
		if op.ID == top.ID && op.Kind == api.OpMove {
			now, err := owner.StatID(r.ctx, top.ID)
			r.must(err)
			op.Base = now.Rev
		}
		_, err := r.commit(owner, op)
		r.must(err)
	}
	reads := func(when, p string) {
		if _, err := d.Stat(r.ctx, p); err != nil {
			r.failf("%s the token cannot reach its own folder at %s: %v", when, p, err)
		}
	}
	hidden := func(when string, e api.Entry) {
		if _, err := d.Stat(r.ctx, e.Path); err == nil {
			r.failf("%s the token reads %s by path", when, e.Path)
		}
		if _, err := d.StatID(r.ctx, e.ID); err == nil {
			r.failf("%s the token reads %s by id", when, e.Path)
		}
		if _, err := apitest.ReadAll(r.ctx, d, e.ID, 0); err == nil {
			r.failf("%s the token reads the content of %s", when, e.Path)
		}
	}

	change(api.Op{Kind: api.OpMove, ID: top.ID, To: "renamed"})
	reads("after a rename", "renamed/a.txt")
	hidden("in a new folder at the old name", r.write(owner, "shared/new-secret.txt", "secret"))
	change(api.Op{Kind: api.OpMove, ID: top.ID, To: "deep/er/renamed"})
	reads("after a move", "deep/er/renamed/a.txt")
	hidden("after a move", r.write(owner, "deep/er/beside.txt", "secret"))

	now, err := owner.StatID(r.ctx, top.ID)
	r.must(err)
	change(api.Op{Kind: api.OpDelete, ID: top.ID, Base: r.seq(owner)})
	gone := func(when string) {
		_, info := d.Info(r.ctx)
		_, list := d.List(r.ctx, api.ListOptions{Recursive: true})
		_, trash := d.List(r.ctx, api.ListOptions{Deleted: true})
		_, history := d.History(r.ctx, api.HistoryOptions{})
		_, write := r.commit(d, put("deep/er/renamed/x", "x", 0))
		_, read := apitest.ReadAll(r.ctx, d, kept.ID, 0)
		for what, err := range map[string]error{"Info": info, "List": list, "trash": trash, "History": history, "a write": write, "a read": read} {
			if err == nil {
				r.failf("%s %s works", when, what)
			}
		}
	}
	gone("with the folder deleted,")
	file := r.write(owner, "deep/er/renamed", "a file where the folder was")
	gone("with a file in place of the folder,")
	change(api.Op{Kind: api.OpDelete, ID: file.ID, Base: file.Rev})

	trashed, err := owner.List(r.ctx, api.ListOptions{Deleted: true})
	r.must(err)
	i := slices.IndexFunc(trashed.Entries, func(e api.Entry) bool { return e.ID == now.ID })
	if i < 0 {
		r.must(fmt.Errorf("the deleted folder is not listed"))
	}
	change(api.Op{Kind: api.OpRestore, ID: top.ID, Base: trashed.Entries[i].Rev})
	if _, err := d.Info(r.ctx); err != nil {
		r.failf("a restored folder is not the token's folder again: %v", err)
	}
}

func (r *rig) seq(d api.Drive) int64 {
	info, err := d.Info(r.ctx)
	r.must(err)
	return info.Seq
}

// stream follows the events of the drive; the channel closes when the server ends it.
func (r *rig) stream(token string) (<-chan struct{}, int) {
	ctx, cancel := context.WithCancel(r.ctx)
	r.t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", r.web.URL+"/v1/drives/"+r.drive+"/events", nil)
	r.must(err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	r.must(err)
	ended := make(chan struct{})
	go func() {
		defer res.Body.Close()
		io.Copy(io.Discard, res.Body)
		close(ended)
	}()
	return ended, res.StatusCode
}

// code is the one-use code of an invite or link. A server without the sign-in
// routes hands the bare code out as the URL.
func code(link string) string {
	_, fragment, ok := strings.Cut(link, "#")
	if !ok {
		return link
	}
	code, _, _ := strings.Cut(fragment, ".")
	return code
}

func memberLosesAccess(r *rig) {
	owner := r.account(r.owner.Secret)
	mine := r.write(r.open(r.owner.Secret), "shared/a.txt", "a")
	m, id := r.person("Mallory", api.Owner)
	tokens := map[string]string{
		"device":  m.Secret,
		"agent":   r.token(m.Secret, api.AgentToken).Secret,
		"scoped":  r.token(m.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret,
		"sandbox": r.token(m.Secret, api.SandboxToken).Secret,
	}
	invite, err := r.account(m.Secret).CreateInvite(r.ctx, r.drive, api.Owner, time.Hour)
	r.must(err)
	open := map[string]api.Drive{}
	for kind, secret := range tokens {
		open[kind] = r.open(secret)
	}
	ended, status := r.stream(tokens["agent"])
	if status != 200 {
		r.must(fmt.Errorf("no stream: %d", status))
	}

	r.must(owner.SetMember(r.ctx, r.drive, id, api.Viewer))
	for kind, d := range open {
		if _, err := r.commit(d, put("shared/"+kind, "x", 0)); api.CodeOf(err) != api.CodeForbidden {
			r.failf("a viewer's old %s token can commit: %v", kind, err)
		}
		if err := d.PutBlock(r.ctx, api.HashBlock([]byte(kind)), []byte(kind)); api.CodeOf(err) != api.CodeForbidden {
			r.failf("a viewer's old %s token can upload: %v", kind, err)
		}
	}
	if r.signsIn() {
		if status, _ := r.send("POST", "/v1/join", "", `{"code":"`+code(invite.URL)+`","name":"friend"}`); status == 200 {
			r.failf("an invite made before its owner was lowered still works")
		}
	}

	r.must(owner.RemoveMember(r.ctx, r.drive, id))
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		r.failf("the event stream of a removed member stays open")
	}
	for kind, d := range open {
		_, stat := d.StatID(r.ctx, mine.ID)
		_, read := apitest.ReadAll(r.ctx, d, mine.ID, 0)
		_, changes := d.Changes(r.ctx, 0, 0)
		_, reopen := r.account(tokens[kind]).Open(r.ctx, r.drive)
		for what, err := range map[string]error{"stat": stat, "read": read, "changes": changes, "open": reopen} {
			if api.CodeOf(err) != api.CodeNotFound {
				r.failf("a removed member's %s token: %s gives %v", kind, what, err)
			}
		}
	}
	if status, _ := r.send("GET", "/v1/drives/"+r.drive+"/events", tokens["device"], ""); status != 404 {
		r.failf("a removed member can open a new stream: %d", status)
	}
}

func noStrongerTokens(r *rig) {
	owner := r.open(r.owner.Secret)
	r.write(owner, "shared/sub/a", "a")
	r.write(owner, "private/a", "a")
	short := func(kind api.TokenKind, grants ...api.Grant) api.NewToken {
		made, err := r.account(r.owner.Secret).CreateToken(r.ctx, api.TokenRequest{Label: "parent", Kind: kind, TTL: time.Hour, Grants: grants})
		r.must(err)
		return made
	}
	readOnly := api.Grant{Drive: r.drive, Folder: "shared"}
	for name, parent := range map[string]api.NewToken{
		"an agent": short(api.AgentToken), "a sandbox": short(api.SandboxToken),
		"a scoped agent": short(api.AgentToken, readOnly), "a scoped sandbox": short(api.SandboxToken, readOnly),
	} {
		a := r.account(parent.Secret)
		scoped := len(parent.Info.Grants) > 0
		asks := map[string]api.TokenRequest{
			"a device token": {Kind: api.DeviceToken},
			"a longer life":  {Kind: parent.Info.Kind, TTL: 100 * time.Hour},
			"a lasting one":  {Kind: api.AgentToken},
			"no grants":      {Kind: api.SandboxToken},
		}
		if scoped {
			asks["write access"] = api.TokenRequest{Kind: api.SandboxToken, Grants: []api.Grant{{Drive: r.drive, Folder: "shared", Write: true}}}
			asks["another folder"] = api.TokenRequest{Kind: api.SandboxToken, Grants: []api.Grant{{Drive: r.drive, Folder: "private"}}}
			asks["the whole drive"] = api.TokenRequest{Kind: api.SandboxToken, Grants: []api.Grant{{Drive: r.drive}}}
		}
		for what, req := range asks {
			req.Label = "child"
			made, err := a.CreateToken(r.ctx, req)
			if err != nil {
				continue
			}
			info := made.Info
			switch {
			case info.Kind == api.DeviceToken:
				r.failf("%s made a device token", name)
			case info.Expires == nil || info.Expires.After(*parent.Info.Expires):
				r.failf("%s asking for %s got a token that outlives it", name, what)
			case scoped && (len(info.Grants) != 1 || info.Grants[0].Write || info.Grants[0].Folder != "shared"):
				r.failf("%s asking for %s got %+v", name, what, info.Grants)
			}
		}
		_, invite := a.CreateInvite(r.ctx, r.drive, api.Owner, time.Hour)
		role := a.SetMember(r.ctx, r.drive, r.ownerID, api.Viewer)
		_, revoke := a.RevokeToken(r.ctx, r.owner.Info.ID)
		link, _ := r.send("POST", "/v1/session/links", parent.Secret, "{}")
		if invite == nil || role == nil || revoke == nil || link == 200 {
			r.failf("%s can do what only a person may: invite %v, role %v, revoke %v, sign-in link %d", name, invite, role, revoke, link)
		}
		if scoped {
			if _, err := a.CreateDrive(r.ctx, name); err == nil {
				r.failf("%s made a drive", name)
			}
		}
	}
}

func (r *rig) revoke(by, id string) api.Ended {
	ended, err := r.account(by).RevokeToken(r.ctx, id)
	r.must(err)
	return ended
}

var accessChecks = []serverCheck{
	{"ScopeFollowsItsFolder", scopeFollowsItsFolder},
	{"RemovedOrLoweredMemberLosesAccess", memberLosesAccess},
	{"RemovedPersonCannotUseTheServer", func(r *rig) {
		m, id := r.person("Mallory", api.Editor)
		r.must(r.account(r.owner.Secret).RemoveMember(r.ctx, r.drive, id))
		if d, err := r.account(m.Secret).CreateDrive(r.ctx, "squat"); err == nil {
			r.failf("after being removed from every drive, their token made drive %s", d.ID)
		}
	}},
	{"TokensCannotMakeStrongerOnes", noStrongerTokens},
	{"RevokingADeviceEndsWhatItMade", func(r *rig) {
		lost, _ := r.person("Dana", api.Editor)
		made := map[string]api.NewToken{"device": r.token(lost.Secret, api.DeviceToken), "agent": r.token(lost.Secret, api.AgentToken)}
		other := r.token(lost.Secret, api.DeviceToken)
		r.revoke(other.Secret, lost.Info.ID)
		for kind, token := range made {
			if _, err := r.account(token.Secret).Me(r.ctx); err == nil {
				r.failf("the %s token a revoked device made still works", kind)
			}
		}
	}},
	{"RevokingADeviceEndsItsInvitations", func(r *rig) {
		stolen := r.token(r.owner.Secret, api.DeviceToken)
		of := func(secret string) string {
			invite, err := r.account(secret).CreateInvite(r.ctx, r.drive, api.Owner, 30*24*time.Hour)
			r.must(err)
			_, code, _ := strings.Cut(invite.URL, "#")
			return code
		}
		planted, kept := of(stolen.Secret), of(r.owner.Secret)
		start, err := r.srv.Store.StartDevice(r.ctx, "thief", "192.0.2.1")
		r.must(err)
		by, err := r.srv.Store.Account(stolen.Secret, "")
		r.must(err)
		r.must(by.DecideDevice(r.ctx, start.UserCode, true))
		if ended := r.revoke(r.owner.Secret, stolen.Info.ID); ended != (api.Ended{Invites: 1, SignIns: 1}) {
			r.failf("the owner is told %+v", ended)
		}
		if _, _, err := r.srv.Store.Join(r.ctx, planted, nil, "Mallory", "laptop"); err == nil {
			r.failf("an invitation that a revoked device made still lets an owner in")
		}
		if _, err := r.srv.Store.PollDevice(r.ctx, start.DeviceCode); err == nil {
			r.failf("a computer that a revoked device approved still gets in")
		}
		_, _, err = r.srv.Store.Join(r.ctx, kept, nil, "Grace", "laptop")
		r.must(err)
	}},
	{"OtherDrivesAreNotThere", otherDrives},
	{"IDsAreNotGuessable", func(r *rig) {
		owner := r.account(r.owner.Secret)
		d := r.open(r.owner.Secret)
		var ids []string
		for i := range 10 {
			info, err := owner.CreateDrive(r.ctx, fmt.Sprintf("g%d", i))
			r.must(err)
			invite, err := owner.CreateInvite(r.ctx, r.drive, api.Viewer, time.Hour)
			r.must(err)
			ids = append(ids, info.ID, invite.ID, r.token(r.owner.Secret, api.AgentToken).Info.ID, r.write(d, fmt.Sprintf("f%d", i), "x").ID)
		}
		starts := map[string]bool{}
		for _, id := range ids {
			_, random, _ := strings.Cut(id, "_")
			if len(random) < 16 || starts[random[:6]] {
				r.failf("id %s is short or starts like another one", id)
				continue
			}
			starts[random[:6]] = true
		}
	}},
}

func otherDrives(r *rig) {
	owner := r.account(r.owner.Secret)
	info, err := owner.CreateDrive(r.ctx, "payroll")
	r.must(err)
	other := r.openIn(r.owner.Secret, info.ID)
	secretText := canary + strings.Repeat(" salaries", 10)
	entry := r.write(other, "secret.txt", secretText)
	invite, err := owner.CreateInvite(r.ctx, info.ID, api.Viewer, time.Hour)
	r.must(err)
	r.held(r.openIn(r.token(r.owner.Secret, api.AgentToken).Secret, info.ID), r.bulk(other, 30))
	holds, err := other.Holds(r.ctx)
	r.must(err)
	m, id := r.person("Mallory", api.Owner)
	scoped := r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Write: true}).Secret
	hash := api.HashBlock([]byte(secretText))

	routes := [][3]string{
		{"GET", "", ""}, {"PATCH", "", `{"name":"mine"}`}, {"DELETE", "", ""}, {"GET", "/members", ""},
		{"PUT", "/members/" + id, `{"role":"owner"}`}, {"DELETE", "/members/" + r.ownerID, ""},
		{"GET", "/invites", ""}, {"POST", "/invites", `{"role":"owner"}`}, {"DELETE", "/invites/" + invite.ID, ""},
		{"GET", "/entries", ""}, {"GET", "/stat?path=secret.txt", ""}, {"GET", "/manifest?id=" + entry.ID, ""},
		{"GET", "/blocks/" + hash, ""}, {"PUT", "/blocks/" + api.HashBlock([]byte("x")), "x"},
		{"POST", "/blocks/missing", `{"hashes":[]}`}, {"POST", "/commits", `{"key":"k","ops":[{"kind":"mkdir","path":"x"}]}`},
		{"GET", "/commits/1", ""}, {"GET", "/changes", ""}, {"GET", "/holds", ""},
		{"POST", "/holds/" + holds[0].ID, `{"approve":true}`}, {"GET", "/events", ""}, {"GET", "/history", ""},
		{"POST", "/grep", `{"pattern":"."}`}, {"GET", "/files/secret.txt", ""}, {"PUT", "/files/new.txt", "x"},
		{"GET", "/live", ""}, {"GET", "/latest?folder=bulk", ""}, {"GET", "/inputs?id=" + entry.ID, ""},
		{"GET", "/holds/" + holds[0].ID, ""}, {"GET", "/rules", ""}, {"PUT", "/rules", `{"rev":0,"rules":[]}`},
		{"POST", "/search", `{"query":"salaries"}`}, {"POST", "/undo", `{"commits":[1]}`}, {"GET", "/links", ""},
		{"POST", "/links", `{"path":"secret.txt"}`}, {"GET", "/drafts", ""}, {"POST", "/drafts", `{"name":"mine"}`},
		{"GET", "/review", ""}, {"POST", "/update", ""}, {"POST", "/accept", "{}"}, {"POST", "/drop", ""}, {"POST", "/reopen", ""},
	}
	for who, token := range map[string]string{"a member of another drive": m.Secret, "a scoped token": scoped} {
		for _, route := range routes {
			status, body := r.send(route[0], "/v1/drives/"+info.ID+route[1], token, route[2])
			absent, none := r.send(route[0], "/v1/drives/drv_nothere"+route[1], token, route[2])
			byName, _ := r.send(route[0], "/v1/drives/payroll"+route[1], token, route[2])
			if status < 400 || byName < 400 || status != absent || body != none {
				r.failf("%s: %s %s on a drive not theirs: %d %.80s (absent %d, by name %d)", who, route[0], route[1], status, body, absent, byName)
			}
		}
	}

	// The same ids and hashes, aimed through a drive the caller does have.
	through := "/v1/drives/" + r.drive
	for _, path := range []string{"/stat?id=" + entry.ID, "/manifest?id=" + entry.ID, "/blocks/" + hash} {
		if status, body := r.send("GET", through+path, m.Secret, ""); status != 404 {
			r.failf("GET %s through their own drive: %d %.80s", path, status, body)
		}
	}
	for _, path := range []string{"/history?id=" + entry.ID, "/entries?recursive=true", "/changes", "/history"} {
		if _, body := r.send("GET", through+path, m.Secret, ""); strings.Contains(body, "secret.txt") {
			r.failf("GET %s through their own drive shows the other one: %.120s", path, body)
		}
	}
	borrow := api.Op{Kind: api.OpPut, Path: "stolen", Content: &api.Content{Size: int64(len(secretText)), Blocks: []string{hash}}}
	if _, err := r.commit(r.open(m.Secret), borrow); api.CodeOf(err) != api.CodeMissing {
		r.failf("a commit can take a block of another drive by hash: %v", err)
	}
	if status, _ := r.send("POST", through+"/holds/"+holds[0].ID, m.Secret, `{"approve":true}`); status != 404 {
		r.failf("a hold of another drive can be settled through their own: %d", status)
	}
	if status, _ := r.send("DELETE", through+"/invites/"+invite.ID, m.Secret, ""); status != 404 {
		r.failf("an invite of another drive can be revoked through their own: %d", status)
	}
}

func (r *rig) signsIn() bool {
	status, body := r.send("POST", "/v1/join", "", `{"code":"x"}`)
	return status != 404 || !strings.Contains(body, "no such address")
}

func (r *rig) needsSignIn() {
	if !r.signsIn() {
		panic(skipCheck{"this server has no sign-in routes"})
	}
}

const racers = 8

// race sends one request racers times at once and counts those answered with
// 200. Sign-in routes allow an address 30 in a burst, which all races share.
func (r *rig) race(path, body string) int {
	var won atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range racers {
		wg.Go(func() {
			<-start
			res, err := http.Post(r.web.URL+path, "application/json", strings.NewReader(body))
			if err != nil {
				return
			}
			res.Body.Close()
			if res.StatusCode == 200 {
				won.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	return int(won.Load())
}

// ask wants a 200 and decodes its body.
func (r *rig) ask(path, token, body string, into any) {
	status, reply := r.send("POST", path, token, body)
	if status != 200 {
		r.must(fmt.Errorf("%s: %d %s", path, status, reply))
	}
	r.must(json.Unmarshal([]byte(reply), into))
}

var signInChecks = []serverCheck{
	{"CodesWorkOnce", func(r *rig) {
		r.needsSignIn()
		invite, err := r.account(r.owner.Secret).CreateInvite(r.ctx, r.drive, api.Editor, time.Hour)
		r.must(err)
		if n := r.race("/v1/join", `{"code":"`+code(invite.URL)+`","name":"twin"}`); n != 1 {
			r.failf("an invite raced by several requests was used %d times", n)
		}
		var start api.DeviceStart
		r.ask("/v1/device", "", `{"label":"new laptop"}`, &start)
		if status, _ := r.send("POST", "/v1/device/"+start.UserCode, r.owner.Secret, `{"approve":true}`); status != 204 {
			r.must(fmt.Errorf("cannot approve: %d", status))
		}
		if n := r.race("/v1/device/token", `{"device_code":"`+start.DeviceCode+`"}`); n != 1 {
			r.failf("an approved device code gave %d tokens", n)
		}
		var link api.SignInLink
		r.ask("/v1/session/links", r.owner.Secret, "{}", &link)
		if n := r.race("/v1/session", `{"code":"`+code(link.URL)+`","label":"x"}`); n != 1 {
			r.failf("a sign-in link gave %d tokens", n)
		}
	}},
	{"AgentCannotApproveADevice", func(r *rig) {
		r.needsSignIn()
		var start api.DeviceStart
		r.ask("/v1/device", "", `{"label":"new laptop"}`, &start)
		for _, kind := range []api.TokenKind{api.AgentToken, api.SandboxToken} {
			secret := r.token(r.owner.Secret, kind).Secret
			see, _ := r.send("GET", "/v1/device/"+start.UserCode, secret, "")
			decide, _ := r.send("POST", "/v1/device/"+start.UserCode, secret, `{"approve":true}`)
			if see != 403 || decide != 403 {
				r.failf("an %s token handles a device sign-in: %d %d", kind, see, decide)
			}
		}
		if status, _ := r.send("POST", "/v1/device/token", "", `{"device_code":"`+start.DeviceCode+`"}`); status == 200 {
			r.failf("an unapproved device got a token")
		}
	}},
	{"SignInIsRateLimited", func(r *rig) {
		r.needsSignIn()
		for range 60 {
			if status, _ := r.send("POST", "/v1/join/preview", "", `{"code":"guess"}`); status == 429 {
				return
			}
		}
		r.failf("60 guesses at an invite code in a row were all looked up")
	}},
	{"NewTokenDoesNotResetGuessLimit", func(r *rig) {
		r.needsSignIn()
		var status int
		for range 11 {
			status, _ = r.send("GET", "/v1/device/BBBB-BBBB", r.owner.Secret, "")
		}
		if status != 429 {
			r.failf("setup: an eleventh wrong user code gives %d", status)
			return
		}
		again := r.token(r.owner.Secret, api.DeviceToken).Secret
		if status, _ := r.send("GET", "/v1/device/BBBB-BBBB", again, ""); status != 429 {
			r.failf("the same person guesses on with a new token: %d", status)
		}
	}},
}

// secrets makes one of every secret the server gives out.
func (r *rig) secrets() []string {
	all := []string{r.owner.Secret, r.token(r.owner.Secret, api.AgentToken).Secret}
	invite, err := r.account(r.owner.Secret).CreateInvite(r.ctx, r.drive, api.Viewer, time.Hour)
	r.must(err)
	all = append(all, code(invite.URL))
	if !r.signsIn() {
		return all
	}
	var start api.DeviceStart
	r.ask("/v1/device", "", `{"label":"x"}`, &start)
	var link api.SignInLink
	r.ask("/v1/session/links", r.owner.Secret, "{}", &link)
	req, err := http.NewRequestWithContext(r.ctx, "POST", r.web.URL+"/v1/session", strings.NewReader(`{"token":"`+r.owner.Secret+`"}`))
	r.must(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", r.web.URL)
	req.Header.Set("Bonito-Console", "1")
	res, err := http.DefaultClient.Do(req)
	r.must(err)
	res.Body.Close()
	if len(res.Cookies()) != 1 {
		r.must(fmt.Errorf("no session cookie: %d", res.StatusCode))
	}
	return append(all, start.DeviceCode, code(link.URL), res.Cookies()[0].Value)
}

// readable walks a data folder and reports files that another user of the
// computer can open: every folder on the way down has to let them.
func readable(root string) (open []string, err error) {
	err = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return nil // removed while walking
		}
		switch mode := info.Mode().Perm(); {
		case e.IsDir() && mode&0o011 == 0:
			return fs.SkipDir
		case !e.IsDir() && mode&0o044 != 0:
			open = append(open, fmt.Sprintf("%s %v", filepath.Base(p), mode))
		}
		return nil
	})
	return
}

func unixOnly() {
	if runtime.GOOS == "windows" {
		panic(skipCheck{"no Unix permissions"})
	}
}

var dataChecks = []serverCheck{
	{"SecretsAreNotStoredInClear", func(r *rig) {
		secrets := r.secrets()
		r.must(r.srv.Close())
		r.must(filepath.WalkDir(r.dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			for i, secret := range secrets {
				if bytes.Contains(data, []byte(cmp.Or(secret, "an empty secret"))) {
					r.failf("secret %d is readable in %s", i, filepath.Base(p))
				}
			}
			return err
		}))
	}},
	{"DataFolderIsPrivate", func(r *rig) {
		unixOnly()
		// A folder the server makes itself, as on a first run of serve.
		made := newRig(r.t, filepath.Join(r.t.TempDir(), "made"))
		made.write(made.open(made.owner.Secret), "a", strings.Repeat("secret", 1<<12))
		r.must(os.Chmod(filepath.Dir(made.dir), 0o755))
		open, err := readable(filepath.Dir(made.dir))
		r.must(err)
		if len(open) > 0 {
			r.failf("others can read %v", open)
		}
	}},
	{"PremadeDataFolderStaysPrivate", func(r *rig) {
		unixOnly()
		// As after mkdir by hand, or a mounted volume.
		dir := filepath.Join(r.t.TempDir(), "premade")
		r.must(os.Mkdir(dir, 0o755))
		r.must(os.Chmod(dir, 0o755))
		made := newRig(r.t, dir)
		made.write(made.open(made.owner.Secret), "a", "a")
		open, err := readable(dir)
		r.must(err)
		if len(open) > 0 {
			r.failf("in a data folder that was 0755 others can read %v", open)
		}
	}},
	{"UncommittedBlocksExpire", func(r *rig) {
		made := r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Write: true})
		d := r.open(made.Secret)
		random := rand.NewChaCha8([32]byte{1})
		block := make([]byte, 1<<20)
		for range 4 {
			random.Read(block)
			r.must(d.PutBlock(r.ctx, api.HashBlock(block), block))
		}
		r.revoke(r.owner.Secret, made.Info.ID)
		r.must(r.srv.Close())
		// The server does this a minute after it starts, and every day.
		s, err := store.Open(r.dir, store.Options{})
		r.must(err)
		_, err = s.Clean(r.ctx)
		r.must(errors.Join(err, s.Close()))
		r.start()
		var kept int64
		r.must(filepath.WalkDir(filepath.Join(r.dir, "blocks"), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			info, err := e.Info()
			if err == nil {
				kept += info.Size()
			}
			return err
		}))
		if kept > 0 {
			r.failf("%d MiB that a revoked token uploaded and never committed is still stored after a clean-up", kept>>20)
		}
	}},
	{"StreamsPerTokenAreCapped", func(r *rig) {
		secret := r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive}).Secret
		for i := range 200 {
			if _, status := r.stream(secret); status != 200 {
				if i < 8 {
					r.failf("setup: stream %d gets %d", i, status)
				}
				return
			}
		}
		r.failf("one read-only token holds 200 event streams at once")
	}},
	{"StoredTextHasNoEscapes", func(r *rig) {
		d := r.open(r.owner.Secret)
		result, err := d.Commit(r.ctx, api.CommitRequest{
			Key: api.NewKey(), Message: "\x1b]0;owned\a\x1b[2J", Session: "s\n\x1b[31m", Ops: []api.Op{put("a", "a", 0)},
		})
		if err != nil {
			return
		}
		c, err := d.CommitAt(r.ctx, result.Seq)
		r.must(err)
		if strings.ContainsRune(c.Message, '\x1b') || strings.ContainsFunc(c.Actor.Session, unicode.IsControl) {
			r.failf("stored as sent: message %q, session %q", c.Message, c.Actor.Session)
		}
	}},
	{"NamesRefuseControlCharacters", func(r *rig) {
		owner := r.account(r.owner.Secret)
		d := r.open(r.owner.Secret)
		for _, bad := range []string{"a\nb", "a\x1b[2J", "a\rb", "a\u009bm"} {
			if _, err := r.commit(d, put(bad, "x", 0)); err == nil {
				r.failf("a file may be called %q", bad)
			}
			if _, err := owner.CreateDrive(r.ctx, bad); err == nil {
				r.failf("a drive may be called %q", bad)
			}
			if _, err := owner.CreateToken(r.ctx, api.TokenRequest{Label: bad, Kind: api.AgentToken}); err == nil {
				r.failf("a token may be called %q", bad)
			}
		}
	}},
}

func TestServerHolds(t *testing.T)  { attackServer(t, holdChecks) }
func TestServerAccess(t *testing.T) { attackServer(t, accessChecks) }
func TestServerSignIn(t *testing.T) { attackServer(t, signInChecks) }
func TestServerData(t *testing.T)   { attackServer(t, dataChecks) }
