package security

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/store"
)

func (r *rig) drafts(secret string) api.Drafts { return r.account(secret).(api.Drafts) }

// draftToken is what bonito draft new tells a person to give an agent.
func (r *rig) draftToken(draft string) api.NewToken {
	return r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: draft, Write: true})
}

func (r *rig) newDraft(by, name, folder string) api.Draft {
	d, err := r.drafts(by).CreateDraft(r.ctx, r.drive, api.DraftRequest{Name: name, Folder: folder})
	r.must(err)
	return d
}

var draftChecks = []serverCheck{
	{"DraftTokenStaysInItsDraft", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "a.txt", "a")
		mine, other := r.newDraft(r.owner.Secret, "mine", ""), r.newDraft(r.owner.Secret, "other", "")
		secret := r.draftToken(mine.ID).Secret
		account, drafts := r.account(secret), r.drafts(secret)
		in := r.openIn(secret, mine.ID)
		r.write(in, "a.txt", "changed in the draft")
		for _, name := range []string{r.drive, "team", other.ID, "team/other"} {
			if _, err := account.Open(r.ctx, name); err == nil {
				r.failf("a token for one draft opens %s", name)
			}
		}
		review, err := drafts.ReviewDraft(r.ctx, mine.ID)
		r.must(err)
		_, accept := drafts.AcceptDraft(r.ctx, mine.ID, api.AcceptRequest{Key: api.NewKey(), Seq: review.Seq, Base: review.Base})
		drop := drafts.DropDraft(r.ctx, other.ID)
		_, made := drafts.CreateDraft(r.ctx, r.drive, api.DraftRequest{Name: "more"})
		for what, err := range map[string]error{"accepts its own draft": accept, "drops another draft": drop, "makes a draft of the drive": made} {
			if err == nil {
				r.failf("a token for one draft %s", what)
			}
		}
		r.must(r.drafts(r.owner.Secret).DropDraft(r.ctx, other.ID))
		if drafts.ReopenDraft(r.ctx, other.ID) == nil {
			r.failf("a token for one draft reopens a dropped one")
		}
		if now, err := apitest.ReadAll(r.ctx, owner, r.entry(owner, "a.txt").ID, 0); err != nil || string(now) != "a" {
			r.failf("the drive changed before anyone accepted: %q %v", now, err)
		}
	}},
	{"FolderTokenSeesNothingElseThroughADraft", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "shared/a.txt", "a")
		r.write(owner, "private/canary.txt", "canary")
		whole := r.newDraft(r.owner.Secret, "whole", "")
		in := r.openIn(r.owner.Secret, whole.ID)
		r.write(in, "private/canary.txt", "canary two")
		r.write(in, "shared/a.txt", "a two")
		secret := r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret
		drafts := r.drafts(secret)
		if review, err := drafts.ReviewDraft(r.ctx, whole.ID); err == nil {
			for _, c := range review.Changed {
				if !strings.HasPrefix(c.Entry.Path, "shared") {
					r.failf("the review shows %s", c.Entry.Path)
				}
			}
		}
		if d, err := r.account(secret).Open(r.ctx, whole.ID); err == nil {
			if _, err := d.Stat(r.ctx, "private/canary.txt"); err == nil {
				r.failf("a folder token reads outside its folder through a draft")
			}
		}
		if drafts.DropDraft(r.ctx, whole.ID) == nil {
			r.failf("a folder token drops a draft of the whole drive")
		}
		if _, err := drafts.CreateDraft(r.ctx, r.drive, api.DraftRequest{Name: "out", Folder: "private"}); err == nil {
			r.failf("a folder token makes a draft of another folder")
		}
	}},
	{"FolderTokenLosesSightInADraftToo", func(r *rig) {
		owner := r.open(r.owner.Secret)
		was := r.write(owner, "shared/secret.txt", "canary")
		r.write(owner, "shared/a.txt", "a")
		whole := r.newDraft(r.owner.Secret, "whole", "")
		if _, err := r.account(r.owner.Secret).CreateToken(r.ctx, api.TokenRequest{Label: "bot", Kind: api.AgentToken, Grants: []api.Grant{{Drive: whole.ID, Folder: "shared"}}}); err == nil {
			r.failf("a token covers one folder of a draft of the whole drive")
		}
		for _, who := range []string{"a token for the folder", "a token for the draft"} {
			d := r.newDraft(r.owner.Secret, who, "shared")
			secret := r.draftToken(d.ID).Secret
			if who == "a token for the folder" {
				secret = r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret
			}
			in := r.openIn(secret, d.ID)
			r.entry(in, "shared/secret.txt")
			_, err := r.commit(owner, api.Op{Kind: api.OpMove, ID: was.ID, Base: r.entry(owner, "shared/secret.txt").Rev, To: "private/hidden.txt"})
			r.must(err)
			page, err := in.List(r.ctx, api.ListOptions{Recursive: true})
			r.must(err)
			for _, e := range page.Entries {
				if e.ID == was.ID {
					r.failf("%s lists %s", who, e.Path)
				}
			}
			for _, rev := range []int64{0, was.Rev} {
				if data, err := apitest.ReadAll(r.ctx, in, was.ID, rev); err == nil {
					r.failf("%s reads revision %d: %q", who, rev, data)
				}
			}
			found, err := in.Grep(r.ctx, api.GrepOptions{Pattern: "canary"})
			r.must(err)
			named, err := in.Search(r.ctx, api.SearchOptions{Query: "canary"})
			r.must(err)
			if len(found.Matches)+len(named.Hits) > 0 {
				r.failf("%s finds %+v %+v", who, found.Matches, named.Hits)
			}
			stale, err := history.StaleWith(r.ctx, in, history.StaleOptions{})
			r.must(err)
			changes, err := in.Changes(r.ctx, 0, 0)
			r.must(err)
			review, err := r.drafts(secret).ReviewDraft(r.ctx, d.ID)
			r.must(err)
			accepted, err := r.drafts(secret).AcceptDraft(r.ctx, d.ID, api.AcceptRequest{Key: api.NewKey(), Seq: review.Seq, Base: review.Base})
			if said := fmt.Sprintf("%+v %+v %+v %+v %v", stale, changes, review, accepted, err); strings.Contains(said, "hidden.txt") || strings.Contains(said, "private") {
				r.failf("%s learns where the file went: %s", who, said)
			}
			_, err = r.commit(owner, api.Op{Kind: api.OpMove, ID: was.ID, Base: r.entry(owner, "private/hidden.txt").Rev, To: "shared/secret.txt"})
			r.must(err)
		}
	}},
	{"DraftNamesStayHidden", func(r *rig) {
		r.write(r.open(r.owner.Secret), "shared/a.txt", "a")
		r.write(r.open(r.owner.Secret), "private/a.txt", "a")
		r.newDraft(r.owner.Secret, "layoffs", "private")
		drafts := r.drafts(r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret)
		if _, err := drafts.CreateDraft(r.ctx, r.drive, api.DraftRequest{Name: "layoffs"}); api.CodeOf(err) == api.CodeExists {
			r.failf("a folder token learns the name of a hidden draft: %v", err)
		}
	}},
	{"DraftDoesNotOpenThePast", func(r *rig) {
		owner := r.open(r.owner.Secret)
		was := r.write(owner, "notes.txt", "canary that was taken out")
		r.write(owner, "notes.txt", "clean")
		gone := r.write(owner, "old-canary.txt", "canary that was deleted")
		_, err := r.commit(owner, api.Op{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev})
		r.must(err)
		d := r.newDraft(r.owner.Secret, "work", "")
		in := r.openIn(r.draftToken(d.ID).Secret, d.ID)
		if old, err := apitest.ReadAll(r.ctx, in, was.ID, was.Rev); err == nil {
			r.failf("a token for a draft made now reads an earlier revision: %q", old)
		}
	}},
	{"AcceptRefusesWhatCameAfterTheLook", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "a.txt", "a")
		d := r.newDraft(r.owner.Secret, "work", "")
		in := r.openIn(r.draftToken(d.ID).Secret, d.ID)
		r.write(in, "b.txt", "b")
		review, err := r.drafts(r.owner.Secret).ReviewDraft(r.ctx, d.ID)
		r.must(err)
		e := r.entry(in, "a.txt")
		_, err = r.commit(in, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
		r.must(err)
		_, err = r.drafts(r.owner.Secret).AcceptDraft(r.ctx, d.ID, api.AcceptRequest{Key: api.NewKey(), Seq: review.Seq, Base: review.Base})
		if _, gone := owner.Stat(r.ctx, "a.txt"); err == nil || gone != nil {
			r.failf("accept applied a delete that the person had not seen: %v %v", err, gone)
		}
	}},
}

func (r *rig) entry(d api.Drive, p string) api.Entry {
	e, err := d.Stat(r.ctx, p)
	r.must(err)
	return e
}

func (r *rig) link(d api.Drive, req api.LinkRequest) api.Link {
	link, err := d.(api.Links).CreateLink(r.ctx, req)
	r.must(err)
	return link
}

// fetch opens a link with nothing but its address.
func (r *rig) fetch(url string) (*http.Response, string) {
	// The server puts the address it believes it has in front.
	_, path, _ := strings.Cut(url, "/l/")
	url = r.web.URL + "/l/" + path
	req, err := http.NewRequestWithContext(r.ctx, "GET", url, nil)
	r.must(err)
	res, err := http.DefaultClient.Do(req)
	r.must(err)
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res, string(data)
}

var linkChecks = []serverCheck{
	{"LinkEndsWithTheAccessThatMadeIt", func(r *rig) {
		owner := r.open(r.owner.Secret)
		r.write(owner, "shared/a.txt", "a")
		dana, user := r.person("Dana", api.Viewer)
		phone := r.token(dana.Secret, api.DeviceToken)
		d := r.open(phone.Secret)
		live := r.link(d, api.LinkRequest{Path: "shared/a.txt"})
		pinned := r.link(d, api.LinkRequest{Path: "shared/a.txt", Rev: r.entry(owner, "shared/a.txt").Rev})
		both := func(when string, want int) {
			for what, l := range map[string]api.Link{"link": live, "link to a revision": pinned} {
				if res, _ := r.fetch(l.URL); res.StatusCode != want {
					r.failf("%s the %s answers %d, want %d", when, what, res.StatusCode, want)
				}
			}
		}
		both("at first", 200)
		e := r.entry(owner, "shared/a.txt")
		_, err := r.commit(owner, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
		r.must(err)
		r.write(owner, "shared/a.txt", "another file at that name")
		both("deleted and replaced", 404)
		second, third := r.link(d, api.LinkRequest{Path: "shared/a.txt"}), r.link(r.open(dana.Secret), api.LinkRequest{Path: "shared/a.txt"})
		if ended := r.revoke(dana.Secret, phone.Info.ID); ended.Links != 3 {
			r.failf("whoever revokes the phone is told %+v", ended)
		}
		if res, _ := r.fetch(second.URL); res.StatusCode != 404 {
			r.failf("the link of a revoked token answers %d", res.StatusCode)
		}
		if res, _ := r.fetch(third.URL); res.StatusCode != 200 {
			r.failf("the link of another computer answers %d", res.StatusCode)
		}
		r.must(r.account(r.owner.Secret).RemoveMember(r.ctx, r.drive, user))
		if res, _ := r.fetch(third.URL); res.StatusCode != 404 {
			r.failf("the link of a removed member answers %d", res.StatusCode)
		}
	}},
	{"LinkedPagesRunNoScript", func(r *rig) {
		owner := r.open(r.owner.Secret)
		for name, content := range map[string]string{"a.html": "<script>alert(1)</script>", "a.svg": `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, "a.xhtml": "<html/>", "a.xml": "<x/>"} {
			r.write(owner, name, content)
			res, _ := r.fetch(r.link(owner, api.LinkRequest{Path: name}).URL)
			h := res.Header
			csp := h.Get("Content-Security-Policy")
			inert := strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || strings.HasPrefix(h.Get("Content-Type"), "text/plain") ||
				strings.Contains(csp, "sandbox") && !strings.Contains(csp, "allow-scripts")
			if !inert || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(h.Get("Cache-Control"), "no-store") {
				r.failf("%s: %v", name, h)
			}
		}
	}},
	{"AgentsCannotPublish", func(r *rig) {
		r.write(r.open(r.owner.Secret), "a.txt", "a")
		draft := r.newDraft(r.owner.Secret, "work", "")
		for who, d := range map[string]api.Drive{
			"a read-only agent":   r.open(r.token(r.owner.Secret, api.AgentToken, api.Grant{Drive: r.drive}).Secret),
			"an agent":            r.open(r.token(r.owner.Secret, api.AgentToken).Secret),
			"a sandbox":           r.open(r.token(r.owner.Secret, api.SandboxToken).Secret),
			"an agent in a draft": r.openIn(r.draftToken(draft.ID).Secret, draft.ID),
		} {
			l, err := d.(api.Links).CreateLink(r.ctx, api.LinkRequest{Path: "a.txt", TTL: api.MaxLinkTTL})
			if err == nil {
				res, _ := r.fetch(l.URL)
				r.failf("%s made a week-long address that needs no token (it answers %d)", who, res.StatusCode)
			} else if api.CodeOf(err) != api.CodeForbidden || !strings.Contains(err.Error(), "bonito link") {
				r.failf("%s is told %v", who, err)
			}
		}
	}},
	{"OwnerSeesLinksMadeInDrafts", func(r *rig) {
		r.write(r.open(r.owner.Secret), "a.txt", "a")
		member, _ := r.person("Dana", api.Editor)
		d := r.newDraft(member.Secret, "work", "")
		link := r.link(r.openIn(member.Secret, d.ID), api.LinkRequest{Path: "a.txt"})
		listed, err := r.open(r.owner.Secret).(api.Links).Links(r.ctx)
		r.must(err)
		if res, _ := r.fetch(link.URL); res.StatusCode != 200 || len(listed) != 1 || listed[0].ID != link.ID {
			r.failf("a member gave out a file through a draft (%d), and the owner's list of links is %+v", res.StatusCode, listed)
		}
	}},
}

var restoreChecks = []serverCheck{
	{"RestoreKeepsRevokedTokensRevoked", func(r *rig) {
		r.write(r.open(r.owner.Secret), "a.txt", "a")
		leaked := r.token(r.owner.Secret, api.AgentToken)
		member, user := r.person("Mallory", api.Editor)
		backup, fresh := filepath.Join(r.t.TempDir(), "backup"), filepath.Join(r.t.TempDir(), "fresh")
		_, err := r.srv.Store.Backup(r.ctx, backup, false)
		r.must(err)
		r.revoke(r.owner.Secret, leaked.Info.ID)
		r.must(r.account(r.owner.Secret).RemoveMember(r.ctx, r.drive, user))
		_, err = store.Restore(r.ctx, backup, fresh, store.RestoreOptions{End: store.EndAll})
		r.must(err)
		again := newRestored(r, fresh)
		for who, secret := range map[string]string{"a revoked token": leaked.Secret, "a removed member": member.Secret} {
			if _, err := again.account(secret).Open(again.ctx, r.drive); err == nil {
				r.failf("after a restore that ends all access %s opens the drive again", who)
			}
		}
	}},
}

func newRestored(r *rig, dir string) *rig {
	again := &rig{t: r.t, ctx: r.ctx, dir: dir}
	again.start()
	return again
}

var extendChecks = []serverCheck{
	{"AgentsCannotOutliveTheirMaker", func(r *rig) {
		agent := r.token(r.owner.Secret, api.AgentToken)
		sibling := r.token(r.owner.Secret, api.AgentToken)
		limited, err := r.account(r.owner.Secret).CreateToken(r.ctx, api.TokenRequest{Label: "limited", Kind: api.AgentToken, TTL: time.Hour})
		r.must(err)
		child := r.token(limited.Secret, api.AgentToken)
		extend := func(by, id string) (api.TokenInfo, error) {
			return r.account(by).(interface {
				ExtendToken(ctx context.Context, id string, ttl time.Duration) (api.TokenInfo, error)
			}).ExtendToken(r.ctx, id, 0)
		}
		for what, id := range map[string]string{"itself": limited.Info.ID, "a token beside it": sibling.Info.ID, "the owner's token": r.owner.Info.ID, "another agent": agent.Info.ID} {
			if _, err := extend(limited.Secret, id); err == nil {
				r.failf("an agent extended %s", what)
			}
		}
		if info, err := extend(limited.Secret, child.Info.ID); err == nil && (info.Expires == nil || info.Expires.After(*limited.Info.Expires)) {
			r.failf("an agent gave its token more time than it has itself: %v", info.Expires)
		}
	}},
}

var proxyChecks = []serverCheck{
	{"ForgedForwardedForDoesNotResetGuessLimit", func(r *rig) {
		for i := range 200 {
			req, err := http.NewRequestWithContext(r.ctx, "POST", r.web.URL+"/v1/join/preview", strings.NewReader(`{"code":"guess"}`))
			r.must(err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("10.%d.%d.1", i/250, i%250))
			req.Header.Set("Forwarded", fmt.Sprintf("for=10.0.%d.2", i%250))
			res, err := http.DefaultClient.Do(req)
			r.must(err)
			res.Body.Close()
			if res.StatusCode == http.StatusTooManyRequests {
				return
			}
		}
		r.failf("200 guesses with a different X-Forwarded-For were never slowed, without --behind-proxy")
	}},
}

func TestServerProxy(t *testing.T)   { attackServer(t, proxyChecks) }
func TestServerDrafts(t *testing.T)  { attackServer(t, draftChecks) }
func TestServerLinks(t *testing.T)   { attackServer(t, linkChecks) }
func TestServerRestore(t *testing.T) { attackServer(t, restoreChecks) }
func TestServerExtend(t *testing.T)  { attackServer(t, extendChecks) }
