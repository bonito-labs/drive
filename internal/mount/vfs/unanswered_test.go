package vfs

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// lossy loses the answers to commits, or the commits, until it is told to stop.
type lossy struct {
	api.Drive
	takes      bool         // the commits arrive
	lose       atomic.Int64 // how many more
	first      func()       // called before the first of them
	asked      atomic.Pointer[api.CommitRequest]
	keys       atomic.Int64 // commits sent with the key of the first lost one
	lookupOnly bool
	replayed   atomic.Bool
}

func (d *lossy) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if was := d.asked.Load(); was != nil && was.Key == req.Key {
		d.keys.Add(1)
		if d.lookupOnly && (req.AnswerFor == nil || len(req.Ops) != 0) {
			d.replayed.Store(true)
		}
	}
	if d.lose.Add(-1) < 0 {
		return d.Drive.Commit(ctx, req)
	}
	if d.asked.Load() == nil && d.first != nil {
		d.first()
	}
	if d.takes {
		d.Drive.Commit(ctx, req)
	}
	d.asked.CompareAndSwap(nil, &req)
	return api.CommitResult{}, errDown
}

// What a commit made is deleted here before its answer comes, and the mount ends.
func TestDeleteOutlivesLostAnswer(t *testing.T) {
	t.Parallel()
	ada, bob := actor("ada"), actor("bob")
	box := api.Op{Kind: api.OpMkdir, Path: "box"}
	mine := map[string]string{"box/": "", "box/new.txt": "first\n"}
	put := func(path, text string, base int64) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Base: base, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	}
	edit := func(set string, args ...any) func(*testing.T, *sql.DB) {
		return func(t *testing.T, db *sql.DB) {
			if _, err := db.Exec(set, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name    string
		arrived bool
		before  []api.Op // made by bob while the mount is offline and has not seen it
		after   []api.Op // made by bob once the first commit was lost
		keep    bool     // the folder is not deleted
		again   string   // made anew here with this text
		crash   bool
		lose    int64 // more answers after the restart
		journal func(*testing.T, *sql.DB)
		silent  bool // the key is not sent again
		want    map[string]string
	}{
		{name: "arrived", arrived: true},
		{name: "arrived, crash", arrived: true, crash: true},
		{name: "arrived, one more answer lost", arrived: true, lose: 1},
		{name: "arrived, two more answers lost", arrived: true, lose: 2},
		{name: "arrived, only the file deleted", arrived: true, keep: true, want: map[string]string{"box/": ""}},
		{name: "arrived, made anew", arrived: true, again: "second\n", want: map[string]string{"box/": "", "box/new.txt": "second\n"}},
		{name: "arrived, edited by bob", arrived: true, after: []api.Op{put("box/new.txt", "bob\n", -1)}, want: map[string]string{"box/": "", "box/new.txt": "bob\n"}},
		{name: "arrived, file moved out by bob", arrived: true, after: []api.Op{{Kind: api.OpMove, Path: "box/new.txt", Base: -1, To: "outside.txt"}}, want: map[string]string{"outside.txt": "first\n"}},
		{name: "arrived, folder renamed by bob", arrived: true, after: []api.Op{{Kind: api.OpMove, Path: "box", Base: -1, To: "Box"}}, want: map[string]string{"Box/": "", "Box/new.txt": "first\n"}},
		{name: "arrived, only the file deleted and its parent renamed", arrived: true, keep: true, after: []api.Op{{Kind: api.OpMove, Path: "box", Base: -1, To: "other"}}, want: map[string]string{"other/": "", "other/new.txt": "first\n"}},
		{name: "arrived, file added by bob", arrived: true, after: []api.Op{put("box/bob.txt", "bob\n", 0)}, want: map[string]string{"box/": "", "box/bob.txt": "bob\n"}},
		{name: "arrived, file moved in by bob", arrived: true, before: []api.Op{put("bob.txt", "bob\n", 0)}, after: []api.Op{{Kind: api.OpMove, Path: "bob.txt", Base: -1, To: "box/bob.txt"}}, want: map[string]string{"box/": "", "box/bob.txt": "bob\n"}},
		{name: "arrived in the folder of bob", arrived: true, before: []api.Op{box}, want: map[string]string{"box/": ""}},
		{name: "arrived beside the same file of bob", arrived: true, before: []api.Op{box, put("box/new.txt", "first\n", 0)}, want: map[string]string{"box/": "", "box/new.txt": "first\n"}},
		{name: "never arrived"},
		{name: "never arrived, crash", crash: true},
		{name: "never arrived, same made by bob", after: []api.Op{box, put("box/new.txt", "first\n", 0)}, want: map[string]string{"box/": "", "box/new.txt": "first\n"}},
		{name: "never arrived, made anew", again: "second\n", want: map[string]string{"box/": "", "box/new.txt": "second\n"}},
		// Without proof what was made stays.
		{name: "old journal", arrived: true, journal: edit(`DELETE FROM meta WHERE key LIKE 'unanswered%'`), silent: true, want: mine},
		{name: "half a record", arrived: true, journal: edit(`UPDATE meta SET value = '{"key":' WHERE key = 'unanswered'`), silent: true, want: mine},
		{name: "damaged record", arrived: true, journal: edit(`UPDATE meta SET value = json_set(value, '$.gone[0].index', 7) WHERE key = 'unanswered'`), silent: true, want: mine},
		{name: "too old", arrived: true, journal: edit(`UPDATE meta SET value = json_set(value, '$.sent', ?) WHERE key = 'unanswered'`, time.Now().Add(-answerLife-time.Hour).UnixNano()), silent: true, want: mine},
		{name: "other request with the key", arrived: true, journal: edit(`UPDATE meta SET value = json_set(value, '$.hash', 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=') WHERE key = 'unanswered'`), want: mine},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := apitest.NewMem("team")
			line := &lossy{Drive: m.Open(apitest.Grant{Actor: ada}), takes: c.arrived}
			r := &rig{t: t, name: "ada", dir: filepath.Join(t.TempDir(), "ada"), drive: &flaky{name: "ada", Drive: line}}
			r.open()
			t.Cleanup(func() {
				if r.fs != nil {
					r.fs.Close()
				}
			})
			other := m.Open(apitest.Grant{Actor: bob})
			commit := func(ops []api.Op) {
				t.Helper()
				if len(ops) == 0 {
					return
				}
				for i := range ops {
					if ops[i].Base == -1 {
						e, err := other.Stat(bg, ops[i].Path)
						r.do(err)
						ops[i].Base = e.Rev
					}
				}
				_, err := other.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
				r.do(err)
			}

			// Make both changes due at once, before the pusher can send either.
			func() {
				r.fs.order.Lock()
				defer r.fs.order.Unlock()
				r.do(r.mkdir("box"))
				r.do(r.save("box/new.txt", "first\n"))
				ctx, cancel := context.WithCancel(bg)
				cancel()
				r.fs.Flush(ctx)
				line.first = func() { commit(c.before) }
				line.lose.Store(1 << 40)
			}()
			r.waitFor("the commit", func() bool { return line.asked.Load() != nil })
			if ops := line.asked.Load().Ops; len(ops) != 2 || ops[0].Kind != api.OpMkdir || ops[1].Kind != api.OpPut {
				t.Fatalf("sent %+v", ops)
			}
			commit(c.after)

			r.do(r.remove("box/new.txt"))
			lost := []string{"box/new.txt"}
			if !c.keep {
				r.do(r.fs.Rmdir(bg, fsys.Root, "box"))
				lost = []string{"box", "box/new.txt"}
			}
			if c.again != "" {
				r.do(r.mkdir("box"))
				r.do(r.save("box/new.txt", c.again))
			}
			ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
			if left := r.fs.Flush(ctx); left < len(lost) {
				t.Errorf("%d left to send", left)
			}
			cancel()
			status := r.fs.Status()
			for _, p := range lost {
				if status.Unsent < len(lost) || !slices.Contains(status.UnsentPaths, p) {
					t.Errorf("missing %q in status %+v", p, status)
				}
			}
			if c.crash {
				r.crash()
			} else {
				r.do(r.fs.Close())
			}
			waiting, err := Waiting(r.dir)
			r.do(err)
			for _, p := range lost {
				if !slices.Contains(waiting, p) {
					t.Errorf("%s is not among what waits: %q", p, waiting)
				}
			}
			db, err := sql.Open("sqlite", filepath.Join(r.dir, journalFile))
			r.do(err)
			var record string
			r.do(db.QueryRow(`SELECT value FROM meta WHERE key = ?`, unansweredKey).Scan(&record))
			if strings.Contains(record, base64.StdEncoding.EncodeToString([]byte("first\n"))) {
				t.Fatal("journal kept the deleted file contents")
			}
			if c.journal != nil {
				c.journal(t, db)
			}
			r.do(db.Close())

			info, err := other.Info(bg)
			r.do(err)
			line.keys.Store(0)
			line.lookupOnly = true
			line.takes = true
			line.lose.Store(c.lose)
			r.open()
			r.waitFor("the news", func() bool { return r.fs.Seq() >= info.Seq && r.fs.current.Load() })
			r.flush()

			want := c.want
			if want == nil {
				want = map[string]string{}
			}
			equal(t, "server", server(t, m), want)
			equal(t, "mount", r.tree(), want)
			if (line.keys.Load() == 0) != c.silent {
				t.Errorf("the key was sent %d times", line.keys.Load())
			}
			if line.replayed.Load() {
				t.Error("replayed a write to find out what had happened")
			}
			page, err := other.Changes(bg, 0, 0)
			r.do(err)
			if !c.arrived && c.again == "" && len(page.Changes) != len(c.after) {
				t.Errorf("asking left a trace: %+v", page.Changes)
			}
			for _, ch := range page.Changes {
				if ch.Kind == api.OpDelete && ch.Entry.Actor.Name != ada.Name {
					t.Errorf("deleted by %v", ch.Entry.Actor)
				}
			}
			for _, op := range append(slices.Clone(c.before), c.after...) {
				if op.Kind == api.OpMove {
					op.Path = op.To
				} else if op.Path == "bob.txt" {
					continue // moved into box by the following operation
				}
				if e, err := other.Stat(bg, op.Path); err != nil || e.Actor.Name != bob.Name {
					t.Errorf("%s of bob: %+v, %v", op.Path, e, err)
				}
			}
			r.do(r.fs.Close())
			if left, err := Waiting(r.dir); err != nil || len(left) > 0 {
				t.Errorf("still waiting: %q, %v", left, err)
			}
			r.open()
		})
	}
}

// Another version may have run in between and shown what the commit made. What is
// there now is no longer what was deleted.
func TestLateAnswerAfterItsNews(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	r := newRig(t, m, "ada")
	r.do(r.save("a.txt", "a\n"))
	r.flush()
	req := api.CommitRequest{Key: "lost", Ops: []api.Op{{Kind: api.OpMkdir, Path: "box"}}}
	drive := m.Open(apitest.Grant{Actor: actor("ada")})
	_, err := drive.Commit(bg, req)
	r.do(err)
	info, err := drive.Info(bg)
	r.do(err)
	r.waitFor("the news", func() bool { return r.fs.Seq() >= info.Seq })
	r.do(r.fs.Close())

	db, err := sql.Open("sqlite", filepath.Join(r.dir, journalFile))
	r.do(err)
	hash, err := req.RequestHash()
	r.do(err)
	data, _ := json.Marshal(unanswered{Key: req.Key, Hash: hash[:], Count: 1, Sent: time.Now().UnixNano(), Gone: []deletedCreate{{Path: "box", Folder: true}}})
	_, err = db.Exec(`INSERT OR REPLACE INTO meta VALUES (?, ?)`, unansweredKey, string(data))
	r.do(err)
	r.do(db.Close())
	r.open()
	r.flush()
	if _, err := drive.Stat(bg, "box"); err != nil {
		t.Errorf("box: %v", err)
	}
	if left, _ := r.fs.Left(); len(left) != 0 {
		t.Errorf("left: %q", left)
	}
}

// A replacement saved by rename uses the same pending create as an unlink.
// A move to a local-only name removes the drive file but keeps the local one.
func TestRemoveDuringFirstSave(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"two blocks", "replace by rename", "private name", "reused path", "other token", "restored drive", "late changes", "late listing"} {
		t.Run(c, func(t *testing.T) {
			t.Parallel()
			m := apitest.NewMem("team")
			line := &lossy{Drive: m.Open(apitest.Grant{Actor: actor("ada")}), takes: true}
			r := &rig{t: t, name: "ada", dir: filepath.Join(t.TempDir(), "ada"), drive: &flaky{name: "ada", Drive: line}}
			r.open()
			t.Cleanup(func() { r.fs.Close() })
			line.lose.Store(1 << 40)
			text := "first"
			if c == "two blocks" {
				text = strings.Repeat("a", api.BlockSize+17)
			}
			r.do(r.save("a", text))
			r.waitFor("the save", func() bool { return line.asked.Load() != nil })
			if c == "two blocks" && len(line.asked.Load().Ops[0].Content.Blocks) != 2 {
				t.Fatal("expected a two-block upload")
			}
			seen, err := line.Stat(bg, "a")
			r.do(err)
			local, remote := map[string]string{}, map[string]string{}
			switch c {
			case "replace by rename":
				r.do(r.save("temp", "second"))
				r.do(r.move("temp", "a"))
				local["a"], remote["a"] = "second", "second"
			case "private name":
				r.do(r.move("a", ".env"))
				local[".env"] = text
			default:
				r.do(r.remove("a"))
			}
			if c == "late changes" || c == "late listing" {
				// The sender has stopped. A reader waiting for its turn can
				// wake before cancellation reaches its own context.
				r.fs.cancel()
				r.fs.wg.Wait()
				read := r.fs.catchUp
				if c == "late listing" {
					read = r.fs.list
				}
				if err := read(bg); err != context.Canceled {
					t.Errorf("read after shutdown: %v", err)
				}
			}
			r.do(r.fs.Close())
			if c == "reused path" {
				b := m.Open(apitest.Grant{Actor: actor("bob")})
				_, err := b.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
					{Kind: api.OpDelete, ID: seen.ID, Base: seen.Rev},
					{Kind: api.OpPut, Path: "a", Content: &api.Content{Size: 6, Inline: []byte("theirs")}},
				}})
				r.do(err)
				local["a"], remote["a"] = "theirs", "theirs"
			}
			if c == "other token" {
				other := actor("ada")
				other.Label = "phone"
				line.Drive = m.Open(apitest.Grant{Actor: other})
				local["a"], remote["a"] = text, text
			}
			if c == "restored drive" {
				db, err := sql.Open("sqlite", filepath.Join(r.dir, journalFile))
				r.do(err)
				_, err = db.Exec(`UPDATE meta SET value = 'beforeRestore' WHERE key = 'epoch'`)
				r.do(err)
				r.do(db.Close())
				local["a"], remote["a"] = text, text
			}
			line.lookupOnly = true
			line.lose.Store(0)
			r.open()
			r.waitFor("the news", r.fs.current.Load)
			r.flush()
			if line.replayed.Load() {
				t.Error("replayed the original request")
			}
			equal(t, "server", server(t, m), remote)
			equal(t, "mount", r.tree(), local)
			if c == "replace by rename" {
				after, err := line.Stat(bg, "a")
				r.do(err)
				if after.ID != seen.ID {
					t.Errorf("replace changed file id from %s to %s", seen.ID, after.ID)
				}
			}
		})
	}
}
