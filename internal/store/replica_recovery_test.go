package store

import (
	"errors"
	"maps"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func reopenReplica(t *testing.T, r *Replica) *Replica {
	t.Helper()
	must(t, r.Close())
	return replica(t, r.dir, ReplicaOptions{})
}

func TestReplicaResumesInsideBlock(t *testing.T) {
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	l.settle(r)
	before := r.State()

	// Either block may arrive first. Make both larger than the wire buffer
	// so an in-flight write cannot complete the second one before the cut.
	for _, name := range []string{"a.bin", "b.bin"} {
		save(t, l.d, name, 0, send(t, l.d, noise(256<<10)))
	}
	cut := never()
	blocks := 0
	r.step = func(name string) error {
		if name == "block" {
			blocks++
			if blocks == 1 {
				cut.mu.Lock()
				cut.bytes = 32 << 10
				cut.mu.Unlock()
			}
		}
		return nil
	}
	k := connect(t, l.s, r, cut, quick)
	defer k.cancel()
	if sent, received := k.wait(); sent == nil || received == nil || k.copy.State().Rounds != 0 {
		t.Fatalf("interrupted copy: send %v, receive %v, state %+v", sent, received, k.copy.State())
	}
	frame := cut.half[0]
	if blocks != 1 || cut.bytes != 0 || len(frame.head) == 0 || frame.head[0] != mBlock || frame.rest == 0 {
		t.Fatalf("expected a cut inside the second block, got %d blocks, frame %+v", blocks, frame)
	}
	r = reopenReplica(t, r)
	if got := r.State(); !got.Whole || got.Count != before.Count || got.Epoch != before.Epoch {
		t.Fatalf("interrupted round changed the last good copy: before %+v, reopened %+v", before, got)
	}
	l.same(r.dir)

	// Only the incomplete block should be sent again.
	resumed := 0
	r.step = func(name string) error {
		if name == "block" {
			resumed++
		}
		return nil
	}
	l.settle(r)
	if got := r.State(); resumed != 1 || got.Count <= before.Count || got.Missing != 0 {
		t.Fatalf("recovery: got %+v and %d blocks, want one block", got, resumed)
	}
}

func TestReplicaInterruptedReplay(t *testing.T) {
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	l.settle(r)
	base := r.State()
	data := noise(api.MaxInline + 1)
	first := save(t, l.d, "replay.bin", 0, send(t, l.d, data))
	stop := errors.New("interrupted apply")
	stopAt := func(step string, n int) func(string) error {
		return func(name string) error {
			if name == step {
				n--
				if n == 0 {
					return stop
				}
			}
			return nil
		}
	}
	r.step = stopAt("write", 3)
	k := connect(t, l.s, r, nil, quick)
	defer k.cancel()
	if sent, received := k.wait(); !errors.Is(received, stop) || k.copy.State().Rounds != 0 {
		t.Fatalf("partial round: sent %v, received %v, copy %+v", sent, received, k.copy.State())
	}
	count := l.counted()
	r = reopenReplica(t, r)
	if got := r.State(); got != base || count <= base.Count {
		t.Fatalf("partial apply: got %+v, want %+v, leader count %d", got, base, count)
	}

	// The leader advances while disconnected. A second partial replay still
	// cannot publish the sealed round, let alone the newer revision.
	save(t, l.d, first.Path, first.Rev, text("newer"))
	r.step = stopAt("write", 5)
	if err := r.replay(); !errors.Is(err, stop) {
		t.Fatalf("replay did not reach the fifth page: %v", err)
	}
	r = reopenReplica(t, r)
	if got := r.State(); got != base {
		t.Fatalf("partial replay: got %+v, want %+v", got, base)
	}

	// Crash after publishing the sealed state but before removing its log.
	r.step = stopAt("state-written", 1)
	if err := r.replay(); !errors.Is(err, stop) {
		t.Fatalf("replay did not reach state-written: %v", err)
	}
	r = reopenReplica(t, r)
	check := func(log bool) {
		t.Helper()
		if found, err := there(r.path(applyFile)); err != nil || found != log {
			t.Fatalf("apply.log present = %t, want %t: %v", found, log, err)
		}
		if got := r.State(); !got.Whole || got.Count != count || got.Missing != 0 {
			t.Fatalf("want whole replica at count %d, got %+v", count, got)
		}
		s, err := Attach(sidelong(t, r.dir), Options{})
		must(t, err)
		defer s.Close()
		sound(t, s)
		d, err := (&Account{s: s, token: l.a.token}).Open(bg, "Work")
		must(t, err)
		if info, err := d.Info(bg); err != nil || info.Seq != first.Rev {
			t.Fatalf("replayed revision %d, want %d: %v", info.Seq, first.Rev, err)
		}
		reads(t, d, first.ID, 0, data)
	}
	check(true)
	must(t, r.replay())
	check(false)
	l.settle(r)
}

func promoteCopy(t *testing.T, l *leader, r *Replica) (*Store, api.Drive) {
	t.Helper()
	must(t, l.s.Close())
	must(t, r.TakeOver(bg, Settings{}))
	return checkLed(t, r.dir, l.secret, l.acked)
}

func TestReplicaRecoversDeletedBlocks(t *testing.T) {
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	note := []byte("original note\n")
	small := save(t, l.d, "note.txt", 0, send(t, l.d, note))
	l.settle(r)

	// The copy saw the note alive. It must fetch the binary's block even
	// though the binary is already in the trash when the copy reconnects.
	data := noise(api.MaxInline + 1)
	large := save(t, l.d, "data.bin", 0, send(t, l.d, data))
	deleted, err := l.d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpDelete, ID: small.ID, Base: small.Rev},
		{Kind: api.OpDelete, ID: large.ID, Base: large.Rev},
	}})
	must(t, err)
	l.settle(r)
	s, d := promoteCopy(t, l, r)
	for _, file := range []struct {
		original api.Entry
		data     []byte
	}{{small, note}, {large, data}} {
		e := file.original
		trash, err := d.List(bg, api.ListOptions{Deleted: true, Gone: e.Path})
		must(t, err)
		if len(trash.Gone) != 1 || trash.Gone[0].Seq != deleted.Seq || trash.Gone[0].Entry.ID != e.ID {
			t.Fatalf("deletion of %s at %d: %+v", e.Path, deleted.Seq, trash.Gone)
		}
		reads(t, d, e.ID, e.Rev, file.data)
		apply(t, d, api.Op{Kind: api.OpRestore, ID: e.ID, Base: deleted.Seq})
		if live := entry(t, d, e.Path); live.ID != e.ID || live.CID != e.CID || live.Rev <= deleted.Seq {
			t.Fatalf("restored %+v, want original %+v at a new revision", live, e)
		}
		reads(t, d, e.ID, 0, file.data)
	}
	if trash := listed(t, d, api.ListOptions{Deleted: true}); len(trash) != 0 {
		t.Fatalf("trash after recovery: %+v", trash)
	}
	sound(t, s)
}

func TestReplicaAndBackupOfEmptyFolders(t *testing.T) {
	l := lead(t)
	empty := apply(t, l.d, api.Op{Kind: api.OpMkdir, Path: "empty"})
	tree := apply(t, l.d, api.Op{Kind: api.OpMkdir, Path: "tree"})
	branch := apply(t, l.d, api.Op{Kind: api.OpMkdir, Path: "tree/branch"})
	leaf := apply(t, l.d, api.Op{Kind: api.OpMkdir, Path: "tree/branch/leaf"})
	spare := apply(t, l.d, api.Op{Kind: api.OpMkdir, Path: "tree/spare"})
	backup := t.TempDir()
	first, err := restored(t, l.s, l.a, backup).Open(bg, "Work")
	must(t, err)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	l.settle(r)
	count := r.State().Count

	// Only folder metadata changes in the incremental copy.
	apply(t, l.d, api.Op{Kind: api.OpDelete, ID: spare.ID, Base: spare.Rev})
	apply(t, l.d, api.Op{Kind: api.OpMove, ID: branch.ID, Base: branch.Rev, To: "empty/branch"})
	added := apply(t, l.d, api.Op{Kind: api.OpMkdir, Path: "new/nested"})
	l.settle(r)
	if got := r.State().Count; got <= count {
		t.Fatalf("folder edits did not advance the replica count from %d, got %d", count, got)
	}
	next, err := restored(t, l.s, l.a, backup).Open(bg, "Work")
	must(t, err)
	_, copied := promoteCopy(t, l, r)
	check := func(d api.Drive, want map[string]string, leaves ...string) {
		t.Helper()
		got := map[string]string{}
		for _, e := range listing(t, d, 0) {
			if e.Kind == api.Folder {
				got[e.Path] = e.ID
			}
		}
		if !maps.Equal(got, want) {
			t.Fatalf("folder IDs by path: got %v, want %v", got, want)
		}
		for _, folder := range leaves {
			page, err := d.List(bg, api.ListOptions{Folder: folder})
			if err != nil || len(page.Entries) != 0 || page.Cursor != "" {
				t.Errorf("expected %q to be empty, got %+v, err %v", folder, page, err)
			}
		}
	}
	check(first, map[string]string{
		"empty": empty.ID, "tree": tree.ID, "tree/branch": branch.ID,
		"tree/branch/leaf": leaf.ID, "tree/spare": spare.ID,
	}, "empty", "tree/branch/leaf", "tree/spare")
	for _, d := range []api.Drive{next, copied} {
		check(d, map[string]string{
			"empty": empty.ID, "tree": tree.ID, "empty/branch": branch.ID,
			"empty/branch/leaf": leaf.ID, "new": added.Parent, "new/nested": added.ID,
		}, "tree", "empty/branch/leaf", "new/nested")
	}
}

func TestBackupAfterReplicaRestart(t *testing.T) {
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	restart := func() {
		t.Helper()
		l.settle(r)
		before := r.State()
		r = reopenReplica(t, r)
		if after := r.State(); after != before {
			t.Fatalf("replica state changed on restart: before %+v, after %+v", before, after)
		}
		l.identical(r)
	}

	v1, v2, v3 := noise(96<<10), noise(112<<10), noise(128<<10)
	first := save(t, l.d, "restart.bin", 0, send(t, l.d, v1))
	restart()
	second := save(t, l.d, first.Path, first.Rev, send(t, l.d, v2))
	restart()
	s, d := promoteCopy(t, l, r)
	dir := t.TempDir()
	base, err := s.Backup(bg, dir, false)
	must(t, err)
	empty := save(t, d, first.Path, second.Rev, text(""))
	last := save(t, d, first.Path, empty.Rev, send(t, d, v3))
	delta, err := s.Backup(bg, dir, true)
	if err != nil || delta.Blocks != base.Blocks+1 || delta.Copied != 1 || delta.Bytes != int64(len(v3)) {
		t.Fatalf("incremental backup: base %+v, delta %+v, %v", base, delta, err)
	}
	after := save(t, d, first.Path, last.Rev, text("after backup"))
	must(t, s.Close())

	recovery := t.TempDir()
	if lost, err := Restore(bg, dir, recovery, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal(lost, err)
	}
	back, work := checkLed(t, recovery, l.secret, l.acked)
	if _, err := work.Manifest(bg, first.ID, after.Rev); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("post-backup revision", err)
	}
	history := pastOf(t, work, api.HistoryOptions{ID: first.ID, Limit: 2})
	if len(history) != 4 {
		t.Fatalf("restored %d revisions, want 4", len(history))
	}
	var prev int64
	for i, e := range []api.Entry{first, second, empty, last} {
		if got := history[len(history)-1-i]; got.Entry != e || got.PrevRev != prev {
			t.Fatalf("history at %d: %+v, want %+v after %d", e.Rev, got, e, prev)
		}
		prev = e.Rev
	}
	// Recover the original block as a new head, retaining every later revision.
	apply(t, work, api.Op{Kind: api.OpRestore, ID: first.ID, Base: last.Rev, RestoreRev: first.Rev})
	must(t, back.Close())
	_, reopened := checkLed(t, recovery, l.secret, l.acked)
	reads(t, reopened, first.ID, 0, v1)
	reads(t, reopened, first.ID, first.Rev, v1)
	reads(t, reopened, first.ID, second.Rev, v2)
	reads(t, reopened, first.ID, empty.Rev, nil)
	reads(t, reopened, first.ID, last.Rev, v3)
}
