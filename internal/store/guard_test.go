package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// person is the account and drive of someone with a new server.
func person(t *testing.T, s *Store) (*Account, api.Drive) {
	t.Helper()
	made, err := s.Setup(bg, "Olive", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Account(made.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := a.CreateDrive(bg, "team")
	if err != nil {
		t.Fatal(err)
	}
	return a, openAs(t, s, made.Secret, info.ID)
}

func putFile(t *testing.T, d api.Drive, p, text string, base int64) api.Entry {
	t.Helper()
	return apply(t, d, api.Op{Kind: api.OpPut, Path: p, Base: base, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
}

func TestNewFilesStayTheMakersForAnHour(t *testing.T) {
	t.Parallel()
	var later atomic.Int64
	s := open(t, t.TempDir())
	t.Cleanup(func() { s.Close() })
	s.now = func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	a, d := person(t, s)
	made, err := a.CreateToken(bg, api.TokenRequest{Label: "agent", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	agent := openAs(t, s, made.Secret, d.(*Drive).id)
	var ops []api.Op
	for i := range 30 {
		text := fmt.Sprint(i)
		ops = append(ops, api.Op{Kind: api.OpPut, Path: "tmp/" + text, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
	}
	if err := commitOps(agent, ops...); err != nil {
		t.Fatal(err)
	}
	folder, err := d.Stat(bg, "tmp")
	if err != nil {
		t.Fatal(err)
	}
	later.Store(int64(madeLately + time.Minute))
	info, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	if err := commitOps(agent, api.Op{Kind: api.OpDelete, ID: folder.ID, Base: info.Seq}); api.CodeOf(err) != api.CodeHeld {
		t.Fatalf("deleting files made over an hour ago: %v", err)
	}
}

// The mounted folder, every agent that works in it and an import share the token
// of the computer. So what is new there can be a person's work of the last hour.
func TestADeviceDeletesFewOfItsNewFilesUnasked(t *testing.T) {
	t.Parallel()
	var later atomic.Int64
	s := open(t, t.TempDir())
	t.Cleanup(func() { s.Close() })
	s.now = func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	a, d := person(t, s)
	fill := func(d api.Drive, folder string, n int) {
		t.Helper()
		var ops []api.Op
		for i := range n {
			text := fmt.Sprint(folder, i)
			ops = append(ops, api.Op{Kind: api.OpPut, Path: folder + "/" + text, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
		}
		if err := commitOps(d, ops...); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(d api.Drive, folder string) error {
		t.Helper()
		e, err := d.Stat(bg, folder)
		if err != nil {
			t.Fatal(err)
		}
		info, err := d.Info(bg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardHold, Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: info.Seq}}})
		return err
	}
	for _, folder := range []struct {
		name  string
		files int
	}{{"one", 120}, {"two", 80}, {"three", 30}} {
		fill(d, folder.name, folder.files)
	}
	for _, folder := range []string{"one", "two"} {
		if err := remove(d, folder); err != nil {
			t.Fatalf("%s, within the first 200: %v", folder, err)
		}
	}
	if err := remove(d, "three"); api.CodeOf(err) != api.CodeHeld {
		t.Fatalf("30 more after 200: %v", err)
	}
	later.Store(int64(madeLately + time.Minute))
	fill(d, "new", 200)
	if err := remove(d, "new"); err != nil {
		t.Fatalf("200 new files an hour later: %v", err)
	}
	made, err := a.CreateToken(bg, api.TokenRequest{Label: "agent", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	agent := openAs(t, s, made.Secret, d.(*Drive).id)
	fill(agent, "scratch", 250)
	if err := remove(agent, "scratch"); err != nil {
		t.Fatalf("an agent's own new files: %v", err)
	}
}

func TestOneLargeDeleteOfNewFilesAsks(t *testing.T) {
	t.Parallel()
	_, d := person(t, fresh(t))
	var ops []api.Op
	for i := range ownDeletes + 1 {
		text := fmt.Sprint(i)
		ops = append(ops, api.Op{Kind: api.OpPut, Path: "new/" + text, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
	}
	if err := commitOps(d, ops...); err != nil {
		t.Fatal(err)
	}
	folder, err := d.Stat(bg, "new")
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardHold, Ops: []api.Op{{Kind: api.OpDelete, ID: folder.ID, Base: folder.Rev}}})
	if api.CodeOf(err) != api.CodeHeld {
		t.Fatalf("deleting 201 new files at once: %v", err)
	}
}

func TestAHoldCountsAllThatAYesDeletes(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	a, d := person(t, s)
	made, err := a.CreateToken(bg, api.TokenRequest{Label: "agent", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	agent := openAs(t, s, made.Secret, d.(*Drive).id)
	for _, by := range []struct {
		drive api.Drive
		name  string
		files int
	}{{d, "ours", 30}, {agent, "its", 50}} {
		var ops []api.Op
		for i := range by.files {
			text := fmt.Sprint(by.name, i)
			ops = append(ops, api.Op{Kind: api.OpPut, Path: "a/" + text, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
		}
		if err := commitOps(by.drive, ops...); err != nil {
			t.Fatal(err)
		}
	}
	folder, err := d.Stat(bg, "a")
	if err != nil {
		t.Fatal(err)
	}
	info, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	err = commitOps(agent, api.Op{Kind: api.OpDelete, ID: folder.ID, Base: info.Seq})
	if api.CodeOf(err) != api.CodeHeld || !strings.Contains(err.Error(), "80 files") {
		t.Fatalf("the agent is told: %v", err)
	}
	holds, err := d.Holds(bg)
	if err != nil {
		t.Fatal(err)
	}
	if len(holds) != 1 || holds[0].Files != 80 {
		t.Fatalf("the list says %+v", holds)
	}
}

// A drive from before repositories were refused keeps them, and can get rid of them.
func TestStoredRepositoriesCanBeReadAndRemoved(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	_, d := person(t, s)
	config := putFile(t, d, "a/dotgit/config", "x", 0)
	other := putFile(t, d, "a/dotgit/other", "y", 0)
	folder, err := d.Stat(bg, "a/dotgit")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.write(bg, func(x *txn) error {
		if err := x.exec(`UPDATE changes SET name = '.git', fold = ? WHERE id = ?`, names.Fold(".git"), folder.ID); err != nil {
			return err
		}
		return x.exec(`UPDATE changes SET path = replace(path, 'dotgit', '.git')`)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(bg, "a/.git/config"); err != nil {
		t.Fatalf("read: %v", err)
	}
	text := &api.Content{Size: 1, Inline: []byte("z")}
	if err := commitOps(d, api.Op{Kind: api.OpPut, Path: "a/.git/config", Base: config.Rev, Content: text}); api.CodeOf(err) != api.CodeBadName {
		t.Fatalf("writing over a stored config: %v", err)
	}
	apply(t, d, api.Op{Kind: api.OpMove, ID: config.ID, Base: config.Rev, To: "a/out"})
	apply(t, d, api.Op{Kind: api.OpDelete, ID: other.ID, Base: other.Rev})
	moved, err := d.Stat(bg, "a/.git")
	if err != nil {
		t.Fatal(err)
	}
	apply(t, d, api.Op{Kind: api.OpMove, ID: folder.ID, Base: moved.Rev, To: "a/old-git"})
}

func TestBehindCountsCommitsAfterTheNumbersJump(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	a, d := person(t, s)
	putFile(t, d, "a.txt", "1", 0)
	draft, err := a.CreateDraft(bg, d.(*Drive).id, api.DraftRequest{Name: "try"})
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, d, "b.txt", "2", 0)
	putFile(t, d, "c.txt", "3", 0)
	if err := s.write(bg, func(x *txn) error { return jump(x.conn) }); err != nil {
		t.Fatal(err)
	}
	behind := func() int64 {
		t.Helper()
		list, err := a.Drafts(bg, d.(*Drive).id)
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		return list[0].Behind
	}
	if got := behind(); got != 2 {
		t.Fatalf("behind by %d, want 2", got)
	}
	if _, err := a.UpdateDraft(bg, draft.ID); err != nil {
		t.Fatal(err)
	}
	if got := behind(); got != 0 {
		t.Fatalf("behind by %d after an update", got)
	}
}

func TestRestoreEndsAccess(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	a, d := person(t, s)
	putFile(t, d, "a.txt", "1", 0)
	agent, err := a.CreateToken(bg, api.TokenRequest{Label: "agent", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	device, err := a.CreateToken(bg, api.TokenRequest{Label: "phone", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	link := linkTo(t, d, api.LinkRequest{Path: "a.txt"})
	backup := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Backup(bg, backup, false); err != nil {
		t.Fatal(err)
	}
	if at, err := BackupTime(backup); err != nil || time.Since(at).Abs() > time.Minute {
		t.Fatal(at, err)
	}
	for _, c := range []struct {
		end                 Ending
		agent, device, link bool
	}{{EndNothing, true, true, true}, {EndTokens, false, true, false}, {EndAll, false, false, false}} {
		dir := filepath.Join(t.TempDir(), "restored")
		if _, err := Restore(bg, backup, dir, RestoreOptions{End: c.end}); err != nil {
			t.Fatal(err)
		}
		again := open(t, dir)
		works := func(secret string) bool {
			a, err := again.Account(secret, "")
			if err == nil {
				_, err = a.Open(bg, d.(*Drive).id)
			}
			return err == nil
		}
		_, gone := again.Linked(bg, secretOf(link))
		if got := []bool{works(agent.Secret), works(device.Secret), gone == nil}; got[0] != c.agent || got[1] != c.device || got[2] != c.link {
			t.Errorf("ending %d: agent, device and link work %v", c.end, got)
		}
		again.Close()
	}
}

func TestDraftLinksAreListedAndRevoked(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	a, d := person(t, s)
	putFile(t, d, "a.txt", "1", 0)
	draft, err := a.CreateDraft(bg, d.(*Drive).id, api.DraftRequest{Name: "try"})
	if err != nil {
		t.Fatal(err)
	}
	in, err := a.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, in, "new.txt", "2", 0)
	link := linkTo(t, in, api.LinkRequest{Path: "new.txt"})
	list, err := d.(api.Links).Links(bg)
	if err != nil || len(list) != 1 || list[0].Path != "new.txt" || list[0].Drive != draft.ID {
		t.Fatalf("the drive lists %+v, %v", list, err)
	}
	other, err := a.CreateToken(bg, api.TokenRequest{Label: "other", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	theirs := openAs(t, s, other.Secret, d.(*Drive).id).(api.Links)
	if list, err := theirs.Links(bg); err != nil || len(list) != 0 {
		t.Fatalf("an agent sees %+v, %v", list, err)
	}
	if err := theirs.RevokeLink(bg, link.ID); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("an agent revokes it: %v", err)
	}
	if err := d.(api.Links).RevokeLink(bg, link.ID); err != nil {
		t.Fatal(err)
	}
}
