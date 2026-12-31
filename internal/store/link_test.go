package store

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestLinkManagement(t *testing.T) {
	t.Parallel()
	apitest.RunLinks(t, func(t *testing.T) apitest.Open { return suite(fresh(t)) })
}

func TestLinkManagementInADraft(t *testing.T) {
	t.Parallel()
	apitest.RunLinks(t, func(t *testing.T) apitest.Open {
		return onDrive(fresh(t), func(boss *Account, drive string) string {
			d, err := boss.CreateDraft(bg, drive, api.DraftRequest{Name: "try"})
			if err != nil {
				t.Fatal(err)
			}
			return d.ID
		})
	})
}

func secretOf(link api.Link) string {
	secret, _, _ := strings.Cut(strings.TrimPrefix(link.URL, "/l/"), "/")
	return secret
}

func linkTo(t *testing.T, d api.Drive, req api.LinkRequest) api.Link {
	t.Helper()
	l, err := d.(api.Links).CreateLink(bg, req)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// linkBefore makes a link as an agent could when they were still allowed to.
func linkBefore(t *testing.T, d api.Drive, req api.LinkRequest) api.Link {
	t.Helper()
	by := d.(*Drive).by
	become := func(kind string) (was string) {
		if err := by.s.write(bg, func(x *txn) error {
			if _, err := x.get(`SELECT kind FROM tokens WHERE id = ?`, []any{by.token}, &was); err != nil {
				return err
			}
			return x.exec(`UPDATE tokens SET kind = ? WHERE id = ?`, kind, by.token)
		}); err != nil {
			t.Fatal(err)
		}
		return was
	}
	defer become(become(string(api.DeviceToken)))
	return linkTo(t, d, req)
}

// Agents may not make links any more, so those they made before end with the upgrade.
func TestLinksOfAgentsEndWithTheUpgrade(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	made, err := s.Setup(bg, "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	a := s.signedIn(t, made.Secret)
	info, err := a.CreateDrive(bg, "Work")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	save(t, d, "team/plan.md", 0, text("plan"))
	mine := linkTo(t, d, api.LinkRequest{Path: "team/plan.md"})
	var theirs []api.Link
	for _, kind := range []api.TokenKind{api.AgentToken, api.SandboxToken} {
		_, bot := limited(t, s, a, d, kind, time.Hour)
		theirs = append(theirs, linkBefore(t, bot, api.LinkRequest{Path: "team/plan.md"}))
		gives(t, s, theirs[len(theirs)-1], []byte("plan"))
	}
	if err := s.write(bg, func(x *txn) error {
		return x.exec(`ALTER TABLE members DROP COLUMN looked; DROP TABLE named; DROP TABLE dropped; PRAGMA user_version = 5`)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir)
	defer s.Close()
	gives(t, s, mine, []byte("plan"))
	for _, l := range theirs {
		gives(t, s, l, nil)
	}
}

// gives checks what a link leads to now: content, or nothing when want is nil.
func gives(t *testing.T, s *Store, l api.Link, want []byte) {
	t.Helper()
	got, err := s.Linked(bg, secretOf(l))
	if want == nil {
		if code := api.CodeOf(err); err == nil || code != api.CodeNotFound && code != api.CodeUnauthorized {
			t.Fatalf("the link still works, or failed oddly: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var data []byte
	for _, hash := range got.File.Blocks {
		r, err := got.ReadBlock(bg, hash, 0, -1)
		if err != nil {
			t.Fatal(err)
		}
		block, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, block...)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("the link gives %q, want %q", data, want)
	}
}

// limited makes a token for the folder team of the drive, and opens the drive with it.
func limited(t *testing.T, s *Store, a *Account, d api.Drive, kind api.TokenKind, ttl time.Duration) (api.NewToken, api.Drive) {
	t.Helper()
	made, err := a.CreateToken(bg, api.TokenRequest{Label: "helper", Kind: kind, TTL: ttl, Grants: []api.Grant{{Drive: d.(*Drive).id, Folder: "team", Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	return made, openAs(t, s, made.Secret, d.(*Drive).id)
}

func openAs(t *testing.T, s *Store, secret, drive string) api.Drive {
	t.Helper()
	a, err := s.Account(secret, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(bg, drive)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func apply(t *testing.T, d api.Drive, op api.Op) api.Entry {
	t.Helper()
	r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
	if err != nil {
		t.Fatal(err)
	}
	return r.Results[0].Entry
}

func TestLinkEnds(t *testing.T) {
	t.Parallel()
	one, two := []byte("one"), []byte("two")
	type world struct {
		s     *Store
		c     *clock
		a     *Account
		d     api.Drive
		file  api.Entry
		token api.NewToken
		agent api.Drive
		link  api.Link // made by the agent, to the current version of team/a.txt
	}
	setup := func(t *testing.T) *world {
		w := &world{c: &clock{at: time.Now()}}
		w.s, w.a, w.d = owned(t, t.TempDir(), w.c.now)
		t.Cleanup(func() { w.s.Close() })
		w.file = save(t, w.d, "team/a.txt", 0, send(t, w.d, one))
		w.token, w.agent = limited(t, w.s, w.a, w.d, api.AgentToken, 0)
		w.link = linkBefore(t, w.agent, api.LinkRequest{Path: "team/a.txt", TTL: 24 * time.Hour})
		gives(t, w.s, w.link, one)
		return w
	}
	for _, c := range []struct {
		name string
		end  func(t *testing.T, w *world)
	}{
		{"revoked", func(t *testing.T, w *world) {
			if err := w.agent.(api.Links).RevokeLink(bg, w.link.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"token revoked", func(t *testing.T, w *world) {
			if _, err := w.a.RevokeToken(bg, w.token.Info.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"time over", func(t *testing.T, w *world) { w.c.add(24*time.Hour + time.Second) }},
		{"grant gone", func(t *testing.T, w *world) {
			if err := w.s.write(bg, func(x *txn) error { return x.exec(`DELETE FROM grants WHERE token = ?`, w.token.Info.ID) }); err != nil {
				t.Fatal(err)
			}
		}},
		{"moved out of the folder", func(t *testing.T, w *world) {
			apply(t, w.d, api.Op{Kind: api.OpMove, ID: w.file.ID, Base: w.file.Rev, To: "private/a.txt"})
		}},
		{"membership ended", func(t *testing.T, w *world) {
			if err := w.s.write(bg, func(x *txn) error { return x.exec(`DELETE FROM members`) }); err != nil {
				t.Fatal(err)
			}
		}},
		{"file deleted", func(t *testing.T, w *world) {
			apply(t, w.d, api.Op{Kind: api.OpDelete, ID: w.file.ID, Base: w.file.Rev})
		}},
		{"drive deleted", func(t *testing.T, w *world) {
			if err := w.a.DeleteDrive(bg, "Work"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := setup(t)
			before, err := w.s.Linked(bg, secretOf(w.link))
			if err != nil {
				t.Fatal(err)
			}
			c.end(t, w)
			gives(t, w.s, w.link, nil)
			// A download that began before stops at the next block.
			if _, err := before.ReadBlock(bg, before.File.Blocks[0], 0, -1); err == nil {
				t.Fatal("a block still comes")
			}
		})
	}

	t.Run("fixed version of a deleted file", func(t *testing.T) {
		w := setup(t)
		fixed := linkBefore(t, w.agent, api.LinkRequest{ID: w.file.ID, Rev: w.file.Rev})
		now := save(t, w.d, "team/a.txt", w.file.Rev, send(t, w.d, two))
		gives(t, w.s, fixed, one)
		gives(t, w.s, w.link, two)
		apply(t, w.d, api.Op{Kind: api.OpDelete, ID: now.ID, Base: now.Rev})
		gives(t, w.s, fixed, nil)
	})

	t.Run("follows renames", func(t *testing.T) {
		w := setup(t)
		apply(t, w.d, api.Op{Kind: api.OpMove, ID: w.file.ID, Base: w.file.Rev, To: "team/deep/b.txt"})
		gives(t, w.s, w.link, one)
		got, err := w.s.Linked(bg, secretOf(w.link))
		if err != nil || got.Name != "a.txt" {
			t.Fatalf("the name the link shows is %v, %v", got.Name, err)
		}
	})

	t.Run("a version from before the folder", func(t *testing.T) {
		w := setup(t)
		old := save(t, w.d, "private/c.txt", 0, send(t, w.d, one))
		newer := save(t, w.d, "private/c.txt", old.Rev, send(t, w.d, two))
		apply(t, w.d, api.Op{Kind: api.OpMove, ID: old.ID, Base: newer.Rev, To: "team/c.txt"})
		if _, err := w.agent.(api.Links).CreateLink(bg, api.LinkRequest{ID: old.ID, Rev: old.Rev}); api.CodeOf(err) != api.CodeNotFound || err == nil {
			t.Fatalf("a link to a version the token may not read: %v", err)
		}
		linkTo(t, w.d, api.LinkRequest{ID: old.ID, Rev: old.Rev})
	})

	t.Run("sandbox", func(t *testing.T) {
		w := setup(t)
		token, box := limited(t, w.s, w.a, w.d, api.SandboxToken, 10*time.Minute)
		l := linkBefore(t, box, api.LinkRequest{Path: "team/a.txt", TTL: api.MaxLinkTTL})
		if !l.Expires.Equal(*token.Info.Expires) {
			t.Fatalf("the link ends %v, the token %v", l.Expires, token.Info.Expires)
		}
		c := w.c
		c.add(11 * time.Minute)
		gives(t, w.s, l, nil)
	})

	t.Run("token of a token", func(t *testing.T) {
		w := setup(t)
		agent, err := w.s.Account(w.token.Secret, "")
		if err != nil {
			t.Fatal(err)
		}
		_, child := limited(t, w.s, agent, w.d, api.AgentToken, 0)
		l := linkBefore(t, child, api.LinkRequest{Path: "team/a.txt"})
		if all, err := w.agent.(api.Links).Links(bg); err != nil || len(all) != 2 {
			t.Fatalf("the maker of the token sees %v, %v", all, err)
		}
		if all, err := child.(api.Links).Links(bg); err != nil || len(all) != 1 {
			t.Fatalf("the token sees %v, %v", all, err)
		}
		if err := child.(api.Links).RevokeLink(bg, w.link.ID); api.CodeOf(err) != api.CodeNotFound || err == nil {
			t.Fatalf("a token revoked the link of its maker: %v", err)
		}
		if ended, err := w.a.RevokeToken(bg, w.token.Info.ID); err != nil || ended != (api.Ended{Links: 2}) {
			t.Fatalf("%+v, %v", ended, err)
		}
		gives(t, w.s, l, nil)
		var left int
		if err := w.s.read(bg, func(q *conn) error { _, err := q.get(`SELECT COUNT(*) FROM shared`, nil, &left); return err }); err != nil || left != 0 {
			t.Fatalf("%d links of ended tokens are kept, %v", left, err)
		}
	})

	t.Run("too many", func(t *testing.T) {
		w := setup(t)
		for range api.MaxLinks {
			linkTo(t, w.d, api.LinkRequest{Path: "team/a.txt"})
		}
		if _, err := w.d.(api.Links).CreateLink(bg, api.LinkRequest{Path: "team/a.txt"}); api.CodeOf(err) != api.CodeInvalid {
			t.Fatalf("one link too many: %v", err)
		}
		phone, _ := made(t, w.a, "phone", api.DeviceToken)
		d, err := phone.Open(bg, "Work")
		if err != nil {
			t.Fatal(err)
		}
		linkTo(t, d, api.LinkRequest{Path: "team/a.txt"})
		w.c.add(25 * time.Hour)
		linkTo(t, w.d, api.LinkRequest{Path: "team/a.txt"})
	})

	t.Run("cleaned and purged", func(t *testing.T) {
		w := setup(t)
		rows := func() (n int) {
			w.s.read(bg, func(q *conn) error { _, err := q.get(`SELECT COUNT(*) FROM shared`, nil, &n); return err })
			return n
		}
		linkTo(t, w.d, api.LinkRequest{Path: "team/a.txt", TTL: api.MaxLinkTTL})
		w.c.add(25 * time.Hour)
		if _, err := w.s.Clean(bg); err != nil || rows() != 1 {
			t.Fatalf("%d links after cleaning, %v", rows(), err)
		}
		id := w.d.(*Drive).id
		if err := w.a.DeleteDrive(bg, "Work"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := w.s.Purge(bg, id); err != nil || rows() != 0 {
			t.Fatalf("%d links after the purge, %v", rows(), err)
		}
	})
}

func TestLinkSecretIsNotStored(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _, d := owned(t, dir, nil)
	save(t, d, "a.txt", 0, send(t, d, []byte("one")))
	l := linkTo(t, d, api.LinkRequest{Path: "a.txt"})
	secret := secretOf(l)
	look := func() (found string) {
		filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				data, _ := os.ReadFile(path)
				if bytes.Contains(data, []byte(secret)) {
					found = path
				}
				if bytes.Contains(data, []byte(l.ID)) && found == "" {
					found = "id"
				}
			}
			return nil
		})
		return found
	}
	for range 2 { // with the log of the database still there, and after it is folded in
		if got := look(); got != "id" {
			t.Fatalf("want the id in the files and not the secret, got %q", got)
		}
		s.Close()
	}
}
