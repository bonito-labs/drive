package vfs

import (
	"bytes"
	"context"
	"maps"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

const (
	sendAll   = iota
	loseReply // the next commit arrives, its answer does not, and the line is cut
	loseSend  // the next commit does not arrive, and the line is cut
)

// unsure is a line where a mount cannot tell what became of a commit.
type unsure struct {
	api.Drive
	fault  atomic.Int32
	forget atomic.Bool // the next request gets through with a key the server does not know
	cut    func()
	lost   atomic.Pointer[api.CommitRequest] // the original request
	retry  atomic.Pointer[api.CommitRequest] // the first request after reconnect
	first  atomic.Pointer[api.OpResult]      // the first answer that came through
}

func (d *unsure) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	switch d.fault.Swap(sendAll) {
	case loseReply:
		if _, err := d.Drive.Commit(ctx, req); err != nil {
			return api.CommitResult{}, err
		}
		fallthrough
	case loseSend:
		d.lost.Store(&req)
		d.cut()
		return api.CommitResult{}, errDown
	}
	// Record what the mount sent before simulating a forgotten key.
	sent := req
	d.retry.CompareAndSwap(nil, &sent)
	if d.forget.Swap(false) {
		req.Key = api.NewKey()
	}
	res, err := d.Drive.Commit(ctx, req)
	if err == nil {
		d.first.CompareAndSwap(nil, &res.Results[0])
	}
	return res, err
}

// A running mount retries a new file when no answer came, or just asks
// about it if the file is gone. A change here before the answer must not
// reach an identical file someone else made meanwhile.
func TestSameCreateAfterReconnect(t *testing.T) {
	t.Parallel()
	const one, two = "first\n", "first\nsecond\n"
	for _, by := range []struct {
		name          string
		fault         int32
		forget        bool
		unknown       bool // the mount cannot tell which account it has
		other         bool // makes the same file while the line is cut
		label, sessID string
		answer        api.Outcome
	}{
		{name: "reply lost", fault: loseReply, answer: api.Applied},
		{name: "reply lost, key forgotten", fault: loseReply, forget: true, answer: api.Unchanged},
		{name: "reply lost, account unknown", fault: loseReply, unknown: true, answer: api.Applied},
		{name: "not sent, nobody else", fault: loseSend, answer: api.Applied},
		{name: "not sent, other session", fault: loseSend, other: true, label: "laptop", sessID: "two", answer: api.Unchanged},
		{name: "not sent, other computer", fault: loseSend, other: true, label: "desktop", sessID: "one", answer: api.Unchanged},
	} {
		for _, then := range []string{"nothing", "edit after", "edit and back", "edit", "replace", "rename", "delete"} {
			t.Run(by.name+"/"+then, func(t *testing.T) {
				t.Parallel()
				try := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				s, err := store.Open(t.TempDir(), store.Options{})
				try(err)
				t.Cleanup(func() { s.Close() })
				signed, err := s.Setup(bg, "Ada", "laptop")
				try(err)
				boss, err := s.Account(signed.Secret, "")
				try(err)
				info, err := boss.CreateDrive(bg, "team")
				try(err)
				all, err := boss.Open(bg, info.ID)
				try(err)
				other := all
				if by.label == "desktop" {
					made, err := boss.CreateToken(bg, api.TokenRequest{Label: by.label, Kind: api.DeviceToken})
					try(err)
					a, err := s.Account(made.Secret, "")
					try(err)
					other, err = a.Open(bg, info.ID)
					try(err)
				}

				line := &unsure{Drive: all}
				r := &rig{t: t, name: "ada", dir: filepath.Join(t.TempDir(), "ada"), drive: &flaky{name: "ada", Drive: line}}
				// Keep the failed call in flight through the offline changes.
				// Otherwise a retry chosen before a replacement can reach
				// the drive after reconnect, while still carrying the old put.
				offline, reconnect := context.WithCancel(t.Context())
				defer reconnect()
				line.cut = func() {
					r.drive.down.Store(true)
					<-offline.Done()
				}
				r.fs, err = Open(bg, Options{Drive: r.drive, Dir: r.dir, Session: "one", Own: func(a api.Actor) bool { return !by.unknown && a.Label == "laptop" }})
				try(err)
				t.Cleanup(func() { r.fs.Close() })
				line.fault.Store(by.fault)
				r.do(r.save("new.txt", one))
				r.waitFor("the first save to go out", r.drive.down.Load)
				if by.other {
					_, err := other.Commit(bg, api.CommitRequest{Key: api.NewKey(), Session: by.sessID, Ops: []api.Op{{
						Kind: api.OpPut, Path: "new.txt", Content: &api.Content{Size: int64(len(one)), Inline: []byte(one)}}}})
					try(err)
				}

				want := map[string]string{"new.txt": two}
				switch then {
				case "nothing":
					want["new.txt"] = one
				case "edit and back":
					r.do(r.save("new.txt", two))
					r.do(r.save("new.txt", one))
					want["new.txt"] = one
				case "edit":
					r.do(r.save("new.txt", two))
				case "replace":
					r.do(r.save("new.txt.tmp", two))
					r.do(r.move("new.txt.tmp", "new.txt"))
				case "rename":
					r.do(r.move("new.txt", "mine.txt"))
					want = map[string]string{"mine.txt": one}
				case "delete":
					r.do(r.remove("new.txt"))
					want = map[string]string{}
				}
				before, err := all.Stat(bg, "new.txt")
				if by.other || by.fault == loseReply {
					try(err)
				} else if api.CodeOf(err) != api.CodeNotFound {
					t.Fatalf("expected no file before reconnect, got %+v, %v", before, err)
				}
				line.forget.Store(by.forget)
				r.drive.partition(false)
				reconnect()
				r.flush()
				r.waitFor("the news", r.fs.current.Load)
				if then == "edit after" {
					r.do(r.save("new.txt", two))
					r.flush()
				}
				wantAnswer := by.answer
				if then == "delete" || then == "replace" {
					// The removed file must never be uploaded again. A second
					// lookup can still find a reply missed by the first one.
					lost, q := line.lost.Load(), line.retry.Load()
					if lost == nil || q == nil || q.AnswerFor == nil || len(q.Ops) != 0 || q.WithdrawIf != nil {
						t.Fatal("expected a lookup of the removed file")
					}
					hash, err := lost.RequestHash()
					try(err)
					if q.Key != lost.Key || !bytes.Equal(q.AnswerFor, hash[:]) {
						t.Fatal("lookup did not match the original create")
					}
					switch {
					case by.fault == loseReply:
						wantAnswer = api.Applied
					case then == "delete":
						wantAnswer = "" // no save to answer
					case by.other:
						wantAnswer = api.Copied // first successful save is the replacement
					}
				}
				var answer api.Outcome
				if got := line.first.Load(); got != nil {
					answer = got.Outcome
				}
				if answer != wantAnswer {
					t.Fatalf("first answer: %q, want %q", answer, wantAnswer)
				}

				got, ids := map[string]string{}, map[string]string{}
				page, err := all.List(bg, api.ListOptions{Recursive: true})
				try(err)
				for _, e := range page.Entries {
					if by.other && then != "edit after" && e.Path == "new.txt" &&
						(e.Rev != before.Rev || e.CID != before.CID || e.Actor != before.Actor) {
						t.Errorf("peer file was %+v, now %+v", before, e)
					}
					if then == "replace" {
						ino, err := r.walk(e.Path)
						try(err)
						r.fs.mu.Lock()
						n := r.fs.nodes[ino]
						bound := n != nil && n == r.fs.byID[e.ID] && n.ID == e.ID && n.RRev == e.Rev && n.RCID == e.CID
						r.fs.mu.Unlock()
						if !bound {
							t.Errorf("%s is not bound to %s at revision %d", e.Path, e.ID, e.Rev)
						}
					}
					m, err := all.Manifest(bg, e.ID, 0)
					try(err)
					text := map[string]string{api.HashBlock([]byte(one)): one, api.HashBlock([]byte(two)): two}[m.Blocks[0]]
					got[e.Path], ids[e.Path] = text, e.ID
				}
				if by.other && then != "edit after" {
					want["new.txt"] = one
					if then == "edit" || then == "replace" {
						for p := range got {
							if strings.HasPrefix(p, "new (conflict") {
								want[p] = two
							}
						}
						if len(want) != 2 {
							t.Error("the edit went into a file that someone else made")
						}
					}
				}
				equal(t, "server", got, want)
				if tree := r.tree(); !maps.Equal(tree, want) {
					t.Errorf("mount: %q, want %q", tree, want)
				}
				id := ids["new.txt"]
				if by.other && then == "replace" {
					saved := line.first.Load().Copy
					if saved == nil || saved.ID == id || saved.CopyOf != id || ids[saved.Path] != saved.ID {
						t.Error("the replacement lost its conflict copy identity")
					}
				}
				if then == "rename" && !by.other {
					id = ids["mine.txt"]
				}
				if before.ID != "" && id != before.ID && (by.other || then != "delete") {
					t.Errorf("the file that was there is %s, now %s", before.ID, id)
				}
			})
		}
	}
}
