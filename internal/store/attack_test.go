package store

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// agent gives an agent access to a folder, or to the whole drive.
func agent(t *testing.T, by *Account, d api.Drive, folder string, life time.Duration) (*Account, api.Drive) {
	t.Helper()
	info, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	req := api.TokenRequest{Label: "agent " + folder, Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: folder, Write: true}}}
	if life > 0 {
		req.TTL = life
	}
	made, err := by.CreateToken(bg, req)
	if err != nil {
		t.Fatal(err)
	}
	a, err := by.s.Account(made.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	open, err := a.Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a, open
}

// many saves n small files in a folder and returns what deletes them.
func many(t *testing.T, d api.Drive, folder string, n int) []api.Op {
	t.Helper()
	req := api.CommitRequest{Key: api.NewKey()}
	for i := range n {
		text := fmt.Sprint(folder, i)
		req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("%s/%03d.txt", folder, i), Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
	}
	done, err := d.Commit(bg, req)
	if err != nil {
		t.Fatal(err)
	}
	var ops []api.Op
	for _, r := range done.Results {
		ops = append(ops, api.Op{Kind: api.OpDelete, ID: r.Entry.ID, Base: r.Entry.Rev})
	}
	return ops
}

func text(s string) *api.Content { return &api.Content{Size: int64(len(s)), Inline: []byte(s)} }

// putAside commits something that has to wait for a person.
func putAside(t *testing.T, d api.Drive, ops ...api.Op) (api.CommitRequest, string) {
	t.Helper()
	req := api.CommitRequest{Key: api.NewKey(), Ops: ops}
	_, err := d.Commit(bg, req)
	if api.CodeOf(err) != api.CodeHeld {
		t.Fatalf("not held: %v", err)
	}
	holds, err := d.Holds(bg)
	if err != nil || len(holds) == 0 {
		t.Fatal(holds, err)
	}
	return req, holds[len(holds)-1].ID
}

func settle(t *testing.T, d api.Drive, id string, want api.HoldResult) {
	t.Helper()
	if got, err := apitest.Settle(bg, d, id, true); err != nil || got != want {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
}

func sound(t *testing.T, s *Store) {
	t.Helper()
	if got, err := s.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

// Someone else approving a commit does not make it reach further than its token.
func TestHeldCommitStaysInItsFolder(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	gone := many(t, d, "team", 8)
	_, limited := agent(t, a, d, "team", 0)
	req, hold := putAside(t, limited, append(gone, api.Op{Kind: api.OpPut, Path: "team/report", Content: text("planted")})...)

	team, err := d.Stat(bg, "team")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: "away", Ops: []api.Op{{Kind: api.OpMove, ID: team.ID, Base: team.Rev, To: "archive"}}}); err != nil {
		t.Fatal(err)
	}
	secret := save(t, d, "team/report", 0, text("secret"))
	settle(t, d, hold, api.HoldResult{Stale: 1})
	_, err = limited.Commit(bg, req)
	if err == nil || strings.Contains(fmt.Sprintf("%+v", err), secret.ID) || api.CodeOf(err) == api.CodeExists {
		t.Fatalf("a file outside shows: %+v", err)
	}
	reads(t, d, secret.ID, 0, []byte("secret"))
	if files, err := d.List(bg, api.ListOptions{Folder: "archive"}); err != nil || len(files.Entries) != 8 {
		t.Fatal(files, err)
	}
}

func TestHeldCommitOfAnAccessThatRanOut(t *testing.T) {
	c := &clock{at: time.Now()}
	s, a, d := owned(t, t.TempDir(), c.now)
	defer s.Close()
	gone := many(t, d, "team", 8)
	_, limited := agent(t, a, d, "team", time.Hour)
	_, hold := putAside(t, limited, append(gone, api.Op{Kind: api.OpPut, Path: "team/big", Content: send(t, limited, noise(100<<10))})...)
	c.add(9 * 24 * time.Hour)
	if _, err := s.Clean(bg); err != nil {
		t.Fatal(err)
	}
	settle(t, d, hold, api.HoldResult{Applied: 1, Files: 8})
	sound(t, s)
}

// An access that a wider agent made for a folder learns nothing of what waits elsewhere.
func TestHoldsOfALimitedChild(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	hidden, mine := many(t, d, "secret", 24), many(t, d, "team", 30)
	parent, wide := agent(t, a, d, "", 0)
	_, narrow := agent(t, parent, d, "team", 0)
	_, first := putAside(t, wide, hidden...)

	if holds, err := narrow.Holds(bg); err != nil || len(holds) != 0 {
		t.Fatalf("it sees %+v %v", holds, err)
	}
	// It still cannot go on deleting in place of its parent.
	_, err := narrow.Commit(bg, api.CommitRequest{Key: "one", Ops: mine[:1]})
	if api.CodeOf(err) != api.CodeHeld || !strings.Contains(err.Error(), "Deleting 1 file needs") {
		t.Fatal(err)
	}
	holds, err := narrow.Holds(bg)
	if err != nil || len(holds) != 1 || holds[0].Files != 1 || !slices.Equal(holds[0].Paths, []string{"team/000.txt"}) {
		t.Fatalf("%+v %v", holds, err)
	}
	if all, err := d.Holds(bg); err != nil || len(all) != 2 {
		t.Fatalf("%+v %v", all, err)
	}
	settle(t, d, first, api.HoldResult{Applied: 1, Files: 24})
	settle(t, d, holds[0].ID, api.HoldResult{Applied: 1, Files: 1})
}

// Whether a delete waits must not tell how many files are elsewhere.
func TestDeleteGuardCountsWhatIsSeen(t *testing.T) {
	for _, hidden := range []int{1, 100} {
		s, a, d := owned(t, t.TempDir(), nil)
		many(t, d, "secret", hidden)
		gone := many(t, d, "team", 8)
		_, limited := agent(t, a, d, "team", 0)
		if _, err := limited.Commit(bg, api.CommitRequest{Key: "k", Ops: gone[:6]}); api.CodeOf(err) != api.CodeHeld {
			t.Errorf("with %d files elsewhere: %v", hidden, err)
		}
		s.Close()
	}
}

// An approval that does not fit leaves everything as it was.
func TestApprovalOnAFullDrive(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	gone := many(t, d, "a", 30)
	_, other := agent(t, a, d, "", 0)
	_, hold := putAside(t, other, append(gone, api.Op{Kind: api.OpPut, Path: "big", Content: send(t, other, noise(100<<10))})...)
	info, _ := d.Info(bg)
	if err := s.SetQuota(bg, info.ID, 50<<10); err != nil {
		t.Fatal(err)
	}
	settle(t, d, hold, api.HoldResult{Stale: 1})
	if files, err := d.List(bg, api.ListOptions{Folder: "a"}); err != nil || len(files.Entries) != 30 {
		t.Fatal(len(files.Entries), err)
	}
	if now, err := d.Info(bg); err != nil || now.Seq != info.Seq {
		t.Fatal(now, err)
	}
	sound(t, s)
}

func TestApprovalMergesALargeFile(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	var lines []string
	for i := range 3000 {
		lines = append(lines, fmt.Sprintf("This is line %d of a long file.\n", i))
	}
	write := func(i int, line string) []byte {
		changed := slices.Clone(lines)
		if i >= 0 {
			changed[i] = line
		}
		return []byte(strings.Join(changed, "\n"))
	}
	first := save(t, d, "long.md", 0, send(t, d, write(-1, "")))
	gone := many(t, d, "a", 30)
	_, other := agent(t, a, d, "", 0)
	mine := api.Op{Kind: api.OpPut, Path: "long.md", Base: first.Rev, OnConflict: api.Merge, Content: send(t, other, write(10, "Mine.\n"))}
	_, hold := putAside(t, other, append(gone, mine)...)
	save(t, d, "long.md", first.Rev, send(t, d, write(2000, "Theirs.\n")))
	settle(t, d, hold, api.HoldResult{Applied: 1, Files: 30})
	lines[10], lines[2000] = "Mine.\n", "Theirs.\n"
	reads(t, d, first.ID, 0, write(-1, ""))
	sound(t, s)
}

// A backup also has what was sent and is in no file yet.
func TestBackupHasWhatIsNotInAFile(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	gone := many(t, d, "a", 30)
	_, other := agent(t, a, d, "", 0)
	held, sent, lost := noise(100<<10), noise(100<<10), noise(100<<10)
	_, hold := putAside(t, other, append(gone, api.Op{Kind: api.OpPut, Path: "big", Content: send(t, other, held)})...)
	upload := send(t, d, sent)
	gap := send(t, d, lost)
	if err := s.blobs.Delete(bg, gap.Blocks[0]); err != nil {
		t.Fatal(err)
	}
	backup, to := filepath.Join(t.TempDir(), "backup"), filepath.Join(t.TempDir(), "new")
	if _, err := s.Backup(bg, backup, false); err != nil {
		t.Fatal(err)
	}
	if n, err := Restore(bg, backup, to, RestoreOptions{}); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	r := open(t, to)
	defer r.Close()
	info, _ := d.Info(bg)
	back, err := (&Account{s: r, token: a.token}).Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if missing, err := back.MissingBlocks(bg, []string{upload.Blocks[0], gap.Blocks[0]}); err != nil || !slices.Equal(missing, gap.Blocks) {
		t.Fatal(missing, err)
	}
	reads(t, back, save(t, back, "sent", 0, upload).ID, 0, sent)
	settle(t, back, hold, api.HoldResult{Applied: 1, Files: 30})
	e, err := back.Stat(bg, "big")
	if err != nil {
		t.Fatal(err)
	}
	reads(t, back, e.ID, 0, held)
	sound(t, r)
}

// Merging with a version from outside the folder would tell what it said.
func TestMergeFromAVersionOutside(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	many(t, d, "team", 1)
	old := save(t, d, "pay.txt", 0, text("bob earns 10\n"))
	now := save(t, d, "pay.txt", old.Rev, text("nothing here\n"))
	if _, err := d.Commit(bg, api.CommitRequest{Key: "in", Ops: []api.Op{{Kind: api.OpMove, ID: now.ID, Base: now.Rev, To: "team/pay.txt"}}}); err != nil {
		t.Fatal(err)
	}
	_, limited := agent(t, a, d, "team", 0)
	for _, guess := range []string{"bob earns 10\n", "bob earns 11\n"} {
		_, err := limited.Commit(bg, api.CommitRequest{Key: guess, Ops: []api.Op{{Kind: api.OpPut, ID: now.ID, Base: old.Rev, OnConflict: api.Merge, Content: text(guess)}}})
		if api.CodeOf(err) != api.CodeStale {
			t.Errorf("%q: %v", guess, err)
		}
	}
}

func TestTrashCursorNamesNothingHidden(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	remove := func(e api.Entry) {
		t.Helper()
		if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}}); err != nil {
			t.Fatal(err)
		}
	}
	one, two := save(t, d, "a/one", 0, text("1")), save(t, d, "a/two", 0, text("2"))
	remove(one)
	remove(save(t, d, "m/layoffs", 0, text("x")))
	folder, err := d.Stat(bg, "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: "mv", Ops: []api.Op{{Kind: api.OpMove, ID: folder.ID, Base: folder.Rev, To: "z"}}}); err != nil {
		t.Fatal(err)
	}
	if two, err = d.Stat(bg, "z/two"); err != nil {
		t.Fatal(err)
	}
	remove(two)
	_, limited := agent(t, a, d, "z", 0)
	var got []string
	for opt := (api.ListOptions{Deleted: true, Limit: 1}); ; {
		page, err := limited.List(bg, opt)
		if err != nil || len(got) > 5 || strings.Contains(page.Cursor, "layoffs") {
			t.Fatalf("%+v %v", page, err)
		}
		for _, e := range page.Entries {
			got = append(got, e.ID)
		}
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			break
		}
	}
	if !slices.Equal(got, []string{one.ID, two.ID}) {
		t.Fatal(got)
	}
}

func TestVerifyDuringAPurge(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	many(t, d, "a", 3)
	save(t, d, "big", 0, send(t, d, noise(100<<10)))
	info, _ := d.Info(bg)
	if err := a.DeleteDrive(bg, info.ID); err != nil {
		t.Fatal(err)
	}
	// As a backup finds it that is made while a purge runs.
	if err := s.write(bg, func(x *txn) error {
		for _, text := range []string{`UPDATE drives SET deleted = 1`, `DELETE FROM changes WHERE seq = 1`, `DELETE FROM commits`, `DELETE FROM uses`} {
			if err := x.exec(text); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sound(t, s)
}

// Someone's access changes before the first event was read, on a server where nothing was saved yet.
func TestWatchAfterAccessChanged(t *testing.T) {
	dir := t.TempDir()
	s, a, d := owned(t, dir, nil)
	save(t, d, "a", 0, text("x"))
	info, _ := d.Info(bg)
	s.Close()
	s = open(t, dir)
	defer s.Close()
	d, err := (&Account{s: s, token: a.token}).Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	seqs, err := d.Watch(bg, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.hub.accessChanged()
	time.Sleep(200 * time.Millisecond)
	select {
	case seq := <-seqs:
		if seq != 1 {
			t.Fatal(seq)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the commit was never shown")
	}
}
