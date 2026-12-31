package store

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Data of every version that landed is out there. A migration that changes
// afterwards would leave it without the change.
func TestLandedMigrations(t *testing.T) {
	landed := []string{
		"f033d253f0a410480a14970527ea1f77b55369e1932fd411a1126ca85645e5dc",
		"515b510eb883126f054a14af02d6a40b4b87ec4f58fe36d6d44687eed2507e1e",
		"3bfeb1d4a424fd144324642ede3c6fcaf99e97764d0e8cbc0e663d13c52a5ee6",
		"3bcc3435709f9526db77b61c2fa263ada4b1094f7cc3d3b0af50fdb2fa49f2c0",
		"3ab34a438493e85e532241fe455caec2ad7fc7fca6b971df7fb4900fdf79d603",
		"45a67fbdf97155f079c83a9771aa648bf3e656e40c255bb784c30cd7cf3f4ac7",
		"52ba18fa43712714ee17b40c8790a639ecd2d05216ec8e56563e61dbf65df3b3",
		"33c074757e2e7731cd376617a21366ff32b008788ed8dfe37c6fe3cf62d02200",
	}
	if len(landed) != len(migrations) {
		t.Fatalf("%d migrations, %d of them listed here: add the hash of the new one", len(migrations), len(landed))
	}
	for i, text := range migrations {
		if sum := sha256.Sum256([]byte(text)); hex.EncodeToString(sum[:]) != landed[i] {
			t.Errorf("migration %d has landed and was edited: add another one instead (%x)", i+1, sum)
		}
	}
}

func TestDataOfATestBuildIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.write(bg, func(t *txn) error { return t.exec(`ALTER TABLE small RENAME COLUMN block TO hash`) }); err != nil {
		t.Fatal(err)
	}
	s.Close()
	before, err := os.ReadFile(filepath.Join(dir, databaseFile))
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "bonito export") {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err = Open(dir, Options{})
	refused("open", err)
	_, err = Attach(dir, Options{})
	refused("attach", err)
	_, err = Restore(bg, dir, t.TempDir(), RestoreOptions{})
	refused("restore", err)
	if after, err := os.ReadFile(filepath.Join(dir, databaseFile)); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the refused data was changed, %v", err)
	}
}

// facts say what is in testdata/v1.tar.gz, a data folder of schema version 1.
type facts struct {
	Now                       time.Time
	Owner, Agent, Ended, Link string // secrets
	Edited, Large, Gone       string // ids
	First                     int64  // the first rev of Edited
	Hold, Draft               string
}

var largeText = []byte(strings.Repeat("A line of a file that is too large for the database.\n", 4000))

func makeFacts(t *testing.T, dir string) facts {
	f := facts{Now: time.Now().UTC().Truncate(time.Second)}
	s := open(t, dir)
	defer s.Close()
	s.now = func() time.Time { return f.Now }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	owner, err := s.Setup(bg, "Ada", "laptop")
	must(err)
	f.Owner = owner.Secret
	a, err := s.Account(owner.Secret, "")
	must(err)
	info, err := a.CreateDrive(bg, "Work")
	must(err)
	d, err := a.Open(bg, info.ID)
	must(err)
	first := save(t, d, "team/plan.md", 0, text("one\n"))
	f.Edited, f.First = first.ID, first.Rev
	save(t, d, "team/plan.md", first.Rev, text("two\n"))
	f.Large = save(t, d, "team/large.txt", 0, send(t, d, largeText)).ID
	gone := save(t, d, "old.txt", 0, text("old\n"))
	f.Gone = gone.ID
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev}}})
	must(err)
	grants := []api.Grant{{Drive: info.ID, Folder: "team", Write: true}}
	bot, err := a.CreateToken(bg, api.TokenRequest{Label: "bot", Kind: api.AgentToken, Grants: grants})
	must(err)
	f.Agent = bot.Secret
	ended, err := a.CreateToken(bg, api.TokenRequest{Label: "ended", Kind: api.AgentToken, Grants: grants})
	must(err)
	f.Ended = ended.Secret
	_, err = a.RevokeToken(bg, ended.Info.ID)
	must(err)
	files := many(t, d, "team/many", 60)
	b, err := s.Account(bot.Secret, "")
	must(err)
	bd, err := b.Open(bg, info.ID)
	must(err)
	_, f.Hold = putAside(t, bd, files...)
	draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "rewrite"})
	must(err)
	f.Draft = draft.ID
	dd, err := a.Open(bg, draft.ID)
	must(err)
	save(t, dd, "team/drafted.md", 0, text("drafted\n"))
	link, err := d.(*Drive).CreateLink(bg, api.LinkRequest{Path: "team/plan.md", TTL: api.MaxLinkTTL})
	must(err)
	f.Link = strings.Split(link.URL, "/")[2]
	return f
}

// check looks at all of it, and uses it.
func (f facts) check(t *testing.T, s *Store) {
	t.Helper()
	s.now = func() time.Time { return f.Now.Add(time.Minute) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	verify := func() {
		t.Helper()
		if c, err := s.Verify(bg, true); err != nil || len(c.Problems) > 0 {
			t.Fatalf("%+v, %v", c, err)
		}
	}
	verify()
	a, err := s.Account(f.Owner, "")
	must(err)
	d, err := a.Open(bg, "Work")
	must(err)
	reads(t, d, f.Edited, 0, []byte("two\n"))
	reads(t, d, f.Edited, f.First, []byte("one\n"))
	reads(t, d, f.Large, 0, largeText)
	trash, err := d.List(bg, api.ListOptions{Deleted: true, Recursive: true})
	must(err)
	if len(trash.Entries) != 1 || trash.Entries[0].ID != f.Gone {
		t.Fatalf("the trash: %+v", trash.Entries)
	}
	gone := trash.Entries[0]
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpRestore, ID: f.Gone, Base: gone.Rev}}})
	must(err)
	reads(t, d, f.Gone, 0, []byte("old\n"))
	b, err := s.Account(f.Agent, "")
	must(err)
	bd, err := b.Open(bg, "Work")
	must(err)
	if _, err := bd.Stat(bg, "old.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("the agent sees more than its folder: %v", err)
	}
	reads(t, bd, f.Edited, 0, []byte("two\n"))
	if ended, err := s.Account(f.Ended, ""); err == nil {
		if _, err = ended.Me(bg); api.CodeOf(err) != api.CodeUnauthorized {
			t.Fatalf("a token that was revoked: %v", err)
		}
	}
	linked, err := s.Linked(bg, f.Link)
	must(err)
	if linked.Name != "plan.md" {
		t.Fatalf("the link opens %q", linked.Name)
	}
	done, err := apitest.Settle(bg, d, f.Hold, true)
	must(err)
	if done.Files != 60 {
		t.Fatalf("the hold deleted %+v", done)
	}
	review, err := a.UpdateDraft(bg, f.Draft)
	must(err)
	if len(review.Changed) != 1 || review.Changed[0].Entry.Path != "team/drafted.md" {
		t.Fatalf("the draft: %+v", review.Changed)
	}
	_, err = a.AcceptDraft(bg, f.Draft, api.AcceptRequest{Key: api.NewKey(), Seq: review.Seq, Base: review.Base})
	must(err)
	if _, err := d.Stat(bg, "team/drafted.md"); err != nil {
		t.Fatal(err)
	}
	save(t, d, "team/new.md", 0, text("new\n"))
	verify()
}

// TestDataOfVersion1 opens a data folder that the first frozen version made.
// BONITO_MAKE_FIXTURE=1 made it, once. Never make that file again.
func TestDataOfVersion1(t *testing.T) {
	t.Parallel()
	name := filepath.Join("testdata", "v1.tar.gz")
	if os.Getenv("BONITO_MAKE_FIXTURE") != "" {
		dir := t.TempDir()
		f := makeFacts(t, dir)
		data, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "facts.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		pack(t, dir, name)
	}
	dir := t.TempDir()
	unpackInto(t, name, dir)
	data, err := os.ReadFile(filepath.Join(dir, "facts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f facts
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	s := open(t, dir)
	defer s.Close()
	f.check(t, s)
}

func pack(t *testing.T, dir, name string) {
	t.Helper()
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
	w := tar.NewWriter(z)
	for _, part := range []string{databaseFile, "facts.json", "blocks"} {
		if err := filepath.WalkDir(filepath.Join(dir, part), func(p string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			if err := w.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Mode: 0o600, Size: int64(len(data))}); err != nil {
				return err
			}
			_, err = w.Write(data)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func unpackInto(t *testing.T, name, dir string) {
	t.Helper()
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err == io.EOF {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
