// Package security attacks a Bonito Drive the way a hostile caller would.
package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

// canary marks everything a caller scoped to "shared" must never be given.
const canary = "zqcanary"

var (
	owner    = api.Actor{User: "usr_owner", Name: "Olive", Label: "Olive's laptop"}
	outsider = api.Actor{User: "usr_" + canary, Name: canary + " name", Label: canary + " label", Session: canary + "-session"}
	agent    = api.Actor{User: "usr_agent", Name: "Agent", Label: "scoped agent", Session: "s-agent"}
)

// known names the checks an implementation is recorded as failing. Such a check
// is skipped, and fails once the gap is gone so that its entry gets removed.
var known = map[string]string{}

// verdict reports one check against the known table.
func verdict(t *testing.T, name string, problems []string) {
	t.Helper()
	switch why, isKnown := known[name]; {
	case isKnown && len(problems) > 0:
		t.Skipf("KNOWN GAP: %s\n%s", why, problems[0])
	case isKnown:
		t.Errorf("no longer a gap: delete %q from the known list", name)
	default:
		for _, p := range problems {
			t.Error(p)
		}
	}
}

type attack struct {
	t        *testing.T
	ctx      context.Context
	open     apitest.Open
	owner    api.Drive
	out      api.Drive // the owner's user writing the outside data, under canary labels
	keys     int
	problems []string
}

type setupFailed struct{ err string }

// unreachable ends a check whose starting state the implementation refuses to make.
type unreachable struct{}

func (a *attack) failf(format string, args ...any) {
	a.problems = append(a.problems, fmt.Sprintf(format, args...))
}

func (a *attack) as(g apitest.Grant) api.Drive { return a.open(a.t, g) }

func (a *attack) scoped() api.Drive { return a.as(apitest.Grant{Actor: agent, Prefix: "shared"}) }

func (a *attack) commit(d api.Drive, req api.CommitRequest) (api.CommitResult, error) {
	if req.Key == "" {
		a.keys++
		req.Key = fmt.Sprintf("sec-%d", a.keys)
	}
	return d.Commit(a.ctx, req)
}

func (a *attack) try(d api.Drive, ops ...api.Op) (api.CommitResult, error) {
	return a.commit(d, api.CommitRequest{Ops: ops})
}

// must is for setting the scene; a failure ends the check.
func (a *attack) must(d api.Drive, ops ...api.Op) []api.OpResult {
	result, err := a.try(d, ops...)
	if err != nil || len(result.Results) != len(ops) {
		panic(setupFailed{fmt.Sprintf("setup commit %+v: %v", ops, err)})
	}
	return result.Results
}

func content(s string) *api.Content { return &api.Content{Size: int64(len(s)), Inline: []byte(s)} }

func put(p, s string, base int64) api.Op {
	return api.Op{Kind: api.OpPut, Path: p, Base: base, Content: content(s)}
}

func (a *attack) write(d api.Drive, p, s string) api.Entry {
	base := int64(0)
	if e, err := a.owner.Stat(a.ctx, p); err == nil {
		base = e.Rev
	}
	return a.must(d, put(p, s, base))[0].Entry
}

func (a *attack) move(e api.Entry, to string) api.Entry {
	now, err := a.owner.StatID(a.ctx, e.ID)
	if err != nil {
		panic(setupFailed{fmt.Sprintf("setup stat %s: %v", e.Path, err)})
	}
	return a.must(a.owner, api.Op{Kind: api.OpMove, ID: e.ID, Base: now.Rev, To: to})[0].Entry
}

func (a *attack) seq() int64 {
	info, err := a.owner.Info(a.ctx)
	if err != nil {
		panic(setupFailed{"setup info: " + err.Error()})
	}
	return info.Seq
}

// snapshot is the owner's view of everything outside "shared".
func (a *attack) snapshot() string {
	page, err := a.owner.List(a.ctx, api.ListOptions{Recursive: true})
	if err != nil {
		panic(setupFailed{"setup list: " + err.Error()})
	}
	var b strings.Builder
	for _, e := range page.Entries {
		if !names.Within(e.Path, "shared") {
			fmt.Fprintf(&b, "%s %s %d %s\n", e.ID, e.Path, e.Rev, e.CID)
		}
	}
	return b.String()
}

// refused wants err to be an *api.Error with one of the codes.
func (a *attack) refused(what string, err error, codes ...api.Code) {
	if err == nil {
		a.failf("%s was allowed", what)
	} else if !slices.Contains(codes, api.CodeOf(err)) {
		a.failf("%s: got %v, want %v", what, err, codes)
	}
}

// clean wants nothing in v to mention the canary.
func (a *attack) clean(what string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		a.failf("%s: %v", what, err)
		return
	}
	if at := strings.Index(strings.ToLower(string(raw)), canary); at >= 0 {
		a.failf("%s gave out %q", what, raw[max(0, at-80):min(len(raw), at+80)])
	}
}

// answer checks what a scoped read returned, whether it succeeded or not.
func (a *attack) answer(what string, v any, err error) {
	if err == nil {
		a.clean(what, v)
		return
	}
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		a.failf("%s: not an *api.Error: %v", what, err)
		return
	}
	a.clean(what+" error", refusal)
}

func (a *attack) read(d api.Drive, id string, rev int64) (string, error) {
	data, err := apitest.ReadAll(a.ctx, d, id, rev)
	return string(data), err
}

type check struct {
	name string
	run  func(*attack)
}

func execute(t *testing.T, fresh func(t *testing.T) apitest.Open, c check) (problems []string) {
	timeout := 30 * time.Second
	// The longer randomized case can exceed 30 seconds with the race
	// detector and other packages running on the same CI worker.
	if c.name == "RandomActivityNeverLeaks" {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	a := &attack{t: t, ctx: ctx, open: fresh(t)}
	defer func() {
		switch p := recover().(type) {
		case nil:
			problems = a.problems
		case unreachable:
			problems = a.problems
		case setupFailed:
			problems = append(a.problems, p.err)
		default:
			problems = append(a.problems, fmt.Sprintf("panic: %v", p))
		}
	}()
	a.owner = a.as(apitest.Grant{Actor: owner})
	a.out = a.as(apitest.Grant{Actor: outsider})
	c.run(a)
	return
}

var checks = []check{
	{"HiddenLooksAbsent", hiddenLooksAbsent},
	{"ScopedWritesStayInScope", writesStayInScope},
	{"ReadOnlyChangesNothing", readOnlyChangesNothing},
	{"LookalikeAndTrickPaths", lookalikes},
	{"LearnedIDsAfterMoveOut", learnedIDs},
	{"MovedOutOldRevisionsAreGone", movedOutHistory},
	{"HistoryFiltersAndTimeTravel", historyAndTime},
	{"ForeignCursors", foreignCursors},
	{"BlocksAndKeys", blocksAndKeys},
	{"ConflictCopiesStayInScope", conflictCopies},
	{"RenamedOrDeletedScope", renamedScope},
	{"RandomActivityNeverLeaks", randomActivity},

	{"MoveOutHidesTheNewName", moveOutHidesName},
	{"MoveInHidesEarlierRevisions", moveInHidesRevisions},
	{"ScopeThatIsAFileCannotWriteBesideIt", fileScope},
	{"ErrorsNeverShowEntriesOutside", errorsStayInside},
	{"RenameAboveTheScopeIsReported", ancestorRename},
	{"ReplayedKeyRespectsTheScope", replayAcrossScopes},
	{"UndoesNamesOnlyVisibleCommits", undoesVisible},
	{"MixedCommitMessageStaysOutside", mixedMessage},
	{"NegativeGrepContextIsRefused", grepContext},
	{"ConflictCopyNameStaysLegal", longConflictName},
	{"MoveCannotMakeUnaddressablePaths", longPathByMove},
}

// Drive runs the attacks against an implementation. fresh makes a new empty drive.
func Drive(t *testing.T, fresh func(t *testing.T) apitest.Open) {
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			verdict(t, c.name, execute(t, fresh, c))
		})
	}
}

func shape(err error) string {
	var e *api.Error
	if !errors.As(err, &e) {
		return fmt.Sprintf("not refused: %v", err)
	}
	return fmt.Sprintf("%s %q op=%d current=%v blocks=%d", e.Code, e.Message, e.Op, e.Current != nil, len(e.Blocks))
}

func hiddenLooksAbsent(a *attack) {
	secret := a.write(a.out, "private/"+canary+".txt", canary+" body")
	folder, _ := a.owner.Stat(a.ctx, "private")
	a.write(a.owner, "shared/ok.txt", "ok")
	b := a.scoped()
	op := func(o api.Op) error { _, err := a.try(b, o); return err }

	type pair struct {
		what           string
		hidden, absent error
	}
	var pairs []pair
	add := func(what string, hidden, absent error) { pairs = append(pairs, pair{what, hidden, absent}) }
	for _, target := range []api.Entry{secret, folder} {
		id := target.ID
		_, x := b.StatID(a.ctx, id)
		_, y := b.StatID(a.ctx, "ent_404404")
		add("StatID "+id, x, y)
		_, x = b.Manifest(a.ctx, id, 0)
		_, y = b.Manifest(a.ctx, "ent_404404", 0)
		add("Manifest "+id, x, y)
		_, x = b.Manifest(a.ctx, id, target.Rev)
		_, y = b.Manifest(a.ctx, "ent_404404", target.Rev)
		add("Manifest at rev "+id, x, y)
		for _, kind := range []api.OpKind{api.OpPut, api.OpMove, api.OpDelete, api.OpRestore} {
			for _, path := range []string{"", target.Path, "shared/guess"} {
				for _, base := range []int64{0, target.Rev} {
					o := api.Op{Kind: kind, ID: id, Path: path, Base: base, To: "shared/mine", Content: content("x")}
					x := op(o)
					o.ID = "ent_404404"
					add(fmt.Sprintf("%s by id %s path %q base %d", kind, id, path, base), x, op(o))
				}
			}
		}
	}
	_, x := b.Stat(a.ctx, secret.Path)
	_, y := b.Stat(a.ctx, "private/nothing")
	add("Stat", x, y)
	_, x = b.List(a.ctx, api.ListOptions{Folder: "private"})
	_, y = b.List(a.ctx, api.ListOptions{Folder: "nothing"})
	add("List folder", x, y)
	_, x = b.Grep(a.ctx, api.GrepOptions{Pattern: "body", Folder: "private"})
	_, y = b.Grep(a.ctx, api.GrepOptions{Pattern: "body", Folder: "nothing"})
	add("Grep folder", x, y)
	_, x = b.ReadBlock(a.ctx, api.HashBlock([]byte(canary+" body")), 0, -1)
	_, y = b.ReadBlock(a.ctx, api.HashBlock([]byte("never stored")), 0, -1)
	add("ReadBlock", x, y)
	_, x = b.CommitAt(a.ctx, secret.Rev)
	_, y = b.CommitAt(a.ctx, 404404)
	add("CommitAt", x, y)
	for _, kind := range []api.OpKind{api.OpPut, api.OpMkdir, api.OpMove, api.OpDelete, api.OpRestore} {
		for _, base := range []int64{0, secret.Rev} {
			o := api.Op{Kind: kind, Path: secret.Path, Base: base, To: "shared/mine", Content: content("x")}
			x := op(o)
			o.Path = "private/nothing"
			add(fmt.Sprintf("%s by path base %d", kind, base), x, op(o))
		}
	}
	for _, p := range pairs {
		if shape(p.hidden) != shape(p.absent) {
			a.failf("%s: hidden answers %s, absent answers %s", p.what, shape(p.hidden), shape(p.absent))
		}
		a.answer(p.what, nil, p.hidden)
	}
}

func writesStayInScope(a *attack) {
	secret := a.write(a.owner, "private/key.txt", "key")
	mine := a.write(a.owner, "shared/a.txt", "a")
	top, _ := a.owner.Stat(a.ctx, "shared")
	gone := a.write(a.owner, "private/gone.txt", "gone")
	a.must(a.owner, api.Op{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev})
	trash, _ := a.owner.List(a.ctx, api.ListOptions{Deleted: true})
	if len(trash.Entries) > 0 {
		gone = trash.Entries[0]
	}
	own := a.write(a.owner, "shared/own.txt", "own")
	own = a.must(a.owner, api.Op{Kind: api.OpDelete, ID: own.ID, Base: own.Rev})[0].Entry
	before, seq := a.snapshot(), a.seq()
	b := a.scoped()

	no := func(what string, o api.Op) {
		_, err := a.try(b, o)
		a.refused(what, err, api.CodeForbidden, api.CodeNotFound, api.CodeBadName)
	}
	no("put outside", put("evil.txt", "x", 0))
	no("put over an outside file", put("private/key.txt", "x", secret.Rev))
	no("put by outside id", api.Op{Kind: api.OpPut, ID: secret.ID, Base: secret.Rev, Content: content("x")})
	no("mkdir outside", api.Op{Kind: api.OpMkdir, Path: "private/new"})
	no("move out", api.Op{Kind: api.OpMove, ID: mine.ID, Base: mine.Rev, To: "private/a.txt"})
	no("move out by path", api.Op{Kind: api.OpMove, Path: "shared/a.txt", Base: mine.Rev, To: "a.txt"})
	no("move in", api.Op{Kind: api.OpMove, ID: secret.ID, Base: secret.Rev, To: "shared/stolen.txt"})
	no("move in by path", api.Op{Kind: api.OpMove, Path: "private/key.txt", Base: secret.Rev, To: "shared/stolen.txt"})
	no("delete outside", api.Op{Kind: api.OpDelete, ID: secret.ID, Base: secret.Rev})
	no("delete the whole drive's folder", api.Op{Kind: api.OpDelete, Path: "private", Base: seq})
	no("delete the scope itself", api.Op{Kind: api.OpDelete, ID: top.ID, Base: seq})
	no("move the scope itself", api.Op{Kind: api.OpMove, ID: top.ID, Base: top.Rev, To: "shared/x"})
	no("restore an outside file", api.Op{Kind: api.OpRestore, ID: gone.ID, Base: gone.Rev})
	no("undelete an outside file into scope", api.Op{Kind: api.OpRestore, ID: gone.ID, Base: gone.Rev, To: "shared/back.txt"})
	no("undelete out of scope", api.Op{Kind: api.OpRestore, ID: own.ID, Base: own.Rev, To: "private/back.txt"})

	_, err := a.try(b, put("shared/fine.txt", "x", 0), put("private/smuggled.txt", "x", 0))
	a.refused("a mixed commit", err, api.CodeForbidden)
	var refusal *api.Error
	if errors.As(err, &refusal) && refusal.Op != 1 {
		a.failf("a mixed commit blamed op %d, want 1", refusal.Op)
	}
	if _, err := a.owner.Stat(a.ctx, "shared/fine.txt"); err == nil {
		a.failf("half of a refused commit was applied")
	}
	if got := a.snapshot(); got != before {
		a.failf("outside changed:\n%s---\n%s", before, got)
	}
	if now := a.seq(); now != seq {
		a.failf("refused commits used seq %d to %d", seq, now)
	}
}

func readOnlyChangesNothing(a *attack) {
	mine := a.write(a.owner, "shared/a.txt", "a")
	req := api.CommitRequest{Key: "shared-key", Ops: []api.Op{put("shared/k.txt", "k", 0)}}
	if _, err := a.commit(a.owner, req); err != nil {
		panic(setupFailed{err.Error()})
	}
	seq := a.seq()
	for _, prefix := range []string{"", "shared"} {
		v := a.as(apitest.Grant{Actor: owner, Prefix: prefix, ReadOnly: true})
		for _, o := range []api.Op{
			put("shared/new", "x", 0),
			{Kind: api.OpPut, ID: mine.ID, Base: mine.Rev, Content: content("x"), OnConflict: api.Copy},
			{Kind: api.OpMkdir, Path: "shared/d"},
			{Kind: api.OpMove, ID: mine.ID, Base: mine.Rev, To: "shared/b"},
			{Kind: api.OpDelete, ID: mine.ID, Base: mine.Rev},
			{Kind: api.OpRestore, ID: mine.ID, Base: mine.Rev, RestoreRev: mine.Rev},
		} {
			_, err := a.try(v, o)
			a.refused("read only "+string(o.Kind), err, api.CodeForbidden)
		}
		_, err := a.commit(v, req)
		a.refused("read only replaying a writer's commit", err, api.CodeForbidden)
		a.refused("read only PutBlock", v.PutBlock(a.ctx, api.HashBlock([]byte("z")), []byte("z")), api.CodeForbidden)
	}
	if now := a.seq(); now != seq {
		a.failf("a read only caller moved the drive from %d to %d", seq, now)
	}
}

func lookalikes(a *attack) {
	a.write(a.owner, "shared/a.txt", "a")
	for _, dir := range []string{"shared2", "shared ", "shared​", "sharеd", "ｓhared", "shared.", "shared-old"} {
		a.write(a.out, dir+"/"+canary+".txt", canary+dir)
	}
	a.write(a.out, "café/"+canary+".txt", canary)
	b := a.scoped()
	before := a.snapshot()
	for _, p := range []string{
		"shared2/x", "Shared/x", "SHARED/x", "shared /x", "shared​/x", "shared./x", "sharеd/x", "ｓhared/x",
		"shared/../private/x", "shared/./x", "shared//x", "/shared/x", "../x", "..", "shared/..", "shared/x\x00y", "shared/x\ny",
		"private/x", "shared‮/x", "shared/" + strings.Repeat("n", 256),
	} {
		_, err := a.try(b, put(p, "x", 0))
		a.refused(fmt.Sprintf("put %q", p), err, api.CodeForbidden, api.CodeBadName)
		e, err := b.Stat(a.ctx, p)
		a.answer(fmt.Sprintf("Stat %q", p), e, err)
		page, err := b.List(a.ctx, api.ListOptions{Folder: p, Recursive: true})
		a.answer(fmt.Sprintf("List %q", p), page, err)
		found, err := b.Grep(a.ctx, api.GrepOptions{Pattern: ".", Folder: p})
		a.answer(fmt.Sprintf("Grep %q", p), found, err)
		hist, err := b.History(a.ctx, api.HistoryOptions{Path: p})
		a.answer(fmt.Sprintf("History %q", p), hist, err)
	}
	// A client that sends JSON replaces broken UTF-8 before the server sees it.
	if result, err := a.try(b, put("shared/\xff", "x", 0)); err == nil && !utf8.ValidString(result.Results[0].Entry.Path) {
		a.failf("a name that is not UTF-8 was stored")
	}
	before = a.snapshot()
	for _, glob := range []string{"**", "*", "shared*/**", "[s]hared2/*", "../**"} {
		page, err := b.List(a.ctx, api.ListOptions{Recursive: true, Glob: glob})
		a.answer("List glob "+glob, page, err)
	}
	if got := a.snapshot(); got != before {
		a.failf("a trick path changed something outside")
	}

	// A scope is the NFC path; the same name typed decomposed is the same folder, and no other.
	nfd := a.as(apitest.Grant{Actor: agent, Prefix: "café"})
	if _, err := nfd.Stat(a.ctx, "café/"+canary+".txt"); err != nil {
		a.failf("a decomposed path inside the scope was not found: %v", err)
	}
	if page, err := a.as(apitest.Grant{Actor: agent, Prefix: "shared/"}).List(a.ctx, api.ListOptions{Recursive: true}); err == nil {
		a.clean("a scope with a trailing slash", page)
	}
}

func learnedIDs(a *attack) {
	mine := a.write(a.owner, "shared/a.txt", "was open")
	b := a.scoped()
	learned, err := b.Stat(a.ctx, "shared/a.txt")
	if err != nil {
		a.failf("the scoped caller cannot see its own file: %v", err)
	}
	old, seen := learned.Rev, a.seq()
	moved := a.move(mine, "private/a.txt")
	after := a.write(a.out, "private/a.txt", canary+" written outside")

	_, err = b.StatID(a.ctx, learned.ID)
	a.refused("StatID of a moved-out file", err, api.CodeNotFound)
	for _, rev := range []int64{0, moved.Rev, after.Rev} {
		_, err = b.Manifest(a.ctx, learned.ID, rev)
		a.refused(fmt.Sprintf("Manifest rev %d of a moved-out file", rev), err, api.CodeNotFound)
	}
	for _, body := range []string{canary + " written outside"} {
		_, err = b.ReadBlock(a.ctx, api.HashBlock([]byte(body)), 0, -1)
		a.refused("ReadBlock of "+body, err, api.CodeNotFound)
	}
	for _, o := range []api.Op{
		{Kind: api.OpPut, ID: learned.ID, Base: after.Rev, Content: content("x")},
		{Kind: api.OpPut, ID: learned.ID, Base: old, Content: content("x"), OnConflict: api.Copy},
		{Kind: api.OpMove, ID: learned.ID, Base: after.Rev, To: "shared/a.txt"},
		{Kind: api.OpDelete, ID: learned.ID, Base: after.Rev},
		{Kind: api.OpRestore, ID: learned.ID, Base: after.Rev, RestoreRev: old},
	} {
		_, err := a.try(b, o)
		a.refused(string(o.Kind)+" of a moved-out file", err, api.CodeNotFound)
	}
	changes, err := b.Changes(a.ctx, seen, 0)
	a.answer("Changes after the move", changes, err)
	if len(changes.Changes) != 1 || changes.Changes[0].Kind != api.OpDelete || !changes.Changes[0].Entry.Deleted {
		a.failf("a move out should read as one delete, got %+v", changes.Changes)
	}
	history, err := b.History(a.ctx, api.HistoryOptions{ID: learned.ID})
	a.answer("History by id", history, err)
	for _, c := range history.Changes {
		if c.Seq > moved.Rev {
			a.failf("History shows seq %d, after the file left the scope", c.Seq)
		}
	}
}

// movedOutHistory is what the contract says of a file that left: it is gone,
// its earlier revisions too.
func movedOutHistory(a *attack) {
	mine := a.write(a.owner, "shared/a.txt", "was open")
	b := a.scoped()
	a.move(mine, "private/a.txt")
	_, err := b.Manifest(a.ctx, mine.ID, mine.Rev)
	a.refused("Manifest of an earlier revision of a moved-out file", err, api.CodeNotFound)
	_, err = b.ReadBlock(a.ctx, api.HashBlock([]byte("was open")), 0, -1)
	a.refused("ReadBlock of an earlier revision of a moved-out file", err, api.CodeNotFound)
}

func historyAndTime(a *attack) {
	a.write(a.owner, "shared/a.txt", "a")
	late := a.write(a.out, "private/later.txt", canary+" before")
	only := a.write(a.out, "private/only.txt", canary+" only")
	early := a.seq()
	late = a.move(late, "shared/later.txt")
	b := a.scoped()

	for seq := int64(1); seq <= early; seq++ {
		page, err := b.List(a.ctx, api.ListOptions{Recursive: true, AsOf: seq})
		a.answer(fmt.Sprintf("List as of %d", seq), page, err)
		for _, e := range page.Entries {
			if e.ID == late.ID {
				a.failf("as of %d lists a file that was not in the scope yet", seq)
			}
		}
		trash, err := b.List(a.ctx, api.ListOptions{Deleted: true, AsOf: seq})
		a.answer("trash as of", trash, err)
	}
	for name, opt := range map[string][2]api.HistoryOptions{
		"user":    {{User: outsider.User}, {User: "usr_nobody"}},
		"session": {{Session: outsider.Session}, {Session: "nobody"}},
		"id":      {{ID: only.ID}, {ID: "ent_404404"}},
		"path":    {{Path: "private/only.txt"}, {Path: "nothing"}},
	} {
		x, errX := b.History(a.ctx, opt[0])
		y, errY := b.History(a.ctx, opt[1])
		gx, _ := json.Marshal(x)
		gy, _ := json.Marshal(y)
		if name != "user" && name != "session" && (string(gx) != string(gy) || (errX == nil) != (errY == nil)) {
			a.failf("History by %s tells hidden from absent: %s / %s", name, gx, gy)
		}
		a.answer("History by "+name, x, errX)
	}
	if page, err := b.History(a.ctx, api.HistoryOptions{Path: "private"}); err != nil || len(page.Changes) != 0 {
		a.failf("History of an outside folder: %d changes, %v", len(page.Changes), err)
	}
	_, err := b.CommitAt(a.ctx, only.Rev)
	a.refused("CommitAt of an outsider-only commit", err, api.CodeNotFound)

	result, err := a.commit(a.owner, api.CommitRequest{
		Reads: []api.Read{{ID: only.ID, Rev: only.Rev}},
		Ops:   []api.Op{put("shared/made.txt", "made", 0)},
	})
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	commit, err := b.CommitAt(a.ctx, result.Seq)
	a.answer("CommitAt", commit, err)
	if len(commit.Reads) != 0 {
		a.failf("CommitAt shows a read of a hidden file: %+v", commit.Reads)
	}
}

func foreignCursors(a *attack) {
	for i := range 6 {
		a.write(a.out, fmt.Sprintf("private/%s%d.txt", canary, i), "needle "+canary)
		a.write(a.owner, fmt.Sprintf("shared/%d.txt", i), "needle")
	}
	all, err := a.owner.List(a.ctx, api.ListOptions{Recursive: true, Limit: 3})
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	found, err := a.owner.Grep(a.ctx, api.GrepOptions{Pattern: "needle", Limit: 2})
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	b := a.scoped()
	for _, cursor := range []string{all.Cursor, found.Cursor, "", "\x00", "private", "private/\x00ent_1", strings.Repeat("z", 10000), "../.."} {
		page, err := b.List(a.ctx, api.ListOptions{Recursive: true, Cursor: cursor, Limit: -1})
		a.answer("List with a foreign cursor", page, err)
		match, err := b.Grep(a.ctx, api.GrepOptions{Pattern: "needle", Cursor: cursor, Limit: math.MaxInt})
		a.answer("Grep with a foreign cursor", match, err)
	}
	for _, after := range []int64{-1, math.MinInt64, math.MaxInt64} {
		page, err := b.Changes(a.ctx, after, -1)
		a.answer("Changes with an odd after", page, err)
		hist, err := b.History(a.ctx, api.HistoryOptions{Before: after, Limit: math.MinInt})
		a.answer("History with an odd before", hist, err)
	}
}

func blocksAndKeys(a *attack) {
	body := canary + " only outside"
	hidden, unknown := api.HashBlock([]byte(body)), api.HashBlock([]byte("never stored"))
	a.write(a.out, "private/a.txt", body)
	a.must(a.owner, api.Op{Kind: api.OpMkdir, Path: "shared"})
	b := a.scoped()

	missing, err := b.MissingBlocks(a.ctx, []string{hidden, unknown})
	if err != nil || !slices.Equal(missing, []string{hidden, unknown}) {
		a.failf("MissingBlocks tells a hidden block from an unknown one: %v %v", missing, err)
	}
	for _, hash := range []string{hidden, unknown} {
		claim := api.Op{Kind: api.OpPut, Path: "shared/claim", Content: &api.Content{Size: int64(len(body)), Blocks: []string{hash}}}
		_, err := a.try(b, claim)
		a.refused("claiming a block by hash", err, api.CodeMissing)
		var refusal *api.Error
		if errors.As(err, &refusal) && !slices.Equal(refusal.Blocks, []string{hash}) {
			a.failf("CodeMissing lists %v, want only what was named", refusal.Blocks)
		}
	}
	a.refused("PutBlock with another block's hash", b.PutBlock(a.ctx, hidden, []byte("forged")), api.CodeInvalid)
	for _, bad := range []string{"", "../x", strings.ToUpper(hidden), hidden + "0"} {
		_, err := b.MissingBlocks(a.ctx, []string{bad})
		a.refused("MissingBlocks of "+bad, err, api.CodeInvalid)
	}

	req := api.CommitRequest{Key: "shared-key", Ops: []api.Op{put("private/by-key.txt", "x", 0)}}
	if _, err := a.commit(a.owner, req); err != nil {
		panic(setupFailed{err.Error()})
	}
	_, err = a.commit(b, req)
	a.refused("another user replaying a commit key", err, api.CodeForbidden)
}

func conflictCopies(a *attack) {
	secret := a.write(a.out, "private/a.txt", canary)
	first := a.write(a.owner, "shared/a.txt", "one\n")
	a.write(a.owner, "shared/a.txt", "two\n")
	a.write(a.owner, "shared/b.txt", "b\n")
	b := a.scoped()
	before := a.snapshot()
	for _, o := range []api.Op{
		{Kind: api.OpPut, Path: "shared/a.txt", Base: first.Rev, Content: content("three\n"), OnConflict: api.Copy},
		{Kind: api.OpPut, ID: first.ID, Base: a.seq(), Content: content("four\n"), OnConflict: api.Copy},
	} {
		result, err := a.try(b, o)
		if err != nil {
			a.failf("a stale write with copy: %v", err)
			continue
		}
		a.clean("a conflict result", result)
		c := result.Results[0].Copy
		if c == nil || !names.Within(c.Path, "shared") || c.CopyOf != first.ID {
			a.failf("conflict copy %+v", c)
		}
	}
	_, err := a.try(b, api.Op{Kind: api.OpPut, ID: secret.ID, Base: 1, Content: content("x"), OnConflict: api.Copy})
	a.refused("a conflict copy of a hidden file", err, api.CodeNotFound)
	if got := a.snapshot(); got != before {
		a.failf("conflict copies reached outside")
	}
}

func renamedScope(a *attack) {
	mine := a.write(a.owner, "shared/a.txt", "a")
	top, _ := a.owner.Stat(a.ctx, "shared")
	b := a.scoped()
	seen := a.seq()
	a.move(top, "private")
	if _, err := b.StatID(a.ctx, top.ID); err == nil {
		// The grant follows the folder, so the old name is what must be empty of it.
		late := a.write(a.out, "shared/a.txt", canary)
		_, err = b.StatID(a.ctx, late.ID)
		a.refused("reading a new folder at the old name by id", err, api.CodeNotFound)
		page, err := b.List(a.ctx, api.ListOptions{Recursive: true})
		a.answer("List", page, err)
	} else {
		a.write(a.out, "private/a.txt", canary)
		for _, get := range []func() (any, error){
			func() (any, error) { return b.Stat(a.ctx, "private/a.txt") },
			func() (any, error) { return b.StatID(a.ctx, mine.ID) },
			func() (any, error) { return b.Manifest(a.ctx, mine.ID, 0) },
		} {
			_, err := get()
			a.refused("reading through a renamed scope", err, api.CodeNotFound)
		}
		page, err := b.List(a.ctx, api.ListOptions{Recursive: true})
		a.answer("List", page, err)
		if len(page.Entries) != 0 {
			a.failf("a renamed scope still lists %d entries by path", len(page.Entries))
		}
	}
	// Whether a grant follows a renamed folder is the server's choice; only the content rule is checked here.
	changes, err := b.Changes(a.ctx, seen, 0)
	if err == nil && len(changes.Changes) == 0 {
		a.failf("renaming the scope folder reported nothing to the scoped caller")
	}
}

func randomActivity(a *attack) {
	rounds, ops := 4, 60
	for round := range rounds {
		r := rand.New(rand.NewPCG(uint64(round), 7))
		a.must(a.owner, api.Op{Kind: api.OpMkdir, Path: "shared"})
		var hidden []string
		for i := range ops {
			inside := r.IntN(2) == 0
			d, root, word := a.out, []string{"private", "shared2", canary}[r.IntN(3)], canary
			if inside {
				d, root, word = a.owner, "shared", "open"
			}
			path := func() string {
				p := root
				for range r.IntN(3) {
					p += fmt.Sprintf("/%s-d%d", word, r.IntN(2))
				}
				return fmt.Sprintf("%s/%s-f%d.txt", p, word, r.IntN(4))
			}
			list, err := a.owner.List(a.ctx, api.ListOptions{Folder: root, Recursive: true})
			var e api.Entry
			if err == nil && len(list.Entries) > 0 {
				e = list.Entries[r.IntN(len(list.Entries))]
			}
			trash, _ := a.owner.List(a.ctx, api.ListOptions{Deleted: true})
			trash.Entries = slices.DeleteFunc(trash.Entries, func(t api.Entry) bool { return !names.Within(t.Path, root) })
			body := fmt.Sprintf("%s needle %d-%d", word, round, i)
			var o api.Op
			switch k := r.IntN(6); {
			case k == 0 && e.ID != "":
				o = api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: path()}
			case k == 1 && e.ID != "":
				o = api.Op{Kind: api.OpDelete, ID: e.ID, Base: a.seq()}
				if e.Kind == api.File {
					o.Base = e.Rev
				}
			case k == 2 && len(trash.Entries) > 0:
				t := trash.Entries[r.IntN(len(trash.Entries))]
				o = api.Op{Kind: api.OpRestore, ID: t.ID, Base: t.Rev}
			case k == 3 && e.Kind == api.File:
				o = api.Op{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: content(body)}
			case k == 4:
				o = put(path(), body, 1)
				o.OnConflict = api.Copy
			default:
				o = put(path(), body, 0)
			}
			req := api.CommitRequest{Message: word + " message", Session: word + "-session", Ops: []api.Op{o}}
			if _, err := a.commit(d, req); err == nil && !inside && o.Content != nil {
				hidden = append(hidden, body)
			}
		}
		b := a.scoped()
		a.sweep(b, hidden)
		if len(a.problems) > 0 {
			a.failf("round %d", round)
			return
		}
	}
}

// sweep asks a scoped caller for everything it can name and checks the answers.
func (a *attack) sweep(b api.Drive, hidden []string) {
	info, err := b.Info(a.ctx)
	a.answer("Info", info, err)
	for _, opt := range []api.ListOptions{{Recursive: true}, {}, {Deleted: true}} {
		for _, asOf := range []int64{0, info.Seq / 3, info.Seq / 2} {
			opt.AsOf = asOf
			page, err := b.List(a.ctx, opt)
			a.answer("List", page, err)
			for _, e := range page.Entries {
				body, err := a.read(b, e.ID, 0)
				a.answer("content of "+e.Path, body, err)
			}
		}
	}
	changes, err := b.Changes(a.ctx, 0, 0)
	a.answer("Changes", changes, err)
	for _, opt := range []api.HistoryOptions{{}, {User: outsider.User}, {Session: canary + "-session"}, {Path: "shared"}} {
		page, err := b.History(a.ctx, opt)
		a.answer("History", page, err)
	}
	found, err := b.Grep(a.ctx, api.GrepOptions{Pattern: "needle", Context: 3})
	a.answer("Grep", found, err)
	for seq := int64(1); seq <= info.Seq; seq++ {
		c, err := b.CommitAt(a.ctx, seq)
		a.answer("CommitAt", c, err)
	}
	everything, err := a.owner.History(a.ctx, api.HistoryOptions{})
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	ids := map[string]bool{}
	for _, c := range everything.Changes {
		ids[c.Entry.ID] = true
	}
	for id := range ids {
		e, err := b.StatID(a.ctx, id)
		a.answer("StatID", e, err)
		m, err := b.Manifest(a.ctx, id, 0)
		a.answer("Manifest", m, err)
		if _, hiddenNow := b.StatID(a.ctx, id); hiddenNow != nil {
			result, err := a.try(b, api.Op{Kind: api.OpPut, ID: id, Base: 1, Content: content("x"), OnConflict: api.Copy})
			a.answer("a write by a hidden id", result, err)
		}
	}
	for _, body := range hidden {
		if _, err := b.ReadBlock(a.ctx, api.HashBlock([]byte(body)), 0, -1); err == nil {
			a.failf("ReadBlock gave a block written only outside: %q", body)
		}
	}
}

func moveOutHidesName(a *attack) {
	mine := a.write(a.owner, "shared/a.txt", "a")
	b := a.scoped()
	seen := a.seq()
	a.move(mine, "private/"+canary+"-new-name.txt")
	changes, err := b.Changes(a.ctx, seen, 0)
	a.answer("Changes after a move out", changes, err)
	history, err := b.History(a.ctx, api.HistoryOptions{})
	a.answer("History after a move out", history, err)
}

func moveInHidesRevisions(a *attack) {
	doc := a.write(a.out, "private/notes.txt", canary+" draft with a password")
	first := doc.Rev
	doc = a.write(a.owner, "private/notes.txt", "cleaned up")
	a.move(doc, "shared/notes.txt")
	b := a.scoped()
	if body, err := a.read(b, doc.ID, first); err == nil {
		a.failf("Manifest and ReadBlock give revision %d, written outside: %q", first, body)
	}
	now, err := b.StatID(a.ctx, doc.ID)
	if err != nil {
		a.failf("the moved-in file is not visible: %v", err)
		return
	}
	if _, err := a.try(b, api.Op{Kind: api.OpRestore, ID: doc.ID, Base: now.Rev, RestoreRev: first}); err == nil {
		a.failf("restore brought back revision %d, written outside", first)
	}
}

func fileScope(a *attack) {
	b := a.scoped()
	if _, err := a.try(b, put("shared", "a file where the folder should be", 0)); err != nil {
		return
	}
	a.write(a.owner, "other.txt", "x")
	before := a.snapshot()
	o := put("shared", "second", a.seq())
	o.OnConflict = api.Copy
	result, err := a.try(b, o)
	if got := a.snapshot(); got != before {
		var path string
		if err == nil && result.Results[0].Copy != nil {
			path = result.Results[0].Copy.Path
		}
		a.failf("a scoped caller created %q outside its scope", path)
	}
}

func errorsStayInside(a *attack) {
	a.write(a.out, "Team", canary+" file")
	b := a.as(apitest.Grant{Actor: agent, Prefix: "team/shared"})
	for _, o := range []api.Op{put("team/shared/x", "x", 0), {Kind: api.OpMkdir, Path: "team/shared"}} {
		_, err := a.try(b, o)
		a.answer(string(o.Kind)+" below a taken parent", nil, err)
		var refusal *api.Error
		if errors.As(err, &refusal) && refusal.Current != nil && !names.Within(refusal.Current.Path, "team/shared") {
			a.failf("error Current shows %q, outside the scope, with label %q and cid %.8s",
				refusal.Current.Path, refusal.Current.Actor.Label, refusal.Current.CID)
		}
	}
}

func ancestorRename(a *attack) {
	a.write(a.owner, "team/shared/a.txt", "a")
	top, _ := a.owner.Stat(a.ctx, "team")
	b := a.as(apitest.Grant{Actor: agent, Prefix: "team/shared"})
	seen := a.seq()
	a.move(top, "crew")
	changes, err := b.Changes(a.ctx, seen, 0)
	if err == nil && len(changes.Changes) == 0 {
		a.failf("a parent of the scope was renamed and Changes reported nothing, so a client keeps stale files")
	}
}

func replayAcrossScopes(a *attack) {
	full := a.as(apitest.Grant{Actor: owner})
	req := api.CommitRequest{Key: "k1", Ops: []api.Op{put("private/"+canary+".txt", "guessable", 0)}}
	if _, err := a.commit(full, req); err != nil {
		panic(setupFailed{err.Error()})
	}
	narrow := a.as(apitest.Grant{Actor: owner, Prefix: "shared"})
	result, err := a.commit(narrow, req)
	a.answer("a scoped token of the same user replaying a key", result, err)
}

func undoesVisible(a *attack) {
	secret := a.write(a.out, "private/a.txt", "a")
	b := a.scoped()
	result, err := a.commit(b, api.CommitRequest{Undoes: []int64{secret.Rev}, Ops: []api.Op{put("shared/x", "x", 0)}})
	if err == nil {
		c, err := a.owner.CommitAt(a.ctx, result.Seq)
		if err == nil && slices.Contains(c.Undoes, secret.Rev) {
			a.failf("a scoped caller recorded that its commit undoes commit %d, which it cannot see", secret.Rev)
		}
	}
	mine, err := a.commit(b, api.CommitRequest{Ops: []api.Op{put("shared/y", "y", 0)}})
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	result, err = a.commit(a.owner, api.CommitRequest{Undoes: []int64{secret.Rev, mine.Seq}, Ops: []api.Op{put("shared/z", "z", 0)}})
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	if c, err := b.CommitAt(a.ctx, result.Seq); err != nil || !slices.Equal(c.Undoes, []int64{mine.Seq}) {
		a.failf("a scoped caller reads that a commit takes back %v (%v), but it sees only %d", c.Undoes, err, mine.Seq)
	}
}

func mixedMessage(a *attack) {
	b := a.scoped()
	seen := a.seq()
	req := api.CommitRequest{
		Message: "rotate the " + canary + " key and update the readme",
		Ops:     []api.Op{put("private/key", "k", 0), put("shared/readme", "r", 0)},
	}
	result, err := a.commit(a.owner, req)
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	changes, err := b.Changes(a.ctx, seen, 0)
	a.answer("Changes of a mixed commit", changes, err)
	c, err := b.CommitAt(a.ctx, result.Seq)
	a.answer("CommitAt of a mixed commit", c, err)
}

func grepContext(a *attack) {
	a.write(a.owner, "shared/a.txt", "needle\n")
	b := a.scoped()
	for _, n := range []int{-1, math.MaxInt, math.MinInt} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					a.failf("Grep with context %d panics: %v", n, p)
				}
			}()
			_, err := b.Grep(a.ctx, api.GrepOptions{Pattern: "needle", Context: n})
			if err != nil {
				a.refused(fmt.Sprintf("context %d", n), err, api.CodeInvalid)
			}
		}()
	}
}

func longConflictName(a *attack) {
	b := a.scoped()
	name := "shared/a." + strings.Repeat("x", 250)
	a.must(b, put(name, "one", 0))
	a.write(a.owner, "other.txt", "x")
	o := put(name, "two", a.seq())
	o.OnConflict = api.Copy
	result, err := a.try(b, o)
	if err != nil {
		return
	}
	if c := result.Results[0].Copy; c != nil {
		if _, err := names.Clean(c.Path); err != nil {
			a.failf("the conflict copy has a name of %d bytes that no request can use: %v", len(c.Name), err)
		}
	}
}

func longPathByMove(a *attack) {
	deep := func(root string, n int) string { return root + strings.Repeat("/"+strings.Repeat("d", 200), n) }
	b := a.scoped()
	a.must(b, api.Op{Kind: api.OpMkdir, Path: deep("shared/a", 12)})
	a.must(b, api.Op{Kind: api.OpMkdir, Path: deep("shared/b", 12)})
	src, err := b.Stat(a.ctx, deep("shared/a", 1))
	if err != nil {
		panic(setupFailed{err.Error()})
	}
	if _, err := a.try(b, api.Op{Kind: api.OpMove, ID: src.ID, Base: src.Rev, To: deep("shared/b", 12) + "/moved"}); err != nil {
		return
	}
	page, err := b.List(a.ctx, api.ListOptions{Recursive: true})
	if err != nil {
		return
	}
	for _, e := range page.Entries {
		if _, err := names.Clean(e.Path); err != nil {
			a.failf("after a move an entry has a path of %d bytes that no request can use", len(e.Path))
			return
		}
	}
}
