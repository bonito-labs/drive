package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/names"
)

// days changes a drive and several drafts of it at random, and checks what
// updating and accepting make of them.
type days struct {
	rng    *rand.Rand
	a      *Account
	id     string // of the drive
	drive  api.Drive
	drafts map[string]api.Drive
	covers map[string]string   // the folder of a draft that has one
	text   map[string][]string // lines by cid
	lines  int
	keys   int
	clock  *fzClock
	story  string
	counts map[string]int
}

type picture map[string]api.Entry

func (d *days) picture(of api.Drive, asOf int64) (picture, error) {
	p := picture{}
	for opt := (api.ListOptions{Recursive: true, AsOf: asOf}); ; {
		page, err := of.List(bg, opt)
		if err != nil {
			return nil, err
		}
		for _, e := range page.Entries {
			p[e.ID] = e
			if _, known := d.text[e.CID]; e.Kind == api.File && !known {
				m, err := of.Manifest(bg, e.ID, e.Rev)
				if err != nil {
					return nil, err
				}
				var data []byte
				for _, hash := range m.Blocks {
					r, err := of.ReadBlock(bg, hash, 0, -1)
					if err != nil {
						return nil, err
					}
					block, _ := io.ReadAll(r)
					data = append(data, block...)
				}
				d.text[e.CID] = strings.SplitAfter(string(data), "\n")
			}
		}
		if page.Cursor == "" {
			return p, nil
		}
		opt.Cursor = page.Cursor
	}
}

// before is the drive after a seq.
func (d *days) before(seq int64) (picture, error) {
	if seq == 0 {
		return picture{}, nil
	}
	return d.picture(d.drive, seq)
}

// part is what a draft covers of the drive.
func (d *days) part(p picture, id string) picture {
	folder := d.covers[id]
	if folder == "" {
		return p
	}
	at, there := p[folder]
	in := picture{}
	for id, e := range p {
		if there && names.Within(e.Path, at.Path) {
			in[id] = e
		}
	}
	return in
}

// said is every line in a picture.
func (d *days) said(p picture) map[string]bool {
	said := map[string]bool{}
	for _, e := range p {
		for _, line := range d.text[e.CID] {
			said[line] = true
		}
	}
	delete(said, "")
	return said
}

func sameEntry(a, b api.Entry) bool {
	return a.Path == b.Path && a.Parent == b.Parent && a.CID == b.CID && a.Exec == b.Exec && a.Kind == b.Kind
}

var dayNames = []string{"a", "b", "c", "A", "a.md", "b.md", "B.md", "n.txt"}

// ops makes a commit that fits what is there.
func (d *days) ops(p picture) []api.Op {
	live := slices.SortedFunc(maps.Values(p), func(a, b api.Entry) int { return strings.Compare(a.Path, b.Path) })
	var files, folders []api.Entry
	for _, e := range live {
		if e.Kind == api.File {
			files = append(files, e)
		} else {
			folders = append(folders, e)
		}
	}
	place := func() string {
		folder := ""
		if len(folders) > 0 && d.rng.IntN(4) > 0 {
			folder = fzPick(d.rng, folders).Path + "/"
		}
		return folder + fzPick(d.rng, dayNames)
	}
	line := func() string { d.lines++; return fmt.Sprintf("line %d\n", d.lines) }
	content := func(lines []string) *api.Content {
		data := []byte(strings.Join(lines, ""))
		return &api.Content{Size: int64(len(data)), Inline: data}
	}
	x := d.rng.IntN(100)
	switch {
	case x < 25 || len(live) == 0:
		lines := []string{"# Notes\n", "\n"}
		for range 3 + d.rng.IntN(5) {
			lines = append(lines, line())
		}
		if d.rng.IntN(6) == 0 {
			lines = []string{"same\n"}
		}
		return []api.Op{{Kind: api.OpPut, Path: place(), Content: content(lines)}}
	case x < 55 && len(files) > 0:
		e := fzPick(d.rng, files)
		lines := slices.Clone(d.text[e.CID])
		for range 1 + d.rng.IntN(2) {
			at := d.rng.IntN(len(lines))
			switch d.rng.IntN(3) {
			case 0:
				lines = slices.Insert(lines, at, line())
			case 1:
				lines[at] = line()
			default:
				lines = slices.Delete(lines, at, at+1)
				if len(lines) == 0 {
					lines = []string{line()}
				}
			}
		}
		return []api.Op{{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: content(lines), Exec: e.Exec != (d.rng.IntN(10) == 0)}}
	case x < 62:
		return []api.Op{{Kind: api.OpMkdir, Path: place()}}
	case x < 80:
		e := fzPick(d.rng, live)
		return []api.Op{{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: place()}}
	case x < 86 && len(live) > 1: // two trade places
		a, b := fzPick(d.rng, live), fzPick(d.rng, live)
		if a.ID == b.ID || names.Within(a.Path, b.Path) || names.Within(b.Path, a.Path) {
			return nil
		}
		return []api.Op{{Kind: api.OpMove, ID: a.ID, Base: a.Rev, To: "for a moment"}, {Kind: api.OpMove, ID: b.ID, Base: b.Rev, To: a.Path}, {Kind: api.OpMove, ID: a.ID, Base: a.Rev, To: b.Path}}
	default:
		e := fzPick(d.rng, live)
		return []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: 1 << 40}}
	}
}

func (d *days) work(on api.Drive) error {
	p, err := d.picture(on, 0)
	if err != nil {
		return err
	}
	ops := d.ops(p)
	if d.rng.IntN(12) == 0 { // bring something back
		page, err := on.List(bg, api.ListOptions{Deleted: true})
		if err != nil {
			return err
		}
		if e := fzPick(d.rng, page.Entries); e.ID != "" {
			ops = []api.Op{{Kind: api.OpRestore, ID: e.ID, Base: e.Rev}}
		}
	}
	info, err := on.Info(bg)
	if err != nil {
		return err
	}
	for i, op := range ops {
		if op.Base == 1<<40 {
			if ops[i].Base = info.Seq; p[op.ID].Kind == api.File {
				ops[i].Base = p[op.ID].Rev
			}
		}
	}
	if len(ops) == 0 {
		return nil
	}
	d.keys++
	_, err = on.Commit(bg, api.CommitRequest{Key: fmt.Sprint("k", d.keys), Ops: ops, Deletes: api.GuardMeant})
	var refusal *api.Error
	if errors.As(err, &refusal) {
		d.counts["refused"]++
		return nil
	}
	d.counts[string(ops[0].Kind)]++
	return err
}

// review compares what a review says with the two trees themselves.
func (d *days) review(id string) (api.DraftReview, map[string]bool, error) {
	r, err := d.a.ReviewDraft(bg, id)
	if err != nil {
		return r, nil, err
	}
	is, err := d.picture(d.drafts[id], 0)
	if err != nil {
		return r, nil, err
	}
	was, err := d.before(r.Base)
	if err != nil {
		return r, nil, err
	}
	was = d.part(was, id)
	says, gone, copies := map[string]bool{}, []string{}, map[string]bool{}
	for _, c := range r.Changed {
		says[c.Entry.ID] = true
		if c.Kind == api.OpDelete {
			gone = append(gone, c.Was.Path)
		}
		if c.Conflict != nil {
			copies[c.Conflict.ID] = true
		}
		if now, there := is[c.Entry.ID]; there != (c.Kind != api.OpDelete) || there && !sameEntry(now, c.Entry) {
			return r, nil, fmt.Errorf("the review says %s %s, the draft has %+v", c.Kind, c.Entry.Path, now)
		}
		if old, there := was[c.Entry.ID]; there != (c.Was != nil) || there && !sameEntry(old, *c.Was) {
			return r, nil, fmt.Errorf("the review says %s was %+v, the drive had %+v", c.Entry.Path, c.Was, old)
		}
	}
	for id, e := range is {
		old, there := was[id]
		if of := e.CopyOf; !there && !says[id] && of != "" && is[of].CID == e.CID && was[of].CID == e.CID {
			continue // a copy of what the draft took over
		}
		if differs := !there || old.Parent != e.Parent || old.Name != e.Name || old.CID != e.CID || old.Exec != e.Exec; differs != says[id] && !copies[id] {
			return r, nil, fmt.Errorf("%s: differs is %v, the review says %v", e.Path, differs, says[id])
		}
	}
	for id, e := range was {
		if _, there := is[id]; !there && !says[id] && !slices.ContainsFunc(gone, func(p string) bool { return names.Within(e.Path, p) }) {
			return r, nil, fmt.Errorf("%s is gone, and the review does not say so", e.Path)
		}
	}
	return r, copies, nil
}

// known reports whether a line of a file was in an earlier version of it on the
// drive. A file that comes back is merged from that one, or stays deleted if
// the draft deleted it.
func (d *days) known(p, before, after picture, line string, upTo int64) (bool, error) {
	for id, e := range p {
		if e.CopyOf != "" && slices.Contains(d.text[e.CID], line) { // a conflict that ended
			page, err := d.drive.History(bg, api.HistoryOptions{ID: e.CopyOf})
			if err == nil && slices.ContainsFunc(page.Changes, func(c api.Change) bool { return c.Entry.CID == e.CID }) {
				return true, nil
			}
		}
		_, had := before[id]
		if _, there := after[id]; !there && had || !slices.Contains(d.text[e.CID], line) {
			continue
		}
		page, err := d.drive.History(bg, api.HistoryOptions{ID: id, Before: upTo + 1})
		if err != nil {
			return false, err
		}
		for _, c := range page.Changes {
			if slices.Contains(d.text[c.Entry.CID], line) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (d *days) update(draft string) error {
	id := draft
	before, err := d.picture(d.drafts[id], 0)
	if err != nil {
		return err
	}
	old, err := d.a.ReviewDraft(bg, id)
	if err != nil {
		return err
	}
	was, err := d.before(old.Base)
	if err != nil {
		return err
	}
	drive, err := d.picture(d.drive, 0)
	if err != nil {
		return err
	}
	if _, there := drive[d.covers[id]]; !there && d.covers[id] != "" {
		if _, err := d.a.UpdateDraft(bg, id); api.CodeOf(err) != api.CodeNotFound {
			return fmt.Errorf("updating without its folder: %w", err)
		}
		d.counts["folder gone"]++
		return nil
	}
	if _, err := d.a.UpdateDraft(bg, id); err != nil {
		return err
	}
	r, copies, err := d.review(id)
	if err != nil {
		return err
	}
	if r.Behind != 0 {
		return fmt.Errorf("still %d behind after an update", r.Behind)
	}
	after, err := d.picture(d.drafts[id], 0)
	if err != nil {
		return err
	}
	kept, base := d.said(after), d.said(was)
	here := d.part(drive, id)
	had, may := d.said(before), d.said(here)
	for id, e := range after {
		if d.covers[draft] == "" {
			break
		}
		outside, err := d.outside(id, draft)
		if err != nil {
			return err
		}
		_, there := drive[id]
		if outside && there {
			return fmt.Errorf("the draft has %s, which the drive has outside", e.Path)
		}
		for _, line := range d.text[e.CID] {
			if line != "" && !had[line] && !may[line] && (there || outside || e.CopyOf != "") {
				return fmt.Errorf("update brought %q, which is not in the folder of the draft", line)
			}
		}
	}
	for who, p := range map[string]picture{"the draft": before, "the drive": here} {
		for line := range d.said(p) {
			if base[line] || kept[line] {
				continue
			}
			if known, err := d.known(p, before, after, line, old.Base); err != nil {
				return err
			} else if !known {
				return fmt.Errorf("update lost %q, which %s had", line, who)
			}
		}
	}
	d.counts["updates"]++
	d.counts["conflicts"] += len(copies)
	return nil
}

// outside reports whether the drive has, or had last, an entry outside the folder of a draft.
func (d *days) outside(id, draft string) (outside bool, err error) {
	err = d.a.s.read(bg, func(q *conn) error {
		is := q.tree(d.drive.(*Drive).n, forever)
		if _, known, err := is.stored(id); err != nil || !known {
			return err
		}
		in, err := is.below(id, d.covers[draft])
		outside = !in
		return err
	})
	return outside, err
}

// create makes a draft of the drive, or of a folder in it.
func (d *days) create(drive, name string) error {
	p, err := d.picture(d.drive, 0)
	if err != nil {
		return err
	}
	folders := []api.Entry{{}}
	for _, e := range p {
		if e.Kind == api.Folder {
			folders = append(folders, e)
		}
	}
	slices.SortFunc(folders, func(a, b api.Entry) int { return strings.Compare(a.Path, b.Path) })
	folder := fzPick(d.rng, folders)
	if d.rng.IntN(2) == 0 {
		folder = api.Entry{}
	}
	if _, err = d.a.CreateDraft(bg, d.id, api.DraftRequest{Name: name, Folder: folder.Path}); err != nil {
		return err
	}
	id := drive + "/" + name
	d.covers[id] = folder.ID
	d.drafts[id], err = d.a.Open(bg, id)
	return err
}

func (d *days) accept(id string) error {
	r, _, err := d.review(id)
	if err != nil {
		return err
	}
	req := api.AcceptRequest{Key: fmt.Sprint("accept", d.keys), Seq: r.Seq, Base: r.Base}
	d.keys++
	if d.rng.IntN(2) == 0 {
		for _, c := range r.Changed {
			if d.rng.IntN(2) == 0 {
				req.Only = append(req.Only, c.Entry.ID)
			}
		}
	}
	before, err := d.picture(d.drive, 0)
	if err != nil {
		return err
	}
	done, err := d.a.AcceptDraft(bg, id, req)
	if _, there := before[d.covers[id]]; !there && d.covers[id] != "" && api.CodeOf(err) == api.CodeNotFound {
		return nil
	}
	if api.CodeOf(err) == api.CodeStale && err != nil {
		d.counts["stale"]++
		return nil
	}
	if err != nil {
		return err
	}
	again, err := d.a.AcceptDraft(bg, id, req)
	if err != nil || again.Seq != done.Seq || again.Accepted != done.Accepted || len(again.Left) != len(done.Left) {
		return fmt.Errorf("accepting again says %+v %v, first %+v", again, err, done)
	}
	drive, err := d.picture(d.drive, 0)
	if err != nil {
		return err
	}
	draft, err := d.picture(d.drafts[id], 0)
	if err != nil {
		return err
	}
	now, copies, err := d.review(id)
	if err != nil {
		return err
	}
	open := map[string]bool{}
	for _, c := range now.Changed {
		open[c.Entry.ID] = true
	}
	for id, e := range draft {
		if !open[id] && !copies[id] && (drive[id].Parent != e.Parent || drive[id].Name != e.Name || drive[id].CID != e.CID) {
			return fmt.Errorf("%s was accepted, and the drive has %+v", e.Path, drive[id])
		}
	}
	for of, e := range d.part(drive, id) {
		if _, there := draft[of]; there {
			continue
		}
		said := open[of]
		for up := e.Parent; !said && up != api.RootID && draft[up].ID == ""; up = drive[up].Parent {
			said = open[up]
		}
		if !said {
			return fmt.Errorf("%s is not in the draft, and the review does not say so", e.Path)
		}
	}
	for _, c := range r.Changed {
		picked := len(req.Only) == 0 || slices.Contains(req.Only, c.Entry.ID)
		left := slices.ContainsFunc(done.Left, func(l api.DraftChange) bool { return l.Entry.ID == c.Entry.ID && l.Reason != "" })
		if _, there := drive[c.Entry.ID]; picked && c.Kind == api.OpDelete && !open[c.Entry.ID] {
			if inside := d.part(drive, id)[c.Entry.ID].ID != ""; inside && !left {
				return fmt.Errorf("%s was to be deleted and is still there, and nothing says so", c.Entry.Path)
			} else if left && !there {
				return fmt.Errorf("%s is gone, but was left", c.Entry.Path)
			}
			continue
		}
		if picked && open[c.Entry.ID] != left {
			return fmt.Errorf("%s %s: still open is %v, left is %v", c.Kind, c.Entry.Path, open[c.Entry.ID], left)
		}
		if left && c.Conflict == nil && len(req.Only) == 0 && len(copies) == 0 {
			return fmt.Errorf("%s %s was left without a conflict: %+v", c.Kind, c.Entry.Path, done.Left)
		}
	}
	accepted := map[string]bool{}
	for _, c := range r.Changed {
		accepted[c.Entry.ID] = !open[c.Entry.ID]
	}
	for id, e := range before {
		at, there := drive[id]
		if !accepted[id] && there && (at.Parent != e.Parent || at.Name != e.Name || at.CID != e.CID) {
			return fmt.Errorf("%s was not accepted, and changed to %+v", e.Path, at)
		}
		if !accepted[id] && !there && slices.ContainsFunc(r.Changed, func(c api.DraftChange) bool { return c.Entry.ID == id && c.Kind != api.OpDelete }) {
			return fmt.Errorf("%s was changed in the draft and not accepted, and is gone", e.Path)
		}
		if !accepted[id] && !there && !slices.ContainsFunc(r.Changed, func(c api.DraftChange) bool {
			return c.Kind == api.OpDelete && accepted[c.Entry.ID] && names.Within(e.Path, c.Was.Path)
		}) {
			above := false
			for up := e.Parent; up != api.RootID; up = before[up].Parent {
				above = above || accepted[up]
			}
			if !above {
				return fmt.Errorf("%s was not accepted, and is gone", e.Path)
			}
		}
	}
	if done.Seq > 0 && d.rng.IntN(3) == 0 {
		if err := d.takeBack(done.Seq, before, drive); err != nil {
			return err
		}
	}
	d.counts["accepts"]++
	d.counts["accepted"] += done.Accepted
	d.counts["left"] += len(done.Left)
	return nil
}

// takeBack undoes a commit that nothing came after, and sometimes undoes that.
func (d *days) takeBack(seq int64, before, after picture) error {
	for again, want := range []picture{before, after} {
		r, err := history.Undo(bg, d.drive, history.Selection{Seqs: []int64{seq}}, history.Options{Deletes: api.GuardMeant})
		if err != nil || len(r.Left) > 0 || len(r.Commits) != 1 {
			return fmt.Errorf("undo %d: %+v %w", seq, r, err)
		}
		now, err := d.picture(d.drive, 0)
		if err != nil {
			return err
		}
		if !maps.EqualFunc(now, want, sameEntry) {
			return fmt.Errorf("undo %d left %+v, want %+v", seq, now, want)
		}
		d.counts["undos"]++
		if seq = r.Commits[0]; again == 0 && d.rng.IntN(2) == 0 {
			break
		}
	}
	return nil
}

// tell shows everything that happened.
func (d *days) tell(s *Store) string {
	var all strings.Builder
	s.read(bg, func(q *conn) error {
		return q.each(`SELECT c.drive, c.seq, c.n, c.op, c.id, c.path, c.was, lower(hex(substr(c.cid, 1, 3))), k.message FROM changes c JOIN commits k ON k.drive = c.drive AND k.seq = c.seq
			ORDER BY k.time, c.drive DESC, c.seq, c.n`, nil, func(rows *sql.Rows) (bool, error) {
			var drive, seq, n int64
			var op, id, path, was, message string
			var cid sql.NullString
			err := rows.Scan(&drive, &seq, &n, &op, &id, &path, &was, &cid, &message)
			fmt.Fprintf(&all, "\n%3d at %d.%d: %-7s %s %q from %q %s %s", drive, seq, n, op, id[4:8], path, was, cid.String, message)
			return true, err
		})
	})
	return all.String()
}

// live runs some days. Every step has its own randomness, so that steps can be left out.
func (d *days) live(t *testing.T, steps []uint64) (int, error) {
	dir, err := os.MkdirTemp("", "days")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	s, a, drive := owned(t, dir, d.clock.now)
	defer s.Close()
	var log strings.Builder
	s.log = slog.New(slog.NewTextHandler(&log, nil))
	info, err := drive.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	d.a, d.id, d.drive, d.drafts, d.text, d.lines, d.keys = a, info.ID, drive, map[string]api.Drive{}, map[string][]string{}, 0, 0
	d.covers = map[string]string{}
	for i, step := range steps {
		d.clock.add(time.Second)
		d.rng = rand.New(rand.NewPCG(step, 9))
		names := slices.Sorted(maps.Keys(d.drafts))
		what, name := "", fzPick(d.rng, names)
		on := d.drafts[name]
		switch x := d.rng.IntN(100); {
		case x < 30:
			what, err = "work on the drive", d.work(drive)
		case on == nil || len(names) < 3 && x < 40:
			name = fmt.Sprintf("draft%d", len(names))
			what = "create"
			err = d.create(info.Name, name)
		case x < 78:
			what, err = "work", d.work(on)
		case x < 90:
			what, err = "update", d.update(name)
		default:
			what, err = "accept", d.accept(name)
		}
		if err == nil && (i%20 == 19 || i == len(steps)-1) {
			err = fzCheck(s)
		}
		if err != nil {
			d.story = d.tell(s)
			return i, fmt.Errorf("%s %s: %w %s", what, name, err, log.String())
		}
	}
	return len(steps), nil
}

func TestDraftDays(t *testing.T) {
	t.Parallel()
	totals := map[string]int{}
	fzSeeds(t, 2, func(seed uint64) bool {
		d := &days{counts: totals, clock: newClock()}
		var steps []uint64
		for i := range uint64(160) {
			steps = append(steps, seed<<16|i)
		}
		at, err := d.live(t, steps)
		if err == nil {
			return true
		}
		first := err
		kind := func(err error) string {
			line, _, _ := strings.Cut(err.Error(), "\n")
			return regexp.MustCompile(`"[^"]*"|draft\S*|\S*[-(/.0-9]\S*|\b[abcnA]\b`).ReplaceAllString(line, "")
		}
		steps = steps[:min(at+1, len(steps))]
		story := d.story
		for size, until := len(steps)/2, time.Now().Add(4*time.Minute); size > 0; size /= 2 {
			for from := len(steps) - size; from >= 0 && time.Now().Before(until); from -= size {
				fewer := slices.Concat(steps[:from], steps[from+size:])
				if at, again := d.live(t, fewer); again != nil && kind(again) == kind(err) {
					steps, err, story = fewer[:min(at+1, len(fewer))], again, d.story
					from = min(from, len(steps))
				}
			}
		}
		t.Errorf("seed %d: %v\n\nwith %d steps: %v%s", seed, first, len(steps), err, story)
		return false
	})
	t.Log(totals)
}
