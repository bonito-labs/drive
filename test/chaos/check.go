package chaos

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

// Report says what the checker found. No violations means every acknowledged edit is accounted for.
type Report struct {
	Violations []string
	Attempts   int // commits the clients tried
	Acked      int
	Refused    int
	Unknown    int // no answer ever came
	Commits    int // commits in the drive's log
	Merged     int
	Copied     int
	Edits      int // acknowledged new lines
	Current    int // of those, in a file now
	InCopy     int // of those, only in a conflict copy
	InHistory  int // of those, only in an earlier revision, removed by someone who had seen them
}

func (r *Report) String() string {
	return fmt.Sprintf("%d attempts: %d acknowledged, %d refused, %d unknown. %d commits, %d merges, %d conflict copies. "+
		"%d acknowledged edits: %d current, %d in conflict copies, %d in history. %d violations.",
		r.Attempts, r.Acked, r.Refused, r.Unknown, r.Commits, r.Merged, r.Copied,
		r.Edits, r.Current, r.InCopy, r.InHistory, len(r.Violations))
}

type shown struct {
	change        api.Change
	before, after string
}

type held struct {
	seq, rev int64
	id       string
}

type checker struct {
	Report
	ctx      context.Context
	d        api.Drive
	rec      *Record
	now      *state
	log      []shown
	starts   []int // starts[seq] is where seq begins in log
	touched  map[string]int64
	versions map[string][]api.Entry
	bodies   map[string][]byte // by cid, everything a client sent
	byKey    map[string]*Attempt
	applied  map[string]bool
	timeline map[string][]held // by path, for every path somebody looked at
}

func (k *checker) bad(format string, args ...any) {
	if len(k.Violations) < 50 {
		k.Violations = append(k.Violations, fmt.Sprintf(format, args...))
	}
}

// Check reads the whole history through d, which must see everything, and
// compares it with what the clients recorded. Nothing may write meanwhile.
func Check(ctx context.Context, d api.Drive, rec *Record) (*Report, error) {
	k := &checker{
		ctx: ctx, d: d, rec: rec, now: newState(), starts: []int{0}, versions: map[string][]api.Entry{},
		bodies: map[string][]byte{}, byKey: map[string]*Attempt{}, applied: map[string]bool{}, timeline: map[string][]held{},
	}
	info, err := d.Info(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range rec.attempts {
		k.Attempts++
		k.byKey[a.Req.Key] = a
		switch {
		case a.Result != nil:
			k.Acked++
		case a.Refusal != nil:
			k.Refused++
		default:
			k.Unknown++
		}
		for _, body := range a.Bodies {
			if body != nil {
				k.bodies[cidOf(body)] = body
			}
		}
	}
	for _, l := range rec.looks {
		k.timeline[l.path] = nil
	}
	k.track(0)

	// Acknowledged commits that changed nothing are checked right after the seq they name.
	quiet := map[int64][]*Attempt{}
	var changes []api.Change
	for after := int64(0); ; {
		page, err := d.Changes(ctx, after, 0)
		if err != nil {
			return nil, err
		}
		changes = append(changes, page.Changes...)
		if !page.More {
			break
		}
		if page.Next <= after {
			return nil, fmt.Errorf("the change feed does not move past %d", after)
		}
		after = page.Next
	}
	inLog, logged := map[string]bool{}, map[int64][]api.Change{}
	for _, c := range changes {
		inLog[c.Message] = true
		logged[c.Seq] = append(logged[c.Seq], c)
	}
	for _, a := range rec.attempts {
		if a.Result != nil && !inLog[a.Req.Key] && !k.asked(a, logged[a.Result.Seq]) {
			quiet[a.Result.Seq] = append(quiet[a.Result.Seq], a)
		}
	}
	for _, a := range quiet[0] {
		k.quiet(a)
	}
	seq := int64(0)
	for len(changes) > 0 {
		n := 1
		for n < len(changes) && changes[n].Seq == changes[0].Seq {
			n++
		}
		if changes[0].Seq != seq+1 {
			k.bad("the log jumps from seq %d to %d", seq, changes[0].Seq)
			if changes[0].Seq <= seq {
				break
			}
			for len(k.starts) <= int(changes[0].Seq-1) {
				k.starts = append(k.starts, len(k.log))
			}
		}
		seq = changes[0].Seq
		k.commit(changes[:n])
		k.starts = append(k.starts, len(k.log))
		k.track(seq)
		for _, a := range quiet[seq] {
			k.quiet(a)
		}
		changes = changes[n:]
		k.Commits++
	}
	if info.Seq != seq {
		k.bad("the drive says it is at seq %d but its log ends at %d", info.Seq, seq)
	}
	for _, a := range rec.attempts {
		if a.Result != nil && a.Result.Seq > seq {
			k.bad("LOST: %s was told that %s is commit %d, but the log ends at %d", a.Client, a.Req.Key, a.Result.Seq, seq)
		}
	}
	k.order()
	k.seen(seq)
	k.listings(seq)
	k.account()
	for _, c := range rec.complaints {
		k.bad("%s", c)
	}
	return &k.Report, nil
}

func (k *checker) held(a *Attempt) bool {
	return a.Held || k.rec.reviewed[a.Req.Key]
}

// asked reports whether a held commit was answered with what an earlier one that
// asked for the same did. A person decides about both at once, and it happens once.
func (k *checker) asked(a *Attempt, done []api.Change) bool {
	if !k.held(a) || len(done) == 0 {
		return false
	}
	first := k.byKey[done[0].Message]
	if first == nil || !k.held(first) || !reflect.DeepEqual(first.Req.Ops, a.Req.Ops) {
		return false
	}
	return !slices.ContainsFunc(a.Result.Results, func(r api.OpResult) bool {
		return r.Outcome != api.Unchanged && !slices.ContainsFunc(done, func(c api.Change) bool { return same(r.Entry, c.Entry) })
	})
}

// commit checks that one commit does exactly what one client asked for.
func (k *checker) commit(changes []api.Change) {
	seq, key := changes[0].Seq, changes[0].Message
	k.touched = map[string]int64{}
	a := k.byKey[key]
	switch {
	case a == nil:
		k.bad("commit %d (%q) was asked for by nobody", seq, key)
	case k.applied[key]:
		k.bad("%s was applied twice, the second time as commit %d", key, seq)
		a = nil
	case a.Refusal != nil:
		k.bad("%s was refused (%s) but is commit %d", key, a.Refusal.Code, seq)
	case a.Result != nil && a.Result.Seq != seq:
		k.bad("%s was acknowledged as commit %d but is commit %d", key, a.Result.Seq, seq)
	}
	k.applied[key] = true
	rest := changes
	if said, err := k.d.CommitAt(k.ctx, seq); err != nil || said.Message != key || said.Seq != seq || said.Actor != changes[0].Entry.Actor {
		k.bad("commit %d describes itself as %q by %q (%v)", seq, said.Message, said.Actor.Label, err)
	}
	if a != nil {
		for i, op := range a.Req.Ops {
			var res *api.OpResult
			if a.Result != nil && len(a.Result.Results) == len(a.Req.Ops) {
				res = &a.Result.Results[i]
			}
			rest = k.op(fmt.Sprintf("commit %d (%s op %d, %s)", seq, key, i, op.Kind), a, op, a.Bodies[i], res, rest)
		}
		if len(rest) > 0 {
			k.bad("commit %d (%s) changed %s, which nobody asked for", seq, key, rest[0].Entry.Path)
		}
	}
	for _, c := range rest {
		k.apply(c)
	}
}

// apply moves the rebuilt drive forward by one change and checks that the change fits.
func (k *checker) apply(c api.Change) {
	e := c.Entry
	old := k.now.entries[e.ID]
	if _, ok := k.touched[e.ID]; !ok {
		k.touched[e.ID] = old.Rev
	}
	before, _ := k.now.path(e.ID)
	if other := k.now.set(e); other != "" && other != e.ID {
		k.bad("commit %d put %s where another entry already was", c.Seq, e.Path)
	}
	after, _ := k.now.path(e.ID)
	switch {
	case e.Rev != c.Seq:
		k.bad("commit %d has an entry at rev %d (%s)", c.Seq, e.Rev, e.Path)
	case c.PrevRev != k.touched[e.ID]:
		k.bad("commit %d says %s was at rev %d, it was at %d", c.Seq, e.Path, c.PrevRev, k.touched[e.ID])
	case !e.Deleted && after != e.Path:
		k.bad("commit %d says an entry is at %q, its parents say %q", c.Seq, e.Path, after)
	case e.Deleted && c.Kind != api.OpDelete, !e.Deleted && c.Kind == api.OpDelete:
		k.bad("commit %d: kind %s does not match deleted=%v (%s)", c.Seq, c.Kind, e.Deleted, e.Path)
	case c.Kind == api.OpMove && c.From != before:
		k.bad("commit %d says it moved %q, it was at %q", c.Seq, c.From, before)
	}
	k.versions[e.ID] = append(k.versions[e.ID], e)
	k.log = append(k.log, shown{c, before, after})
}

// base is the rev an op had to name: the entry's rev before this commit.
func (k *checker) base(id string) int64 {
	if rev, ok := k.touched[id]; ok {
		return rev
	}
	return k.now.entries[id].Rev
}

func (k *checker) target(op api.Op) (e api.Entry, live, known bool) {
	if op.ID == "" {
		e, live = k.now.find(op.Path)
		return e, live, live
	}
	e, known = k.now.entries[op.ID]
	if p, ok := k.now.path(op.ID); ok {
		e.Path = p
		return e, true, true
	}
	if known {
		e.Path = k.now.last(op.ID)
	}
	return e, false, known
}

// op explains one op with the next changes of its commit and returns the changes that are left.
func (k *checker) op(at string, a *Attempt, op api.Op, body []byte, res *api.OpResult, rest []api.Change) []api.Change {
	e, live, known := k.target(op)
	goal := op.Path
	switch {
	case op.To != "":
		goal = op.To
	case known:
		goal = e.Path
	}
	folders := 0
	for len(rest) > 0 && rest[0].Kind == api.OpMkdir && names.Within(goal, rest[0].Entry.Path) &&
		(op.Kind == api.OpMkdir || rest[0].Entry.Path != goal) {
		k.apply(rest[0])
		rest = rest[1:]
		folders++
	}
	if op.Kind == api.OpDelete && k.held(a) && live && (len(rest) == 0 || rest[0].Entry.ID != e.ID) {
		return k.kept(at, a, op, e, res, rest)
	}
	if op.Kind == api.OpMkdir {
		made, ok := k.now.find(op.Path)
		if !ok || made.Kind != api.Folder {
			k.bad("%s: there is no folder at %s", at, op.Path)
		}
		if res != nil && (res.Outcome == api.Applied) != (folders > 0) {
			k.bad("%s: answered %s after making %d folders", at, res.Outcome, folders)
		}
		return rest
	}

	// The op's own change, if the next one can be it.
	var c *api.Change
	if len(rest) > 0 {
		next := rest[0]
		_, exists := k.now.entries[next.Entry.ID]
		switch op.Kind {
		case api.OpPut:
			mine := known && next.Entry.ID == e.ID && (next.Kind == api.OpPut || next.Kind == api.OpRestore)
			made := !exists && next.Kind == api.OpPut
			if mine || made {
				c = &next
			}
		default:
			if known && next.Entry.ID == e.ID && next.Kind == op.Kind {
				c = &next
			}
		}
	}
	base := k.base(e.ID)
	newer := ""
	if c != nil && op.Kind == api.OpDelete && e.Kind == api.Folder {
		newer = k.newerIn(a, e, op.Base)
	}
	if c != nil {
		k.apply(*c)
		rest = rest[1:]
	}
	if res != nil {
		k.answer(at, a.Prefix, *res, e, c)
	}
	switch op.Kind {
	case api.OpPut:
		k.put(at, op, body, res, e, live, base, c)
	case api.OpMove:
		switch {
		case !live:
			k.bad("%s: moved something that is not there", at)
		case c == nil && e.Path != op.To:
			k.bad("%s: %s did not move to %s", at, e.Path, op.To)
		case c != nil && op.Base != base:
			k.bad("%s: STALE: moved %s from rev %d, it was at %d", at, e.Path, op.Base, base)
		case c != nil && c.Entry.Path != op.To:
			k.bad("%s: moved to %s instead of %s", at, c.Entry.Path, op.To)
		case c != nil && (c.Entry.CID != e.CID || c.Entry.Exec != e.Exec):
			k.bad("%s: moving %s changed its content", at, e.Path)
		}
	case api.OpDelete:
		switch {
		case c == nil && live:
			k.bad("%s: %s is still there", at, e.Path)
		case c != nil && e.Kind == api.File && op.Base != base:
			k.bad("%s: STALE: deleted %s having seen rev %d, it was at %d", at, e.Path, op.Base, base)
		case newer != "":
			k.bad("%s: STALE: deleted folder %s having seen seq %d, but %s", at, e.Path, op.Base, newer)
		case c != nil && e.Kind == api.Folder && !k.held(a):
			for _, s := range slices.Backward(k.log[:k.starts[len(k.starts)-1]]) {
				if s.change.Seq <= op.Base {
					break
				}
				if s.after != "" && names.Within(s.after, e.Path) {
					k.bad("%s: STALE: deleted folder %s having seen seq %d, but %s changed at %d", at, e.Path, op.Base, s.after, s.change.Seq)
					break
				}
			}
		}
	case api.OpRestore:
		want := e
		if op.RestoreRev != 0 && e.Kind == api.File {
			i := slices.IndexFunc(k.versions[e.ID], func(v api.Entry) bool { return v.Rev == op.RestoreRev })
			if i < 0 {
				k.bad("%s: restored rev %d, which never existed", at, op.RestoreRev)
				return rest
			}
			want = k.versions[e.ID][i]
		}
		got := k.now.entries[e.ID]
		switch {
		case c != nil && op.Base != base:
			k.bad("%s: STALE: restored %s from rev %d, it was at %d", at, e.Path, op.Base, base)
		case got.Deleted || got.CID != want.CID || got.Exec != want.Exec:
			k.bad("%s: %s does not have the restored content", at, e.Path)
		}
	}
	return rest
}

// newerIn describes a file or folder that is in the folder e now and that
// changed after seq base.
func (k *checker) newerIn(a *Attempt, e api.Entry, base int64) string {
	for p, below := range k.now.live(e.Path) {
		if k.changed(a, below.ID, e.ID, base) {
			return fmt.Sprintf("%s in it is at %d", p, below.Rev)
		}
	}
	return ""
}

// changed reports whether an entry or a folder between it and top changed after
// seq base and before a. If a waited for a person, the folders above top count
// too, but not what else was approved with it.
func (k *checker) changed(a *Attempt, id, top string, base int64) bool {
	first := len(k.starts) - 1
	for k.held(a) && first > 0 && k.starts[first-1] < k.starts[first] {
		before := k.byKey[k.log[k.starts[first-1]].change.Message]
		if before == nil || !k.held(before) || before.Client != a.Client {
			break
		}
		first--
	}
	for id != "" && id != api.RootID {
		for _, v := range slices.Backward(k.versions[id]) {
			if v.Rev <= int64(first) {
				if v.Rev > base {
					return true
				}
				break
			}
		}
		if id == top && !k.held(a) {
			break
		}
		id = k.now.entries[id].Parent
	}
	return false
}

// kept checks a delete that a person approved after something in it had changed:
// only what changed since the delete was asked for may still be there.
func (k *checker) kept(at string, a *Attempt, op api.Op, e api.Entry, res *api.OpResult, rest []api.Change) []api.Change {
	fresh := func(id string) bool {
		if id == e.ID && e.Kind == api.File {
			return k.base(id) != op.Base
		}
		return k.changed(a, id, e.ID, op.Base)
	}
	for len(rest) > 0 && rest[0].Kind == api.OpDelete && names.Within(rest[0].Entry.Path, e.Path) {
		if gone := rest[0].Entry; fresh(gone.ID) {
			k.bad("%s: STALE: deleted %s, which changed after rev %d", at, gone.Path, op.Base)
		} else if gone.Kind == api.Folder {
			if newer := k.newerIn(a, gone, op.Base); newer != "" {
				k.bad("%s: STALE: deleted folder %s having seen seq %d, but %s", at, gone.Path, op.Base, newer)
			}
		}
		k.apply(rest[0])
		rest = rest[1:]
	}
	left := 0
	for p, below := range k.now.live(e.Path) {
		// A new empty folder keeps its parents too. An unchanged folder
		// below the target can stay only if it still has children.
		if fresh(below.ID) {
			left++
		} else if below.Kind == api.File || below.ID != e.ID && len(k.now.kids[below.ID]) == 0 {
			k.bad("%s: %s is still there and did not change", at, p)
		}
	}
	if left == 0 {
		k.bad("%s: %s is still there", at, e.Path)
	}
	if res != nil && res.Outcome != api.Unchanged {
		k.bad("%s: answered %s, but %s is still there", at, res.Outcome, e.Path)
	}
	return rest
}

// answer checks what the client was told against the change in the log.
func (k *checker) answer(at, prefix string, res api.OpResult, was api.Entry, c *api.Change) {
	if c != nil && prefix != "" {
		logged := *c
		c = &logged
	}
	told := &res.Entry
	if res.Outcome == api.Copied {
		if res.Copy == nil {
			k.bad("%s: answered copied without a copy", at)
			return
		}
		told = res.Copy
	}
	if c != nil && prefix != "" && told.CopyOf == "" { // the other file was not in their folder when they were told
		c.Entry.CopyOf = ""
	}
	switch {
	case c != nil && res.Outcome == api.Unchanged:
		k.bad("%s: answered unchanged but changed %s", at, c.Entry.Path)
	case c != nil && !same(*told, c.Entry):
		k.bad("%s: answered %s at rev %d, the log has %s at rev %d", at, told.Path, told.Rev, c.Entry.Path, c.Entry.Rev)
	case c == nil && (res.Outcome == api.Applied || res.Outcome == api.Merged):
		k.bad("%s: LOST: answered %s but the log has no such change to %s", at, res.Outcome, told.Path)
	}
}

func (k *checker) put(at string, op api.Op, body []byte, res *api.OpResult, e api.Entry, live bool, base int64, c *api.Change) {
	sent := cidOf(body)
	keeps := op.OnConflict == api.Merge || op.OnConflict == api.Copy
	if c == nil {
		if live && e.CID == sent && e.Exec == op.Exec || live && res != nil && res.Outcome == api.Unchanged && k.fits(at, op, body, e, e.CID) {
			return
		}
		if op.OnConflict == api.Copy && e.Path != "" {
			folder, _ := names.Split(e.Path)
			for _, id := range k.now.kids[k.parent(folder)] {
				if k.now.entries[id].CID == sent {
					return
				}
			}
		}
		k.bad("%s: LOST: the content is neither in %s nor in a copy beside it", at, op.Path)
		return
	}
	outcome := api.Applied
	switch {
	case c.Entry.ID != e.ID && (live || k.taken(e)):
		outcome = api.Copied
		k.Copied++
		if op.OnConflict != api.Copy || op.Base == base && live {
			k.bad("%s: made a copy of %s without a reason", at, e.Path)
		}
		if other, _ := k.now.find(e.Path); c.Entry.CopyOf != e.ID && c.Entry.CopyOf != other.ID {
			k.bad("%s: %s does not say it is a copy of %s", at, c.Entry.Path, e.Path)
		}
	case c.Entry.ID != e.ID:
		if c.Entry.Path != op.Path {
			k.bad("%s: created %s instead of %s", at, c.Entry.Path, op.Path)
		}
		if op.Base != 0 && !keeps {
			k.bad("%s: STALE: created %s, which it thought was at rev %d", at, op.Path, op.Base)
		}
	case !live:
		outcome = api.Merged
		if !keeps {
			k.bad("%s: STALE: brought back %s without being asked to", at, e.Path)
		}
	case op.Base != base:
		outcome = api.Merged
		k.Merged++
		if !keeps || op.Base == 0 {
			k.bad("%s: OVERWROTE: %s was at rev %d, the edit was based on %d", at, e.Path, base, op.Base)
			break
		}
		k.fits(at, op, body, e, c.Entry.CID)
		if res != nil && res.Outcome != outcome {
			k.bad("%s: answered %s, but this was %s", at, res.Outcome, outcome)
		}
		return
	}
	if c.Entry.CID != sent {
		k.bad("%s: LOST: %s does not hold the content that was sent", at, c.Entry.Path)
	}
	if res != nil && res.Outcome != outcome {
		k.bad("%s: answered %s, but this was %s", at, res.Outcome, outcome)
	}
}

// taken reports whether another entry now has the place of a deleted one.
func (k *checker) taken(e api.Entry) bool {
	other, ok := k.now.find(e.Path)
	return ok && e.ID != "" && other.ID != e.ID
}

func (k *checker) parent(folder string) string {
	if folder == "" {
		return api.RootID
	}
	e, _ := k.now.find(folder)
	return e.ID
}

// fits checks a merge by its lines, which are all different: nothing either
// side added is missing, nothing either side removed is back.
func (k *checker) fits(at string, op api.Op, mine []byte, was api.Entry, merged string) bool {
	i := slices.IndexFunc(k.versions[was.ID], func(v api.Entry) bool { return v.Rev == op.Base })
	if i < 0 {
		k.bad("%s: merged with rev %d, which never existed", at, op.Base)
		return false
	}
	var sets [4]map[string]int
	for n, cid := range []string{k.versions[was.ID][i].CID, was.CID, cidOf(mine), merged} {
		data, err := k.content(was.ID, cid)
		if err != nil {
			k.bad("%s: cannot read what was merged: %v", at, err)
			return false
		}
		sets[n] = lines(data)
	}
	base, theirs, ours, result := sets[0], sets[1], sets[2], sets[3]
	fine := true
	wrong := func(what, line string) {
		fine = false
		k.bad("%s: BAD MERGE of %s: %s %q", at, was.Path, what, line)
	}
	for line := range theirs {
		if base[line] == 0 && result[line] == 0 {
			wrong("it lost the other side's", line)
		}
	}
	for line := range ours {
		if base[line] == 0 && result[line] == 0 {
			wrong("it lost this side's", line)
		}
	}
	for line := range base {
		kept := theirs[line] > 0 && ours[line] > 0
		if kept && result[line] == 0 {
			wrong("it lost", line)
		} else if !kept && result[line] > 0 {
			wrong("it brought back", line)
		}
	}
	for line, n := range result {
		if theirs[line]+ours[line] == 0 {
			wrong("it made up", line)
		} else if n > max(1, theirs[line], ours[line]) && line != "" {
			wrong("it doubled", line)
		}
	}
	return fine
}

func lines(data []byte) map[string]int {
	set := map[string]int{}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		set[line]++
	}
	return set
}

// read is patient, because nothing is lost while a busy computer does not answer.
func (k *checker) read(id string, rev int64) ([]byte, error) {
	for end := time.Now().Add(time.Minute); ; {
		data, err := apitest.ReadAll(k.ctx, k.d, id, rev)
		if api.CodeOf(err) != api.CodeUnavailable || k.ctx.Err() != nil || time.Now().After(end) {
			return data, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (k *checker) content(id, cid string) ([]byte, error) {
	if data, ok := k.bodies[cid]; ok {
		return data, nil
	}
	for _, v := range k.versions[id] {
		if v.CID == cid {
			data, err := k.read(id, v.Rev)
			if err == nil {
				k.bodies[cid] = data
			}
			return data, err
		}
	}
	return nil, errors.New("no revision has it")
}

// quiet checks an acknowledged commit that used no seq: it must have changed nothing.
func (k *checker) quiet(a *Attempt) {
	k.touched = map[string]int64{}
	for i, op := range a.Req.Ops {
		if i < len(a.Result.Results) {
			k.op(fmt.Sprintf("%s (acknowledged at seq %d, op %d, %s)", a.Req.Key, a.Result.Seq, i, op.Kind), a, op, a.Bodies[i], &a.Result.Results[i], nil)
		}
	}
}

func (k *checker) track(seq int64) {
	for p, held_ := range k.timeline {
		e, _ := k.now.find(p)
		if n := len(held_); n == 0 || held_[n-1].id != e.ID || held_[n-1].rev != e.Rev {
			k.timeline[p] = append(held_, held{seq, e.Rev, e.ID})
		}
	}
}

// order checks that nobody was shown a drive older than what someone had already been told.
func (k *checker) order() {
	type fact struct{ tick, seq int64 }
	var facts []fact
	for _, a := range k.rec.attempts {
		if a.Result != nil {
			facts = append(facts, fact{a.End, a.Result.Seq})
		}
	}
	for _, s := range k.rec.sightings {
		facts = append(facts, fact{s.end, s.seq})
	}
	slices.SortFunc(facts, func(a, b fact) int { return cmp.Compare(a.tick, b.tick) })
	for i := 1; i < len(facts); i++ {
		facts[i].seq = max(facts[i].seq, facts[i-1].seq)
	}
	known := func(tick int64) int64 {
		i, _ := slices.BinarySearchFunc(facts, tick, func(f fact, t int64) int { return cmp.Compare(f.tick, t) })
		if i == 0 {
			return 0
		}
		return facts[i-1].seq
	}
	for _, a := range k.rec.attempts {
		if a.Result == nil {
			continue
		}
		if lo := known(a.Start); a.Result.Seq < lo || k.applied[a.Req.Key] && a.Result.Seq == lo {
			k.bad("%s started when the drive was at %d but was given seq %d", a.Req.Key, lo, a.Result.Seq)
		}
	}
	for _, s := range k.rec.sightings {
		if lo := known(s.start); s.seq < lo {
			k.bad("the drive went back from seq %d to %d", lo, s.seq)
		}
	}
	for _, l := range k.rec.looks {
		lo, ok := known(l.start), false
		id, rev := "", int64(0)
		if l.entry != nil {
			id, rev = l.entry.ID, l.entry.Rev
		}
		times := k.timeline[l.path]
		for i, h := range times {
			if h.id == id && h.rev == rev && (i+1 == len(times) || times[i+1].seq > lo) {
				ok = true
			}
		}
		if !ok {
			k.bad("STALE READ: %s saw %s at rev %d when the drive was already at seq %d", l.client, l.path, rev, lo)
		}
	}
	for _, p := range k.rec.pages {
		if lo := known(p.start); !p.got.More && p.got.Next < lo {
			k.bad("%s: the feed ended at %d when the drive was already at %d", p.client, p.got.Next, lo)
		}
	}
}

// view is a logged change as a caller with a prefix must see it.
func view(s shown, prefix string) (api.Change, bool) {
	before := s.before != "" && names.Within(s.before, prefix)
	after := s.after != "" && names.Within(s.after, prefix)
	c := s.change
	switch {
	case before && s.after != "" && !after:
		c.Kind, c.Entry.Path, c.Entry.Deleted, c.From = api.OpDelete, s.before, true, ""
	case c.Kind == api.OpMove && after && !before:
		c.Kind, c.From = api.OpRestore, ""
	}
	return c, before || after
}

// seen checks every page of changes a client was given against the final log.
func (k *checker) seen(last int64) {
	for _, p := range k.rec.pages {
		if p.got.Next > last || p.got.Next < p.after {
			k.bad("%s: a page after %d ends at %d, the log at %d", p.client, p.after, p.got.Next, last)
			continue
		}
		got := p.got.Changes
		for _, s := range k.log[k.starts[p.after]:k.starts[p.got.Next]] {
			want, ok := view(s, p.prefix)
			if !ok {
				continue
			}
			if len(got) == 0 {
				k.bad("%s: the feed after %d left out the change to %s at %d", p.client, p.after, want.Entry.Path, want.Seq)
				break
			}
			if want.Kind == api.OpDelete && s.change.Kind != api.OpDelete {
				// Where the entry went is not for this caller to know, so an implementation may leave more out.
				e := got[0].Entry
				want.Entry = api.Entry{ID: want.Entry.ID, Path: want.Entry.Path, Rev: want.Entry.Rev, Deleted: true}
				got[0].Entry = api.Entry{ID: e.ID, Path: e.Path, Rev: e.Rev, Deleted: e.Deleted}
			}
			if p.prefix != "" && got[0].Entry.CopyOf == "" { // the other file was not in this folder when they asked
				want.Entry.CopyOf = ""
			}
			if g := got[0]; g.Seq != want.Seq || g.Kind != want.Kind || g.From != want.From || g.PrevRev != want.PrevRev || !same(g.Entry, want.Entry) {
				k.bad("%s: the feed said %s %s at %d, the log says %s %s at %d", p.client, g.Kind, g.Entry.Path, g.Seq, want.Kind, want.Entry.Path, want.Seq)
				got = nil
				break
			}
			got = got[1:]
		}
		if len(got) > 0 {
			k.bad("%s: the feed after %d also said %s %s at %d", p.client, p.after, got[0].Kind, got[0].Entry.Path, got[0].Seq)
		}
	}
}

// listings compares the drive now, and at a few earlier moments, with the log.
func (k *checker) listings(last int64) {
	k.list("now", 0, k.now)
	rng := rand.New(rand.NewPCG(uint64(last), 5))
	for range min(last, 5) {
		at := 1 + rng.Int64N(last)
		then := newState()
		for _, s := range k.log[:k.starts[at]] {
			then.set(s.change.Entry)
		}
		k.list(fmt.Sprintf("as of %d", at), at, then)
	}
}

func (k *checker) list(when string, at int64, want *state) {
	got, err := list(k.ctx, k.d, api.ListOptions{Recursive: true, AsOf: at})
	if err != nil {
		k.bad("cannot list the drive %s: %v", when, err)
		return
	}
	live := want.live("")
	for _, e := range got {
		w, ok := live[e.Path]
		if !ok {
			k.bad("the listing %s has %s, the log does not", when, e.Path)
		} else if !same(e, w) {
			k.bad("the listing %s has %s at rev %d, the log at rev %d", when, e.Path, e.Rev, w.Rev)
		}
		delete(live, e.Path)
	}
	for p := range live {
		k.bad("the listing %s leaves out %s", when, p)
	}
}

func list(ctx context.Context, d api.Drive, opt api.ListOptions) ([]api.Entry, error) {
	var all []api.Entry
	for {
		page, err := d.List(ctx, opt)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Entries...)
		if page.Cursor == "" {
			return all, nil
		}
		opt.Cursor = page.Cursor
	}
}

// account reads back every revision of every file and finds each acknowledged line.
func (k *checker) account() {
	type version struct {
		id  string
		rev int64
		cid string
	}
	var all []version
	for id, versions := range k.versions {
		for _, v := range versions {
			if v.Kind == api.File && !v.Deleted {
				all = append(all, version{id, v.Rev, v.CID})
			}
		}
	}
	slices.SortFunc(all, func(a, b version) int { return cmp.Or(cmp.Compare(a.rev, b.rev), cmp.Compare(a.id, b.id)) })
	var mu sync.Mutex
	kept := map[string]bool{}
	var wg sync.WaitGroup
	work := make(chan version)
	for range 8 {
		wg.Go(func() {
			for v := range work {
				data, err := k.read(v.id, v.rev)
				mu.Lock()
				switch {
				case err != nil:
					k.bad("LOST: rev %d of %s cannot be read: %v", v.rev, v.id, err)
				case cidOf(data) != v.cid:
					k.bad("LOST: rev %d of %s reads back as something else", v.rev, v.id)
				case !bytes.ContainsRune(data, 0):
					for line := range lines(data) {
						kept[line] = true
					}
				}
				mu.Unlock()
			}
		})
	}
	for _, v := range all {
		work <- v
	}
	close(work)
	wg.Wait()

	current, copies := map[string]bool{}, map[string]bool{}
	for p, e := range k.now.live("") {
		if e.Kind != api.File {
			continue
		}
		data, err := k.content(e.ID, e.CID)
		if err != nil {
			continue
		}
		where := current
		if strings.Contains(p, "(conflict ") {
			where = copies
		}
		for line := range lines(data) {
			where[line] = true
		}
	}
	for _, a := range k.rec.attempts {
		if a.Result == nil {
			continue
		}
		for _, line := range a.Adds {
			k.Edits++
			switch {
			case current[line]:
				k.Current++
			case copies[line]:
				k.InCopy++
			case kept[line]:
				k.InHistory++
			default:
				k.bad("LOST: %s was told %s is saved, but %q is nowhere", a.Client, a.Req.Key, line)
			}
		}
	}
}

func blocksOf(data []byte) (hashes []string, blocks [][]byte) {
	for block := range slices.Chunk(data, api.BlockSize) {
		hashes, blocks = append(hashes, api.HashBlock(block)), append(blocks, block)
	}
	return hashes, blocks
}

func cidOf(data []byte) string {
	hashes, _ := blocksOf(data)
	return api.ContentID(int64(len(data)), hashes)
}
