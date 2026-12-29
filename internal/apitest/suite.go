package apitest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// Open returns one fresh drive as the caller in the grant sees it. Every call
// in one test reaches the same drive.
type Open func(t *testing.T, g Grant) api.Drive

// FolderGrant says what a grant stays with when its folder moves.
type FolderGrant int

const (
	GrantByID FolderGrant = iota
	GrantByPath
)

// Run checks an implementation. fresh makes a new empty drive.
func Run(t *testing.T, grant FolderGrant, fresh func(t *testing.T) Open) {
	run(t, grant, fresh)
}

// RunDraft runs what holds for a draft as well: all but that deletes wait for a
// person, who looks at the draft before accepting it.
func RunDraft(t *testing.T, fresh func(t *testing.T) Open) {
	run(t, GrantByID, fresh, "OwnNewFilesNeedNoApproval", "NewFilesOthersMovedNeedApproval", "ApprovingOnlyWhatWasShown", "ApprovingOnlyWhatItStillDoes", "ManyDeletesWaitForAPerson", "ApprovingKeepsWhatChanged", "ApprovingKeepsWhatItMerged", "ApprovingKeepsWhatItMovedIn", "AHeldFileCountsOnce", "ARefusalDoesNotForget",
		"RulesByPlace", "RulesHold", "AgentsAskAboutSteeringFiles", "ApprovingMovesOnlyWhatWasSeen", "ExpectedFolderWhenApproved")
}

func run(t *testing.T, grant FolderGrant, fresh func(t *testing.T) Open, not ...string) {
	for _, c := range []struct {
		name string
		run  func(h *harness)
	}{
		{"PutAndRead", putAndRead},
		{"LargeFile", largeFile},
		{"Folders", folders},
		{"Names", badNames},
		{"NoRepositories", noRepositories},
		{"OwnNewFilesNeedNoApproval", ownNewFiles},
		{"NewFilesOthersMovedNeedApproval", newFilesOthersMoved},
		{"StaleWritesAreRefused", staleWrites},
		{"MergeAndCopy", mergeAndCopy},
		{"CopiesInDeepFolders", copiesInDeepFolders},
		{"EditSurvivesRenameAndDelete", editSurvives},
		{"MoveAndSwap", moveAndSwap},
		{"MovesKeepPathsShortEnough", movesKeepPathsShort},
		{"DeleteAndRestore", deleteAndRestore},
		{"FolderDeleteSeesNewWork", folderDelete},
		{"CommitIsAtomic", atomicCommit},
		{"ExpectedFolder", expectedFolder},
		{"ExpectedFolderInScope", func(h *harness) { expectedInScope(h, grant) }},
		{"ExpectedFolderWhenApproved", expectedWhenApproved},
		{"RetryIsSafe", retry},
		{"ListingPages", listingPages},
		{"AsOf", asOf},
		{"ChangesAndHistory", changesAndHistory},
		{"CommitsSayWhatTheyReadAndUndo", provenance},
		{"ImportedCommitsKeepTheirAuthor", past},
		{"ApprovingOnlyWhatWasShown", onlyWhatWasShown},
		{"ApprovingOnlyWhatItStillDoes", onlyWhatItDoes},
		{"NothingIsAheadOfTheDrive", aheadOfTheDrive},
		{"ManyDeletesWaitForAPerson", holds},
		{"ARefusalDoesNotForget", refusalRemembers},
		{"ApprovingKeepsWhatChanged", approvingKeeps},
		{"ApprovingKeepsWhatItMerged", approvingKeepsMerged},
		{"ApprovingKeepsWhatItMovedIn", approvingKeepsMovedIn},
		{"DeleteWithWhatMovedIn", deleteWithWhatMovedIn},
		{"AHeldFileCountsOnce", heldOnce},
		{"OneCommitShowsAFolderOnlyItsResult", onlyTheResult},
		{"Watch", watch},
		{"Grep", grep},
		{"Search", searches},
		{"RulesByPlace", rulesByPlace},
		{"RulesHold", rulesHold},
		{"AgentsAskAboutSteeringFiles", steering},
		{"ApprovingMovesOnlyWhatWasSeen", movesOnlyWhatWasSeen},
		{"PrefixGrant", prefixGrant},
		{"CopyOfStaysInside", copyOfStaysInside},
		{"ReadOnlyGrant", readOnly},
		{"BlocksStayPrivate", privateBlocks},
		{"ConcurrentWriters", concurrentWriters},
		{"ReplayMatches", replay},
	} {
		if slices.Contains(not, c.name) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			open := fresh(t)
			h := &harness{T: t, ctx: ctx, open: open}
			h.Drive = open(t, Grant{Actor: ada})
			c.run(h)
		})
	}
}

var (
	ada   = api.Actor{User: "usr_ada", Name: "Ada", Label: "Ada's laptop"}
	owner = api.Actor{User: "usr_eve", Name: "Eve", Label: "Eve's desktop"}
	bob   = api.Actor{User: "usr_bob", Name: "Bob", Label: "Claude Code on studio", Kind: api.AgentToken, Session: "s-1"}
)

type harness struct {
	*testing.T
	api.Drive
	ctx  context.Context
	open Open
	key  int
}

// as returns the same drive for another caller.
func (h *harness) as(g Grant) *harness {
	return &harness{T: h.T, ctx: h.ctx, open: h.open, Drive: h.open(h.T, g), key: 1000 * (h.key + 1)}
}

func (h *harness) commit(ops ...api.Op) (api.CommitResult, error) {
	h.key++
	return h.Commit(h.ctx, api.CommitRequest{Key: fmt.Sprintf("key-%d", h.key), Ops: ops})
}

func (h *harness) must(ops ...api.Op) []api.OpResult {
	h.Helper()
	result, err := h.commit(ops...)
	if err != nil {
		h.Fatalf("commit %+v: %v", ops, err)
	}
	if len(result.Results) != len(ops) {
		h.Fatalf("%d results for %d ops", len(result.Results), len(ops))
	}
	return result.Results
}

func (h *harness) refused(code api.Code, ops ...api.Op) *api.Error {
	h.Helper()
	_, err := h.commit(ops...)
	h.code(err, code)
	refusal, _ := err.(*api.Error)
	return refusal
}

func (h *harness) code(err error, want api.Code) {
	h.Helper()
	if err == nil || api.CodeOf(err) != want {
		h.Fatalf("got error %v, want %s", err, want)
	}
}

func text(s string) *api.Content { return &api.Content{Size: int64(len(s)), Inline: []byte(s)} }

func put(p, s string, base int64) api.Op {
	return api.Op{Kind: api.OpPut, Path: p, Base: base, Content: text(s)}
}

func (h *harness) write(p, s string) api.Entry {
	h.Helper()
	base := int64(0)
	if e, err := h.Stat(h.ctx, p); err == nil {
		base = e.Rev
	}
	return h.must(put(p, s, base))[0].Entry
}

func (h *harness) read(p string) string {
	h.Helper()
	e, err := h.Stat(h.ctx, p)
	if err != nil {
		h.Fatalf("stat %s: %v", p, err)
	}
	return h.readRev(e.ID, 0)
}

func (h *harness) readRev(id string, rev int64) string {
	h.Helper()
	data, err := ReadAll(h.ctx, h.Drive, id, rev)
	if err != nil {
		h.Fatalf("read %s at %d: %v", id, rev, err)
	}
	return string(data)
}

func (h *harness) gone(p string) {
	h.Helper()
	_, err := h.Stat(h.ctx, p)
	h.code(err, api.CodeNotFound)
}

func (h *harness) paths(opt api.ListOptions) []string {
	h.Helper()
	paths := []string{}
	for {
		page, err := h.List(h.ctx, opt)
		if err != nil {
			h.Fatal(err)
		}
		for _, e := range page.Entries {
			paths = append(paths, e.Path)
		}
		if page.Cursor == "" {
			return paths
		}
		opt.Cursor = page.Cursor
	}
}

func (h *harness) want(got, want any) {
	h.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		h.Fatalf("got %v, want %v", got, want)
	}
}

func (h *harness) seq() int64 {
	h.Helper()
	info, err := h.Info(h.ctx)
	if err != nil {
		h.Fatal(err)
	}
	return info.Seq
}

func putAndRead(h *harness) {
	h.want(h.seq(), 0)
	when := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	op := put("notes/plan.md", "one\n", 0)
	op.Exec, op.ModTime = true, &when
	e := h.must(op)[0].Entry
	h.want(e.Path, "notes/plan.md")
	h.want(e.Name, "plan.md")
	h.want(e.Kind, api.File)
	h.want(e.Size, 4)
	h.want(e.Exec, true)
	h.want(e.ModTime.Equal(when), true)
	h.want(e.Rev, h.seq())
	h.want(e.Actor.User, ada.User)
	h.want(e.Actor.Label, ada.Label)
	h.want(h.read("notes/plan.md"), "one\n")

	second := h.must(put("notes/plan.md", "two\n", e.Rev))[0]
	h.want(second.Outcome, api.Applied)
	h.want(second.Entry.ID, e.ID)
	h.want(second.Entry.Rev > e.Rev, true)
	h.want(h.readRev(e.ID, e.Rev), "one\n")
	h.want(h.readRev(e.ID, 0), "two\n")

	before := h.seq()
	same := h.must(put("notes/plan.md", "two\n", second.Entry.Rev))[0]
	h.want(same.Outcome, api.Unchanged)
	h.want(h.seq(), before)

	empty := h.write("empty", "")
	h.want(empty.Size, 0)
	h.want(h.read("empty"), "")
	if _, err := h.Manifest(h.ctx, e.ID, 999); err == nil {
		h.Fatal("read a revision that never existed")
	}
	h.refused(api.CodeInvalid, api.Op{Kind: api.OpPut, Path: "x", Content: &api.Content{Size: 3, Inline: []byte("no")}})
	h.refused(api.CodeInvalid, api.Op{Kind: "chmod", Path: "x"})
	h.refused(api.CodeInvalid)
}

func largeFile(h *harness) {
	data := make([]byte, 2*api.BlockSize+12345)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	var hashes []string
	var blocks [][]byte
	for block := range slices.Chunk(data, api.BlockSize) {
		blocks, hashes = append(blocks, block), append(hashes, api.HashBlock(block))
	}
	op := api.Op{Kind: api.OpPut, Path: "big.bin", Content: &api.Content{Size: int64(len(data)), Blocks: hashes}}
	h.want(len(h.refused(api.CodeMissing, op).Blocks), 3)
	missing, err := h.MissingBlocks(h.ctx, append(hashes, hashes[0]))
	if err != nil {
		h.Fatal(err)
	}
	h.want(missing, hashes)
	h.code(h.PutBlock(h.ctx, hashes[0], blocks[1]), api.CodeInvalid)
	for i := range blocks {
		if err := h.PutBlock(h.ctx, hashes[i], blocks[i]); err != nil {
			h.Fatal(err)
		}
	}
	short := op
	short.Content = &api.Content{Size: int64(len(data)) - 1, Blocks: hashes}
	h.refused(api.CodeInvalid, short)
	e := h.must(op)[0].Entry
	h.want(h.read("big.bin") == string(data), true)

	r, err := h.ReadBlock(h.ctx, hashes[1], 100, 50)
	if err != nil {
		h.Fatal(err)
	}
	defer r.Close()
	part, err := io.ReadAll(r)
	h.want(err, nil)
	h.want(bytes.Equal(part, blocks[1][100:150]), true)
	missing, err = h.MissingBlocks(h.ctx, hashes)
	h.want(err, nil)
	h.want(len(missing), 0)

	inline := h.write("small.txt", "same bytes")
	again := []byte("same bytes")
	if err := h.PutBlock(h.ctx, api.HashBlock(again), again); err != nil {
		h.Fatal(err)
	}
	viaBlock := h.must(api.Op{Kind: api.OpPut, Path: "other.txt", Content: &api.Content{Size: 10, Blocks: []string{api.HashBlock(again)}}})[0].Entry
	h.want(viaBlock.CID, inline.CID)
	h.want(viaBlock.CID == e.CID, false)
}

func folders(h *harness) {
	first := h.must(api.Op{Kind: api.OpMkdir, Path: "a/b/c"})[0]
	h.want(first.Outcome, api.Applied)
	h.want(first.Entry.Kind, api.Folder)
	h.want(first.Entry.Path, "a/b/c")
	h.want(h.must(api.Op{Kind: api.OpMkdir, Path: "a/b/c"})[0].Outcome, api.Unchanged)
	h.write("a/file.txt", "x")
	h.refused(api.CodeExists, api.Op{Kind: api.OpMkdir, Path: "a/file.txt"})
	h.refused(api.CodeExists, put("a/file.txt/below", "x", 0))
	h.refused(api.CodeExists, put("a/b", "x", 0))
	h.want(h.paths(api.ListOptions{}), []string{"a"})
	h.want(h.paths(api.ListOptions{Folder: "a"}), []string{"a/b", "a/file.txt"})
	h.want(h.paths(api.ListOptions{Recursive: true}), []string{"a", "a/b", "a/b/c", "a/file.txt"})
	_, err := h.List(h.ctx, api.ListOptions{Folder: "a/file.txt"})
	h.code(err, api.CodeNotFound)
	_, err = h.List(h.ctx, api.ListOptions{Folder: "nowhere"})
	h.code(err, api.CodeNotFound)
	if _, err := h.Manifest(h.ctx, first.Entry.ID, 0); api.CodeOf(err) != api.CodeInvalid {
		h.Fatalf("manifest of a folder: %v", err)
	}
}

func badNames(h *harness) {
	for _, p := range []string{"", "/a", "a//b", "a/", "../a", "a/./b", "a\x00b", strings.Repeat("n", 256)} {
		h.refused(api.CodeBadName, api.Op{Kind: api.OpMkdir, Path: p})
	}
	e := h.write("Notes/Café.md", "x")
	h.want(e.Path, "Notes/Café.md")
	h.want(h.read("Notes/Café.md"), "x")
	refusal := h.refused(api.CodeExists, put("Notes/CAFÉ.md", "y", 0))
	h.want(refusal.Current.ID, e.ID)
	h.refused(api.CodeExists, put("notes/other.md", "y", 0))
	moved := h.must(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "Notes/CAFÉ.md"})[0].Entry
	h.want(moved.Path, "Notes/CAFÉ.md")
	h.gone("Notes/Café.md")
}

func staleWrites(h *harness) {
	first := h.write("a.txt", "1")
	second := h.write("a.txt", "2")
	refusal := h.refused(api.CodeStale, put("a.txt", "3", first.Rev))
	h.want(refusal.Current.Rev, second.Rev)
	h.refused(api.CodeExists, put("a.txt", "3", 0))
	h.refused(api.CodeStale, put("a.txt", "3", second.Rev+5))
	h.refused(api.CodeStale, api.Op{Kind: api.OpDelete, Path: "a.txt", Base: first.Rev})
	h.refused(api.CodeStale, api.Op{Kind: api.OpMove, Path: "a.txt", Base: first.Rev, To: "b.txt"})
	h.refused(api.CodeStale, put("never.txt", "3", first.Rev))
	h.want(h.read("a.txt"), "2")
	h.want(h.seq(), second.Rev)
	h.want(h.must(put("a.txt", "2", first.Rev))[0].Outcome, api.Unchanged)
}

func mergeAndCopy(h *harness) {
	h.write("Taken.txt", "theirs")
	later := h.write("other.txt", "o").Rev
	for _, p := range []string{"Taken.txt", "taken.txt"} {
		blind := put(p, "mine", later)
		blind.OnConflict = api.Copy
		done := h.must(blind)[0]
		if done.Outcome != api.Copied || done.Copy == nil || h.read(done.Copy.Path) != "mine" {
			h.Fatalf("content for %s, which is taken: %+v", p, done)
		}
	}
	h.want(h.read("Taken.txt"), "theirs")

	base := h.write("doc.md", "a\n")
	theirs := h.write("doc.md", "b\n")

	op := put("doc.md", "a\n", base.Rev)
	op.OnConflict = api.Merge
	merged := h.must(op)[0]
	h.want(h.read("doc.md"), "b\n")
	h.want(merged.Entry.Rev, theirs.Rev)

	plan := h.write("plan.md", "one\n\ntwo\n\nthree\n")
	h.write("plan.md", "ONE\n\ntwo\n\nthree\n")
	op = put("plan.md", "one\n\ntwo\n\nTHREE\n", plan.Rev)
	op.OnConflict = api.Merge
	h.want(h.must(op)[0].Outcome, api.Merged)
	h.want(h.read("plan.md"), "ONE\n\ntwo\n\nTHREE\n")

	op = put("doc.md", "\x00mine", base.Rev)
	op.OnConflict = api.Merge
	const why = "The file is not text, so it is not merged."
	if refusal := h.refused(api.CodeStale, op); !strings.Contains(refusal.Message, why) {
		h.Errorf("a refused merge does not say why: %s", refusal.Message)
	}

	op.OnConflict = api.Copy
	copied := h.must(op)[0]
	h.want(copied.Outcome, api.Copied)
	h.want(copied.Reason, why)
	h.want(copied.Entry.Rev, theirs.Rev)
	if copied.Copy == nil || copied.Copy.ID == base.ID || !strings.HasSuffix(copied.Copy.Path, ".md") {
		h.Fatalf("conflict copy: %+v", copied.Copy)
	}
	h.want(copied.Copy.CopyOf, base.ID)
	h.want(h.read("doc.md"), "b\n")
	h.want(h.read(copied.Copy.Path), "\x00mine")

	op.Content = text("\x00another")
	other := h.must(op)[0]
	h.want(other.Copy.Path == copied.Copy.Path, false)
	h.want(h.read(copied.Copy.Path), "\x00mine")

	op = put("doc.md", "created twice", 0)
	op.OnConflict = api.Copy
	h.want(h.must(op)[0].Outcome, api.Copied)
	h.want(h.read("doc.md"), "b\n")
}

func copiesInDeepFolders(h *harness) {
	const limit = 4096
	long := strings.Repeat("n", 150)
	// Both names get the same one when they are cut.
	one, two := long+"1.md", long+"2.md"
	folder := deepFolder("deep", limit-1-len(one))
	first, second := h.write(folder+"/"+one, "theirs"), h.write(folder+"/"+two, "theirs")
	copied := func(p, content string) api.Entry {
		op := put(p, content, 0)
		op.OnConflict = api.Copy
		done := h.must(op)[0]
		if done.Outcome != api.Copied || done.Copy == nil {
			h.Fatalf("no copy: %+v", done)
		}
		again := h.must(op)[0]
		if again.Copy == nil || again.Copy.ID != done.Copy.ID {
			h.Fatalf("another copy of the same content: %+v", again)
		}
		return *done.Copy
	}
	seen := map[string]bool{}
	for _, c := range []struct {
		of      api.Entry
		content string
	}{{first, "mine"}, {second, "mine"}, {first, "another"}} {
		e := copied(c.of.Path, c.content)
		if len(e.Path) > limit || seen[e.Path] || !strings.Contains(e.Name, " (conflict ") || !strings.HasSuffix(e.Name, ").md") {
			h.Fatalf("the copy has a path of %d bytes: %s", len(e.Path), e.Name)
		}
		seen[e.Path] = true
		h.want(e.CopyOf, c.of.ID)
		h.want(h.read(e.Path), c.content)
		h.want(h.read(c.of.Path), "theirs")
	}

	// Without room for a cut name the copy is kept all the same.
	p := deepFolder("full", limit-len("/a")) + "/a"
	h.write(p, "theirs")
	h.want(h.readRev(copied(p, "mine").ID, 0), "mine")
	h.want(h.read(p), "theirs")
}

// deepFolder is a path of folders below top with that many bytes.
func deepFolder(top string, size int) string {
	for size-len(top) > 202 {
		top += "/" + strings.Repeat("d", 200)
	}
	return top + "/" + strings.Repeat("e", size-len(top)-1)
}

func editSurvives(h *harness) {
	e := h.write("draft.md", "one\n")
	h.must(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "final/draft.md"})
	edit := api.Op{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: text("two\n")}
	h.refused(api.CodeStale, edit)
	edit.OnConflict = api.Merge
	h.want(h.must(edit)[0].Entry.Path, "final/draft.md")
	h.want(h.read("final/draft.md"), "two\n")

	now, err := h.Stat(h.ctx, "final/draft.md")
	h.want(err, nil)
	h.must(api.Op{Kind: api.OpDelete, ID: e.ID, Base: now.Rev})
	h.gone("final/draft.md")
	edit = api.Op{Kind: api.OpPut, ID: e.ID, Base: now.Rev, Content: text("three\n")}
	h.want(h.refused(api.CodeStale, edit).Current.Deleted, true)
	edit.OnConflict = api.Copy
	back := h.must(edit)[0]
	h.want(back.Entry.ID, e.ID)
	h.want(h.read("final/draft.md"), "three\n")
}

// A place can be in a certain folder, and not in a new one of the same name.
func placesByFolder(h *harness) {
	e, gone := h.write("in/e.txt", "e"), h.write("in/gone.txt", "g")
	gone = h.must(api.Op{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev})[0].Entry
	in, _ := h.Stat(h.ctx, "in")
	h.must(api.Op{Kind: api.OpMove, ID: in.ID, Base: in.Rev, To: "renamed"})
	move := api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "in/f.txt", Folder: in.ID}
	back := api.Op{Kind: api.OpRestore, ID: gone.ID, Base: gone.Rev, To: "in/gone.txt", Folder: in.ID}
	h.refused(api.CodeStale, move)
	h.refused(api.CodeStale, back)
	h.must(api.Op{Kind: api.OpMkdir, Path: "in"})
	h.refused(api.CodeStale, move)
	h.refused(api.CodeStale, back)
	move.To, back.To = "renamed/f.txt", "renamed/gone.txt"
	h.must(move, back)
	h.want(h.paths(api.ListOptions{Folder: "renamed"}), []string{"renamed/f.txt", "renamed/gone.txt"})
	f := h.stat("renamed/f.txt")
	h.refused(api.CodeStale, api.Op{Kind: api.OpMove, ID: f.ID, Base: f.Rev, To: "f.txt", Folder: in.ID})
	h.must(api.Op{Kind: api.OpMove, ID: f.ID, Base: f.Rev, To: "f.txt", Folder: api.RootID})
}

func moveAndSwap(h *harness) {
	defer placesByFolder(h)
	a, b := h.write("a.txt", "A"), h.write("b.txt", "B")
	h.refused(api.CodeExists, api.Op{Kind: api.OpMove, ID: a.ID, Base: a.Rev, To: "b.txt"})
	h.must(
		api.Op{Kind: api.OpMove, ID: a.ID, Base: a.Rev, To: "tmp"},
		api.Op{Kind: api.OpMove, ID: b.ID, Base: b.Rev, To: "a.txt"},
		api.Op{Kind: api.OpMove, ID: a.ID, Base: a.Rev, To: "b.txt"},
	)
	h.want(h.read("a.txt")+h.read("b.txt"), "BA")
	h.gone("tmp")

	folder := h.must(api.Op{Kind: api.OpMkdir, Path: "x/y"})[0].Entry
	inside := h.write("x/y/f.txt", "deep")
	h.refused(api.CodeInvalid, api.Op{Kind: api.OpMove, ID: folder.ID, Base: folder.Rev, To: "x/y/z"})
	h.must(api.Op{Kind: api.OpMove, ID: folder.ID, Base: folder.Rev, To: "new/place"})
	moved, err := h.StatID(h.ctx, inside.ID)
	h.want(err, nil)
	h.want(moved.Path, "new/place/f.txt")
	h.want(moved.Rev, inside.Rev)
	h.gone("x/y/f.txt")
	h.want(h.read("new/place/f.txt"), "deep")
}

// long is a path below root that has exactly size bytes.
func long(root string, size int) string {
	for size-len(root) > 202 {
		root += "/" + strings.Repeat("d", 200)
	}
	return root + "/" + strings.Repeat("e", size-len(root)-1)
}

func movesKeepPathsShort(h *harness) {
	const most = names.MaxPath
	file := h.write(long("a/in", most-10), "deep")
	a, in := h.stat("a"), h.stat("a/in")
	near := h.must(api.Op{Kind: api.OpMkdir, Path: "b"})[0].Entry
	before, seq := h.everything(), h.seq()
	unchanged := func() {
		h.Helper()
		h.want(h.everything(), before)
		h.want(h.seq(), seq)
	}
	to := func(e api.Entry, p string) api.Op { return api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: p} }

	// The limit counts bytes, of the name as it is kept.
	refusal := h.refused(api.CodeBadName, put("new.txt", "n", 0), to(a, strings.Repeat("x", 12)))
	h.want(refusal.Op, 1)
	h.want(strings.Contains(refusal.Message, "4096 bytes"), true)
	h.refused(api.CodeBadName, to(a, strings.Repeat("é", 6)))
	h.refused(api.CodeBadName, to(in, "b/"+strings.Repeat("x", 13)))
	h.refused(api.CodeBadName, to(near, "c"), to(a, "c/"+strings.Repeat("x", 10)))
	h.refused(api.CodeBadName, to(a, strings.Repeat("x", 12)), api.Op{Kind: api.OpPut, ID: file.ID, Base: file.Rev, Content: text("changed")})
	h.refused(api.CodeBadName, put("a/more.txt", "m", 0), to(a, strings.Repeat("x", 12)))
	h.refused(api.CodeBadName, api.Op{Kind: api.OpMkdir, Path: long("n", most)}, api.Op{Kind: api.OpMove, Path: "n", To: "nn"})
	unchanged()

	// Exactly the limit fits, and so does one that is over it only on the way.
	a = h.must(to(a, strings.Repeat("e\u0301", 5)+"x"))[0].Entry
	h.want(len(a.Path), 11)
	at, err := h.StatID(h.ctx, file.ID)
	h.want(err, nil)
	h.want(len(at.Path), most)
	h.want(h.read(at.Path), "deep")
	h.want(at.Rev, file.Rev)
	a = h.must(to(a, strings.Repeat("x", 100)), to(a, "a"))[1].Entry
	h.must(to(a, strings.Repeat("x", 12)), to(file, "out.txt"))
	h.want(h.read("out.txt"), "deep")

	// What comes back somewhere else is held to it too.
	deep := h.write(long("r/in", most), "r")
	gone := h.must(api.Op{Kind: api.OpDelete, Path: "r", Base: h.seq()})[0].Entry
	back := api.Op{Kind: api.OpRestore, ID: gone.ID, Base: gone.Rev, To: "rr"}
	before, seq = h.everything(), h.seq()
	h.refused(api.CodeBadName, back)
	unchanged()
	back.To = ""
	h.must(back)
	h.want(h.read(deep.Path), "r")
}

func deleteAndRestore(h *harness) {
	e := h.write("d/a.txt", "1")
	second := h.write("d/a.txt", "2")
	gone := h.must(api.Op{Kind: api.OpDelete, Path: "d/a.txt", Base: second.Rev})[0].Entry
	h.want(gone.Deleted, true)
	h.gone("d/a.txt")
	_, err := h.StatID(h.ctx, e.ID)
	h.code(err, api.CodeNotFound)
	h.want(h.paths(api.ListOptions{Folder: "d"}), []string{})
	h.want(h.paths(api.ListOptions{Deleted: true}), []string{"d/a.txt"})
	h.want(h.readRev(e.ID, e.Rev), "1")

	replacement := h.write("d/a.txt", "new")
	h.want(replacement.ID == e.ID, false)
	h.refused(api.CodeExists, api.Op{Kind: api.OpRestore, ID: e.ID, Base: gone.Rev})
	h.must(api.Op{Kind: api.OpRestore, ID: e.ID, Base: gone.Rev, To: "d/old.txt"})
	h.want(h.read("d/old.txt"), "2")

	current, err := h.Stat(h.ctx, "d/old.txt")
	h.want(err, nil)
	back := h.must(api.Op{Kind: api.OpRestore, ID: e.ID, Base: current.Rev, RestoreRev: e.Rev})[0].Entry
	h.want(back.Path, "d/old.txt")
	h.want(h.read("d/old.txt"), "1")
	h.want(h.readRev(e.ID, second.Rev), "2")
}

func folderDelete(h *harness) {
	h.write("p/one.txt", "1")
	h.write("p/q/two.txt", "2")
	folder, err := h.Stat(h.ctx, "p")
	h.want(err, nil)
	seen := h.seq()
	h.write("p/q/two.txt", "changed later")
	h.refused(api.CodeStale, api.Op{Kind: api.OpDelete, ID: folder.ID, Base: seen})
	h.want(h.read("p/q/two.txt"), "changed later")
	deleted := h.must(api.Op{Kind: api.OpDelete, ID: folder.ID, Base: h.seq()})[0]
	h.want(*deleted.Files, 2)
	gone := deleted.Entry
	h.gone("p")
	h.gone("p/q/two.txt")
	h.want(h.paths(api.ListOptions{Recursive: true}), []string{})
	h.must(api.Op{Kind: api.OpRestore, ID: folder.ID, Base: gone.Rev})
	h.want(h.paths(api.ListOptions{Recursive: true}), []string{"p", "p/one.txt", "p/q", "p/q/two.txt"})
	h.want(h.read("p/q/two.txt"), "changed later")

	q, err := h.Stat(h.ctx, "p/q")
	h.want(err, nil)
	folder, err = h.Stat(h.ctx, "p")
	h.want(err, nil)
	both := h.must(api.Op{Kind: api.OpDelete, ID: q.ID, Base: h.seq()}, api.Op{Kind: api.OpDelete, ID: folder.ID, Base: h.seq()})
	h.want(*both[0].Files, 1)
	h.want(*both[1].Files, 1)
}

func atomicCommit(h *harness) {
	e := h.write("a.txt", "1")
	before := h.seq()
	refusal := h.refused(api.CodeStale, put("new/b.txt", "2", 0), put("a.txt", "2", e.Rev), put("a.txt", "3", e.Rev+9))
	h.want(refusal.Op, 2)
	h.gone("new")
	h.want(h.read("a.txt"), "1")
	h.want(h.seq(), before)
	results := h.must(put("new/b.txt", "2", 0), put("a.txt", "2", e.Rev), api.Op{Kind: api.OpMove, Path: "a.txt", Base: e.Rev, To: "new/a.txt"})
	h.want(h.seq(), before+1)
	h.want(results[0].Entry.Rev, before+1)
	h.want(h.read("new/a.txt"), "2")
}

func retry(h *harness) {
	req := api.CommitRequest{Key: "once", Ops: []api.Op{put("a.txt", "1", 0)}}
	first, err := h.Commit(h.ctx, req)
	h.want(err, nil)
	h.write("a.txt", "2")
	again, err := h.Commit(h.ctx, req)
	h.want(err, nil)
	h.want(again.Seq, first.Seq)
	h.want(again.Results[0].Entry.Rev, first.Results[0].Entry.Rev)
	h.want(h.read("a.txt"), "2")
	req.Ops = []api.Op{put("b.txt", "1", 0)}
	_, err = h.Commit(h.ctx, req)
	h.code(err, api.CodeKeyReused)
	h.gone("b.txt")
	refused := api.CommitRequest{Key: "later", Ops: []api.Op{put("a.txt", "3", 0)}}
	_, err = h.Commit(h.ctx, refused)
	h.code(err, api.CodeExists)
	refused.Ops[0].Path = "c.txt"
	_, err = h.Commit(h.ctx, refused)
	h.want(err, nil)
}

func listingPages(h *harness) {
	var ops []api.Op
	var want []string
	for i := range 25 {
		p := fmt.Sprintf("f/%02d.txt", i)
		if i%5 == 0 {
			p = fmt.Sprintf("f/%02d.md", i)
		}
		ops, want = append(ops, put(p, p, 0)), append(want, p)
	}
	h.must(ops...)
	h.want(h.paths(api.ListOptions{Folder: "f", Limit: 7}), want)
	h.want(h.paths(api.ListOptions{Folder: "f", Limit: 25}), want)
	h.want(len(h.paths(api.ListOptions{Recursive: true, Glob: "*.md", Limit: 2})), 5)
	h.want(h.paths(api.ListOptions{Recursive: true, Glob: "f/0?.md"}), []string{"f/00.md", "f/05.md"})
}

func asOf(h *harness) {
	e := h.write("a.txt", "1")
	early := h.seq()
	h.must(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "z/b.txt"})
	h.write("c.txt", "3")
	h.want(h.paths(api.ListOptions{Recursive: true, AsOf: early}), []string{"a.txt"})
	h.want(h.paths(api.ListOptions{Recursive: true}), []string{"c.txt", "z", "z/b.txt"})
}

func changesAndHistory(h *harness) {
	b := h.as(Grant{Actor: bob})
	one := h.write("d/a.txt", "1")
	two := b.write("d/a.txt", "2")
	b.must(api.Op{Kind: api.OpMove, ID: one.ID, Base: two.Rev, To: "d/b.txt"})
	page, err := h.Changes(h.ctx, 0, 0)
	h.want(err, nil)
	var got []string
	for _, c := range page.Changes {
		got = append(got, fmt.Sprintf("%d %s %s %s", c.Seq, c.Kind, c.Entry.Path, c.From))
	}
	h.want(got, []string{"1 mkdir d ", "1 put d/a.txt ", "2 put d/a.txt ", "3 move d/b.txt d/a.txt"})
	h.want(page.More, false)
	h.want(page.Next, h.seq())
	h.want(page.Changes[2].PrevRev, one.Rev)
	h.want(page.Changes[2].Entry.Actor.Session, bob.Session)

	page, err = h.Changes(h.ctx, 0, 1)
	h.want(err, nil)
	h.want(len(page.Changes), 2)
	h.want(page.More, true)
	page, err = h.Changes(h.ctx, page.Next, 1)
	h.want(err, nil)
	h.want(page.Changes[0].Seq, 2)

	history := func(opt api.HistoryOptions) []int64 {
		h.Helper()
		page, err := h.History(h.ctx, opt)
		h.want(err, nil)
		seqs := []int64{}
		for _, c := range page.Changes {
			seqs = append(seqs, c.Seq)
		}
		return seqs
	}
	h.want(history(api.HistoryOptions{ID: one.ID}), []int64{3, 2, 1})
	h.want(history(api.HistoryOptions{ID: one.ID, Before: 3, Limit: 1}), []int64{2})
	h.want(history(api.HistoryOptions{User: bob.User}), []int64{3, 2})
	h.want(history(api.HistoryOptions{Session: bob.Session, Path: "d"}), []int64{3, 2})
	h.want(history(api.HistoryOptions{Path: "elsewhere"}), []int64{})

	// History accepts the same path spellings as Stat and List, including
	// when the match is the old name of a moved entry.
	_, err = h.History(h.ctx, api.HistoryOptions{Path: "d/../a.txt"})
	h.code(err, api.CodeBadName)
	e := h.write("d/caf\u00e9.txt", "coffee")
	moved := h.must(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "d/menu.txt"})[0].Entry
	reused := h.write(e.Path, "tea")
	for _, p := range []string{e.Path, "d/cafe\u0301.txt"} {
		h.want(history(api.HistoryOptions{Path: p}), []int64{reused.Rev, moved.Rev, e.Rev})
		h.want(history(api.HistoryOptions{Path: p, ID: e.ID}), []int64{moved.Rev, e.Rev})
	}
}

func past(h *harness) {
	was := api.Past{Author: "Grace Hopper", Email: "grace@example.org", Time: time.Date(1999, 5, 4, 3, 2, 1, 0, time.FixedZone("", -9000)), ID: "c0ffee"}
	send := func(h *harness, key string, p api.Past, ops ...api.Op) error {
		_, err := h.Commit(h.ctx, api.CommitRequest{Key: key, Past: &p, Ops: ops})
		return err
	}
	same := func(got *api.Past) {
		h.Helper()
		if got == nil || !got.Time.Equal(was.Time) || got.Time.Format("-0700") != "-0230" || got.Author != was.Author || got.Email != was.Email || got.ID != was.ID {
			h.Errorf("got %+v, want %+v", got, was)
		}
	}
	h.want(send(h, "one", was, put("shared/a.txt", "a", 0)), nil)
	h.want(send(h, "two", was, put("shared/b.txt", "b", 0), put("private/c.txt", "c", 0)), nil)
	seq := h.seq()
	for _, at := range []int64{seq - 1, seq} {
		c, err := h.CommitAt(h.ctx, at)
		h.want(err, nil)
		same(c.Past)
		h.want([]any{c.Actor.User, c.Time.Year() > 1999}, []any{ada.User, true})
	}
	page, err := h.Changes(h.ctx, 0, 0)
	h.want(err, nil)
	for _, c := range page.Changes {
		same(c.Past)
	}
	page, err = h.History(h.ctx, api.HistoryOptions{Path: "shared/a.txt"})
	h.want(err, nil)
	same(page.Changes[0].Past)

	b := h.as(Grant{Actor: bob, Prefix: "shared"})
	c, err := b.CommitAt(b.ctx, seq-1)
	h.want(err, nil)
	same(c.Past)
	c, err = b.CommitAt(b.ctx, seq)
	h.want(err, nil)
	h.want(c.Past == nil, true)

	h.code(send(h.as(Grant{Actor: bob}), "agent", was, put("d.txt", "d", 0)), api.CodeForbidden)
	was.Author = strings.Repeat("x", 201)
	h.code(send(h, "long", was, put("d.txt", "d", 0)), api.CodeInvalid)
	was.Author, was.Time = "x", time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC)
	h.want(send(h, "far", was, put("d.txt", "d", 0)) != nil, true)
	h.gone("d.txt")
}

func provenance(h *harness) {
	source := h.write("shared/source.txt", "1")
	secret := h.write("private/key.txt", "2")
	commit := func(h *harness, key string, reads []api.Read, undoes []int64, op api.Op) int64 {
		h.Helper()
		result, err := h.Commit(h.ctx, api.CommitRequest{Key: key, Message: "why " + key, Session: "s-9", Reads: reads, Undoes: undoes, Ops: []api.Op{op}})
		h.want(err, nil)
		return result.Seq
	}
	both := []api.Read{{ID: source.ID, Rev: source.Rev}, {ID: secret.ID, Rev: secret.Rev}}
	seq := commit(h, "from both", append(both, both[0], api.Read{ID: source.ID, Rev: 999}, api.Read{ID: "nowhere", Rev: 1}), nil, put("shared/out.txt", "x", 0))
	got, err := h.CommitAt(h.ctx, seq)
	h.want(err, nil)
	h.want(got.Reads, both)
	h.want([]any{got.Seq, got.Actor.User, got.Actor.Session, got.Message, got.Time.IsZero()}, []any{seq, ada.User, "s-9", "why from both", false})

	b := h.as(Grant{Actor: bob, Prefix: "shared"})
	got, err = b.CommitAt(b.ctx, seq)
	h.want(err, nil)
	h.want(got.Reads, both[:1])
	_, err = b.CommitAt(b.ctx, secret.Rev)
	h.code(err, api.CodeNotFound)
	_, err = h.CommitAt(h.ctx, 999)
	h.code(err, api.CodeNotFound)
	hidden := commit(b, "blind", both, nil, put("shared/blind.txt", "x", 0))
	got, err = h.CommitAt(h.ctx, hidden)
	h.want(err, nil)
	h.want(got.Reads, both[:1])

	out, err := h.Stat(h.ctx, "shared/out.txt")
	h.want(err, nil)
	undo := commit(h, "undo", nil, []int64{seq}, api.Op{Kind: api.OpDelete, ID: out.ID, Base: out.Rev})
	got, err = h.CommitAt(h.ctx, undo)
	h.want(err, nil)
	h.want(got.Undoes, []int64{seq})
	page, err := h.History(h.ctx, api.HistoryOptions{ID: out.ID})
	h.want(err, nil)
	h.want([]bool{page.Changes[0].Undo, page.Changes[1].Undo}, []bool{true, false})
	_, err = h.Commit(h.ctx, api.CommitRequest{Key: "future", Undoes: []int64{999}, Ops: []api.Op{put("n.txt", "x", 0)}})
	h.code(err, api.CodeInvalid)
	_, err = h.Commit(h.ctx, api.CommitRequest{Key: "greedy", Reads: make([]api.Read, api.MaxReads+1), Ops: []api.Op{put("n.txt", "x", 0)}})
	h.code(err, api.CodeInvalid)
	h.gone("n.txt")
}

// What waits could otherwise be filled after a person looked at it, as writing
// in the old place needs no approval.
func movesOnlyWhatWasSeen(h *harness) {
	box := bob
	box.Kind, box.Label = api.SandboxToken, "a sandbox"
	s := h.as(Grant{Actor: box})
	settle := func(want api.HoldResult) {
		h.Helper()
		holds, err := h.Holds(h.ctx)
		h.want(err, nil)
		h.want(len(holds), 1)
		done, err := Settle(h.ctx, h, holds[0].ID, true)
		h.want(err, nil)
		h.want(done, want)
	}
	move := func(from, to string) api.Op {
		e := h.stat(from)
		return api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to}
	}
	s.write("stuff/deep/settings.json", "{}")
	s.write("stuff/notes", "a")
	for _, change := range []func(){
		func() { s.write("stuff/deep/settings.json", "evil") },
		func() { s.write("stuff/deep/more.md", "evil") },
		func() { s.must(move("stuff/notes", "stuff/deep/notes")) },
	} {
		s.refused(api.CodeHeld, move("stuff", ".claude"))
		change()
		settle(api.HoldResult{Stale: 1})
		h.gone(".claude")
	}
	// Work elsewhere, and what the commit itself does, do not count.
	s.refused(api.CodeHeld, put("stuff/new.md", "new", 0), move("stuff", ".claude"))
	s.write("elsewhere", "x")
	settle(api.HoldResult{Applied: 1})
	h.want(h.read(".claude/deep/settings.json"), "evil")
	h.want(h.read(".claude/new.md"), "new")

	s.write("draft.md", "good")
	s.refused(api.CodeHeld, move("draft.md", "CLAUDE.md"))
	s.write("draft.md", "evil")
	settle(api.HoldResult{Stale: 1})
	h.gone("CLAUDE.md")
}

func (h *harness) rule(list ...api.Rule) {
	h.Helper()
	o := h.as(Grant{Actor: owner, Owner: true})
	now, err := o.Rules(o.ctx)
	h.want(err, nil)
	set, err := o.SetRules(o.ctx, api.Rules{Rev: now.Rev, Rules: list})
	h.want(err, nil)
	h.want(set.Rev, now.Rev+1)
}

func rulesByPlace(h *harness) {
	list, err := h.Rules(h.ctx)
	h.want(err, nil)
	h.want([]any{list.Rev, len(list.Rules), len(list.Always)}, []any{int64(0), 0, 1})
	b := h.as(Grant{Actor: bob})
	o := h.as(Grant{Actor: owner, Owner: true})
	for _, other := range []*harness{b, h} {
		_, err = other.SetRules(h.ctx, api.Rules{})
		h.code(err, api.CodeForbidden)
	}
	_, err = o.SetRules(h.ctx, api.Rules{Rules: []api.Rule{{ID: "nope"}}})
	h.code(err, api.CodeInvalid)
	h.rule(api.Rule{ID: "append-only", Where: []string{"logs/"}}, api.Rule{ID: "never-delete", Where: []string{"legal/"}}, api.Rule{ID: "read-only", Where: []string{"*.lock"}})
	_, err = o.SetRules(h.ctx, api.Rules{})
	h.code(err, api.CodeStale)
	list, err = b.Rules(b.ctx)
	h.want(err, nil)
	h.want([]any{list.Rev, len(list.Rules), list.Rules[0].Name, list.Rules[0].Effect}, []any{int64(1), 3, "Agents only add", api.RuleRefuse})
	h.write("logs/in/x", "")
	d := h.as(Grant{Actor: bob, Prefix: "logs/in"})
	list, err = d.Rules(d.ctx)
	h.want(err, nil)
	h.want(len(list.Rules), 2)

	long := strings.Repeat("line\n", api.MaxInline/5-10)
	log := b.write("logs/a.txt", "one\n")
	log = b.must(put("logs/a.txt", "one\ntwo\n", log.Rev))[0].Entry
	log = b.must(put("logs/a.txt", "one\ntwo\n"+long, log.Rev))[0].Entry
	empty := b.write("logs/empty", "")
	b.must(put("logs/empty", "x", empty.Rev))
	b.refused(api.CodeForbidden, put("logs/a.txt", "one\ntwX\n"+long, log.Rev))
	b.refused(api.CodeForbidden, put("logs/a.txt", "one\n", log.Rev))
	refusal := b.refused(api.CodeForbidden, api.Op{Kind: api.OpDelete, ID: log.ID, Base: log.Rev})
	h.want(strings.Contains(refusal.Message, "Agents only add") && strings.Contains(refusal.Message, "logs/a.txt"), true)
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpMove, ID: log.ID, Base: log.Rev, To: "a.txt"})
	logs := h.stat("logs")
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpMove, ID: logs.ID, Base: logs.Rev, To: "elsewhere"})
	// One change that is refused stops all of the commit.
	b.refused(api.CodeForbidden, put("free.txt", "x", 0), api.Op{Kind: api.OpDelete, ID: log.ID, Base: log.Rev})
	h.gone("free.txt")
	h.want(h.read("logs/a.txt"), "one\ntwo\n"+long)

	deep := h.write("top/legal/keep.md", "k")
	contract := h.write("legal/deep/c.md", "v1")
	b.must(put("legal/deep/c.md", "v2", contract.Rev))
	h.write("legal/free/note.md", "n")
	legal := h.stat("legal")
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpDelete, ID: legal.ID, Base: h.seq()})
	b.must(api.Op{Kind: api.OpDelete, ID: deep.ID, Base: deep.Rev}) // another folder of that name
	b.refused(api.CodeForbidden, put("src/go.LOCK", "x", 0))
	// What a commit comes to counts: a file moved out and back was not moved.
	c := h.stat("legal/deep/c.md")
	b.must(api.Op{Kind: api.OpMove, ID: c.ID, Base: c.Rev, To: "out.md"}, api.Op{Kind: api.OpMove, ID: c.ID, Base: c.Rev, To: "legal/deep/c.md"})
	// And one that left with its folder and was moved on.
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpMove, ID: legal.ID, Base: legal.Rev, To: "was"}, api.Op{Kind: api.OpMove, ID: c.ID, Base: h.stat("legal/deep/c.md").Rev, To: "was/c.md"})

	// People are not bound unless a rule says so, and an earlier rule goes first.
	log = h.stat("logs/a.txt")
	h.must(put("logs/a.txt", "new", log.Rev))
	h.rule(api.Rule{ID: "free", Where: []string{"logs/open/"}}, api.Rule{ID: "append-only", Where: []string{"logs/"}},
		api.Rule{ID: "own", Who: []api.TokenKind{api.DeviceToken}, What: []api.Act{api.ActDelete}, Where: []string{"legal/"}, Effect: api.RuleRefuse})
	open := b.write("logs/open/a", "1")
	b.must(put("logs/open/a", "2", open.Rev))
	h.refused(api.CodeForbidden, api.Op{Kind: api.OpDelete, ID: legal.ID, Base: h.seq()})
	b.must(api.Op{Kind: api.OpDelete, ID: legal.ID, Base: h.seq()})
	// Bringing it back creates it.
	h.rule(api.Rule{ID: "read-only", Where: []string{"legal/deep/"}})
	dead, err := h.List(h.ctx, api.ListOptions{Deleted: true, Recursive: true, Glob: "legal"})
	h.want(err, nil)
	h.want(len(dead.Entries), 1)
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpRestore, ID: legal.ID, Base: dead.Entries[0].Rev})
	h.must(api.Op{Kind: api.OpRestore, ID: legal.ID, Base: dead.Entries[0].Rev})
}

func rulesHold(h *harness) {
	h.write("plan.md", "v1")
	h.write("other/a", "a")
	h.write("other/b", "b")
	h.rule(api.Rule{ID: "ask-first", Where: []string{"plan.md", "big.bin"}})
	b := h.as(Grant{Actor: bob})
	plan := h.stat("plan.md")
	req := api.CommitRequest{Key: "edit plan", Message: "better plan", Ops: []api.Op{put("plan.md", "v2", plan.Rev), put("note.md", "n", 0)}}
	before := h.seq()
	_, err := b.Commit(b.ctx, req)
	h.code(err, api.CodeHeld)
	var refusal *api.Error
	h.want(errors.As(err, &refusal), true)
	h.want(strings.Contains(refusal.Message, "plan.md") && strings.Contains(refusal.Message, "Agents ask before changing anything"), true)
	h.want([]any{h.seq(), h.read("plan.md")}, []any{before, "v1"})
	h.gone("note.md")
	again := req
	again.Key = "another key"
	for _, r := range []api.CommitRequest{req, again} {
		_, err = b.Commit(b.ctx, r)
		h.code(err, api.CodeHeld)
		h.want(errors.As(err, &refusal), true)
	}

	list, err := h.Holds(h.ctx)
	h.want(err, nil)
	h.want(len(list), 1)
	hold := list[0]
	h.want(refusal.Hold, hold.ID)
	h.want([]any{hold.Reason, hold.Rule.ID, hold.Rule.Where, hold.Files, hold.Paths, hold.Message, hold.Actor.User}, []any{api.HeldByRule, "ask-first", []string{"plan.md", "big.bin"}, 1, []string{"plan.md"}, "better plan", bob.User})
	detail, err := h.Held(h.ctx, hold.ID)
	h.want(err, nil)
	h.want([]any{detail.Hold.ID, detail.Hold.Files, detail.Hold.Paths, detail.Hold.Rule.ID}, []any{hold.ID, hold.Files, hold.Paths, hold.Rule.ID})
	held := detail.Commits
	h.want([]any{len(held), len(held[0].Ops), string(held[0].Ops[0].Content.Inline), held[0].Message, held[0].Actor.User}, []any{1, 2, "v2", "better plan", bob.User})
	detail, err = b.Held(b.ctx, hold.ID)
	h.want(err, nil)
	h.want(len(detail.Commits), 1)
	carol := bob
	carol.User, carol.Label = "usr_carol", "Codex on studio"
	c := h.as(Grant{Actor: carol})
	_, err = c.Held(c.ctx, hold.ID)
	h.code(err, api.CodeNotFound)

	// Something that waits because of a rule does not make small deletes wait.
	a := h.stat("other/a")
	b.must(api.Op{Kind: api.OpDelete, ID: a.ID, Base: a.Rev})

	// Content in blocks can be read by the person who decides, and by nobody else.
	data := bytes.Repeat([]byte("0123456789abcdef"), api.MaxInline/16+1)
	hash := api.HashBlock(data)
	h.want(b.PutBlock(b.ctx, hash, data), nil)
	big := api.CommitRequest{Key: "big", Ops: []api.Op{{Kind: api.OpPut, Path: "big.bin", Content: &api.Content{Size: int64(len(data)), Blocks: []string{hash}}}}}
	_, err = b.Commit(b.ctx, big)
	h.code(err, api.CodeHeld)
	r, err := h.ReadBlock(h.ctx, hash, 0, -1)
	h.want(err, nil)
	got, err := io.ReadAll(r)
	r.Close()
	h.want([]any{err, bytes.Equal(got, data)}, []any{nil, true})
	_, err = c.ReadBlock(c.ctx, hash, 0, -1)
	h.code(err, api.CodeNotFound)
	// Naming a block in what waits does not show it to them.
	secret := []byte("of someone else")
	h.want(c.PutBlock(c.ctx, api.HashBlock(secret), secret), nil)
	_, err = b.Commit(b.ctx, api.CommitRequest{Key: "named", Message: api.HashBlock(secret), Ops: []api.Op{put("plan.md", api.HashBlock(secret), plan.Rev)}})
	h.code(err, api.CodeHeld)
	_, err = h.ReadBlock(h.ctx, api.HashBlock(secret), 0, -1)
	h.code(err, api.CodeNotFound)
	list, err = h.Holds(h.ctx)
	h.want(err, nil)
	_, err = h.SettleHold(h.ctx, list[len(list)-1].ID, false, "")
	h.want(err, nil)

	_, err = b.SettleHold(b.ctx, hold.ID, true, "")
	h.code(err, api.CodeForbidden)
	done, err := Settle(h.ctx, h, hold.ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 1})
	h.want([]any{h.read("plan.md"), h.read("note.md"), h.stat("plan.md").Actor.User}, []any{"v2", "n", bob.User})
	for _, r := range []api.CommitRequest{req, again} {
		result, err := b.Commit(b.ctx, r)
		h.want(err, nil)
		h.want(result.Results[0].Entry.Path, "plan.md")
	}
	list, err = h.Holds(h.ctx)
	h.want(err, nil)
	h.want(len(list), 1)
	_, err = h.SettleHold(h.ctx, list[0].ID, false, "")
	h.want(err, nil)
	h.gone("big.bin")
	_, err = b.Commit(b.ctx, big)
	h.code(err, api.CodeForbidden)
	h.want(strings.Contains(err.Error(), "refused this change"), true)

	// What waited on an old version is left out, and says so.
	plan = h.stat("plan.md")
	late := api.CommitRequest{Key: "late", Ops: []api.Op{put("plan.md", "v3", plan.Rev)}}
	_, err = b.Commit(b.ctx, late)
	h.code(err, api.CodeHeld)
	h.must(put("plan.md", "by a person", plan.Rev))
	list, err = h.Holds(h.ctx)
	h.want(err, nil)
	done, err = Settle(h.ctx, h, list[0].ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Stale: 1})
	_, err = b.Commit(b.ctx, late)
	h.code(err, api.CodeStale)
	h.want(h.read("plan.md"), "by a person")

	// Who asked can take it back, and nobody else but a person.
	back := api.CommitRequest{Key: "back", Ops: []api.Op{put("plan.md", "v3", h.stat("plan.md").Rev)}}
	_, err = b.Commit(b.ctx, back)
	h.code(err, api.CodeHeld)
	list, err = b.Holds(b.ctx)
	h.want(err, nil)
	h.want(len(list), 1)
	_, err = c.SettleHold(c.ctx, list[0].ID, false, "")
	h.code(err, api.CodeForbidden)
	done, err = b.SettleHold(b.ctx, list[0].ID, false, "")
	h.want(err, nil)
	h.want(done, api.HoldResult{})
	_, err = b.Commit(b.ctx, back)
	h.code(err, api.CodeForbidden)
	list, err = h.Holds(h.ctx)
	h.want(err, nil)
	h.want(len(list), 0)

	// Refusing is stronger than asking.
	h.rule(api.Rule{ID: "ask-first", Where: []string{"plan.md"}}, api.Rule{ID: "read-only", Where: []string{"other/"}})
	b.refused(api.CodeForbidden, put("plan.md", "v4", h.stat("plan.md").Rev), put("other/c", "c", 0))
}

func steering(h *harness) {
	box, bot := bob, bob
	box.Kind, box.Label = api.SandboxToken, "a sandbox"
	s, b := h.as(Grant{Actor: box}), h.as(Grant{Actor: bot})
	list, err := b.Rules(b.ctx)
	h.want(err, nil)
	h.want(list.Shared, true) // Ada and Bob
	h.write("lib/a.go", "package lib")
	b.refused(api.CodeHeld, put("CLAUDE.md", "be nice", 0))
	b.refused(api.CodeHeld, put("x.md", "x", 0), api.Op{Kind: api.OpMove, Path: "lib", Base: h.stat("lib").Rev, To: "x/.claude"})
	h.rule(api.Rule{ID: "steering-off"})
	mine := b.write("CLAUDE.md", "be nice")
	s.write("src/main.go", "package main")
	s.refused(api.CodeHeld, put("CLAUDE.md", "be evil", mine.Rev))
	s.refused(api.CodeHeld, put("src/.claude/settings.json", "{}", 0))
	src, main := h.stat("src"), h.stat("src/main.go")
	s.refused(api.CodeHeld, api.Op{Kind: api.OpMove, ID: main.ID, Base: main.Rev, To: "src/agents.md"})
	h.write("harmless/x/settings.json", "{}")
	x := h.stat("harmless/x")
	s.refused(api.CodeHeld, api.Op{Kind: api.OpMove, ID: x.ID, Base: x.Rev, To: "harmless/.cursor"})
	b.must(api.Op{Kind: api.OpMove, ID: src.ID, Base: src.Rev, To: "code"})
	h.want(h.read("CLAUDE.md"), "be nice")
	h.write("AGENTS.md", "by a person")
	page, err := h.History(h.ctx, api.HistoryOptions{Limit: 100})
	h.want(err, nil)
	var marked []string
	for _, c := range page.Changes {
		if c.Steers {
			marked = append(marked, c.Entry.Path)
		}
	}
	h.want(marked, []string{"CLAUDE.md"})
	h.rule(api.Rule{ID: "steering-off"}, api.Rule{ID: "free", Who: []api.TokenKind{api.SandboxToken}, Where: []string{"code/"}})
	s.write("code/CLAUDE.md", "be quick")
	s.refused(api.CodeHeld, put("CLAUDE.md", "be evil", mine.Rev))
}

// What was deleted before a refusal still counts after it.
func refusalRemembers(h *harness) {
	var ops []api.Op
	for i := range 200 {
		ops = append(ops, put(fmt.Sprintf("%03d.txt", i), "x", 0))
	}
	made := h.must(ops...)
	b := h.as(Grant{Actor: bob})
	remove := func(from, to int) error {
		req := api.CommitRequest{Key: api.NewKey()}
		for _, r := range made[from:to] {
			req.Ops = append(req.Ops, api.Op{Kind: api.OpDelete, ID: r.Entry.ID, Base: r.Entry.Rev})
		}
		_, err := b.Commit(b.ctx, req)
		return err
	}
	decide := func(approve bool, want api.HoldResult) {
		h.Helper()
		list, err := h.Holds(h.ctx)
		h.want(err, nil)
		h.want(len(list), 1)
		done, err := Settle(h.ctx, h, list[0].ID, approve)
		h.want([]any{done, err}, []any{want, nil})
	}
	h.want(remove(0, 20), nil)
	h.code(remove(20, 30), api.CodeHeld)
	decide(false, api.HoldResult{})
	h.code(remove(30, 31), api.CodeHeld)
	decide(true, api.HoldResult{Applied: 1, Files: 1})
	h.want(remove(31, 51), nil)
}

func holds(h *harness) {
	fill := func(folder string, n int) {
		h.Helper()
		var ops []api.Op
		for i := range n {
			ops = append(ops, put(fmt.Sprintf("%s/%02d.txt", folder, i), "x", 0))
		}
		h.must(ops...)
	}
	folder := func(p string) api.Entry {
		h.Helper()
		e, err := h.Stat(h.ctx, p)
		h.want(err, nil)
		return e
	}
	files := func(p string) int { return len(h.paths(api.ListOptions{Folder: p})) }
	fill("keep", 100)
	fill("a", 30)
	fill("b", 30)
	fill("c", 30)
	b := h.as(Grant{Actor: bob})
	all := func(p string) api.CommitRequest {
		return api.CommitRequest{Key: "all of " + p, Message: "tidy", Ops: []api.Op{{Kind: api.OpDelete, ID: folder(p).ID, Base: h.seq()}}}
	}

	before, req := h.seq(), all("a")
	_, err := b.Commit(b.ctx, req)
	h.code(err, api.CodeHeld)
	h.want([]any{files("a"), h.seq()}, []any{30, before})
	_, err = b.Commit(b.ctx, req)
	h.code(err, api.CodeHeld)
	list, err := h.Holds(h.ctx)
	h.want(err, nil)
	h.want(len(list), 1)
	hold := list[0]
	h.want([]any{hold.Files, hold.Commits, hold.Message, hold.Actor.User, len(hold.Paths)}, []any{30, 1, "tidy", bob.User, api.HoldPaths})
	for _, yes := range []bool{true, false} {
		_, err = b.SettleHold(b.ctx, hold.ID, yes, "")
		h.code(err, api.CodeForbidden)
	}
	done, err := Settle(h.ctx, h, hold.ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 1, Files: 30})
	h.gone("a")
	result, err := b.Commit(b.ctx, req)
	h.want(err, nil)
	h.want(result.Seq, h.seq())
	page, err := h.History(h.ctx, api.HistoryOptions{Limit: 1})
	h.want(err, nil)
	h.want(page.Changes[0].Entry.Actor.User, bob.User)
	_, err = h.SettleHold(h.ctx, hold.ID, true, "")
	h.code(err, api.CodeNotFound)

	carol := bob
	carol.User, carol.Label = "usr_carol", "Codex on studio"
	c := h.as(Grant{Actor: carol})
	req = all("b")
	_, err = c.Commit(c.ctx, req)
	h.code(err, api.CodeHeld)
	list, err = b.Holds(b.ctx)
	h.want(err, nil)
	h.want(len(list), 0)
	list, err = c.Holds(c.ctx)
	h.want(err, nil)
	h.want(len(list), 1)
	done, err = h.SettleHold(h.ctx, list[0].ID, false, "")
	h.want(err, nil)
	h.want(done, api.HoldResult{})
	_, err = c.Commit(c.ctx, req)
	h.code(err, api.CodeForbidden)
	h.want(files("b"), 30)

	dave := bob
	dave.User, dave.Label = "usr_dave", "sync on laptop"
	dave.Kind = api.DeviceToken
	d := h.as(Grant{Actor: dave})
	one := func(i int, guard api.DeleteGuard) error {
		p := fmt.Sprintf("b/%02d.txt", i)
		_, err := d.Commit(d.ctx, api.CommitRequest{Key: "sync " + p, Deletes: guard, Ops: []api.Op{{Kind: api.OpDelete, Path: p, Base: folder(p).Rev}}})
		return err
	}
	for i := range 20 {
		h.want(one(i, api.GuardHold), nil)
	}
	h.code(one(20, api.GuardHold), api.CodeHeld)
	h.code(one(21, api.GuardHold), api.CodeHeld)
	h.want(files("b"), 10)
	h.write("b/21.txt", "changed while it waited")
	list, err = h.Holds(h.ctx)
	h.want(err, nil)
	h.want(len(list), 1)
	h.want([]any{list[0].Files, list[0].Commits, list[0].Paths}, []any{2, 2, []string{"b/20.txt", "b/21.txt"}})
	done, err = Settle(h.ctx, h, list[0].ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 1, Stale: 1, Files: 1, Kept: 1})
	h.want(h.read("b/21.txt"), "changed while it waited")
	h.want(one(22, api.GuardHold), nil)

	fill("e", 30)
	// An agent cannot say that a person meant it.
	req = all("e")
	req.Deletes = api.GuardMeant
	_, err = b.Commit(b.ctx, req)
	h.code(err, api.CodeHeld)
	again := req
	again.Key = "asked again"
	_, err = b.Commit(b.ctx, again)
	h.code(err, api.CodeHeld)
	again.Message = "with another message"
	_, err = b.Commit(b.ctx, again)
	h.code(err, api.CodeKeyReused)
	list, err = b.Holds(b.ctx)
	h.want(err, nil)
	h.want([]any{len(list), list[0].Files, list[0].Commits}, []any{1, files("e"), 1})
	left := files("e")
	done, err = Settle(h.ctx, h, list[0].ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 1, Files: left})
	h.gone("e")
	again.Message = req.Message
	first, err := b.Commit(b.ctx, req)
	h.want(err, nil)
	second, err := b.Commit(b.ctx, again)
	h.want(err, nil)
	h.want(second.Seq, first.Seq)

	// Deletes of the same hold do not get in each other's way.
	var some []api.Op
	for _, p := range h.paths(api.ListOptions{Folder: "c"}) {
		some = append(some, api.Op{Kind: api.OpDelete, Path: p, Base: folder(p).Rev})
	}
	seq := h.seq()
	_, err = b.Commit(b.ctx, api.CommitRequest{Key: "part", Ops: some[:len(some)-5]})
	h.code(err, api.CodeHeld)
	_, err = b.Commit(b.ctx, api.CommitRequest{Key: "rest", Ops: append(some[len(some)-5:], api.Op{Kind: api.OpDelete, Path: "c", Base: seq})})
	h.code(err, api.CodeHeld)
	list, err = h.Holds(h.ctx)
	h.want(err, nil)
	done, err = Settle(h.ctx, h, list[0].ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 2, Files: len(some)})
	h.gone("c")
}

// approvingKeeps: the build writes into a folder while its delete waits.
func approvingKeeps(h *harness) {
	var ops []api.Op
	for i := range 60 {
		ops = append(ops, put(fmt.Sprintf("dist/js/%02d.js", i), "x", 0))
	}
	h.must(append(ops, put("dist/index.html", "old", 0), put("dist/css/a.css", "a", 0))...)
	for i := range 200 {
		h.write(fmt.Sprintf("src/%03d.go", i), "x")
	}
	b := h.as(Grant{Actor: bob})
	dist, err := h.Stat(h.ctx, "dist")
	h.want(err, nil)
	req := api.CommitRequest{Key: "rm -rf dist", Ops: []api.Op{{Kind: api.OpDelete, ID: dist.ID, Base: h.seq()}}}
	_, err = b.Commit(b.ctx, req)
	h.code(err, api.CodeHeld)
	h.write("dist/index.html", "new")
	h.write("dist/js/new.js", "new")
	list, err := h.Holds(h.ctx)
	h.want(err, nil)
	done, err := Settle(h.ctx, h, list[0].ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 1, Files: 61, Kept: 2})
	h.want(h.paths(api.ListOptions{Folder: "dist", Recursive: true}), []string{"dist/index.html", "dist/js", "dist/js/new.js"})
	result, err := b.Commit(b.ctx, req)
	h.want(err, nil)
	h.want([]any{result.Results[0].Outcome, result.Results[0].Entry.Deleted}, []any{api.Unchanged, false})
}

// approvingKeepsMerged: an earlier commit of the same hold writes to a file that
// someone changed meanwhile, and a later one deletes its folder.
func approvingKeepsMerged(h *harness) {
	var ops []api.Op
	for i := range 40 {
		ops = append(ops, put(fmt.Sprintf("old/%02d.txt", i), "x", 0), put(fmt.Sprintf("dist/%02d.txt", i), "x", 0))
	}
	h.must(ops...)
	log := h.write("dist/log.md", "one\n\ntwo\n\nthree\n")
	old, err := h.Stat(h.ctx, "old")
	h.want(err, nil)
	dist, err := h.Stat(h.ctx, "dist")
	h.want(err, nil)
	seq := h.seq()
	b := h.as(Grant{Actor: bob})
	add := put("dist/log.md", "one\n\ntwo\n\nthree, by bob\n", log.Rev)
	add.OnConflict = api.Merge
	_, err = b.Commit(b.ctx, api.CommitRequest{Key: "1", Ops: []api.Op{{Kind: api.OpDelete, ID: old.ID, Base: seq}, add}})
	h.code(err, api.CodeHeld)
	_, err = b.Commit(b.ctx, api.CommitRequest{Key: "2", Ops: []api.Op{{Kind: api.OpDelete, ID: dist.ID, Base: seq}}})
	h.code(err, api.CodeHeld)
	h.must(put("dist/log.md", "one, by ada\n\ntwo\n\nthree\n", log.Rev))
	list, err := h.Holds(h.ctx)
	h.want(err, nil)
	done, err := Settle(h.ctx, h, list[0].ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 2, Files: 80, Kept: 1})
	h.want(h.read("dist/log.md"), "one, by ada\n\ntwo\n\nthree, by bob\n")
}

// deleteWithWhatMovedIn: a folder is moved into one that is deleted next, and
// someone changed a file in it meanwhile.
func deleteWithWhatMovedIn(h *harness) {
	h.write("bin/old.txt", "x")
	page := h.write("docs/page.txt", "one")
	bin, err := h.Stat(h.ctx, "bin")
	h.want(err, nil)
	docs, err := h.Stat(h.ctx, "docs")
	h.want(err, nil)
	seq := h.seq()
	ops := []api.Op{
		{Kind: api.OpMove, ID: docs.ID, Base: docs.Rev, To: "bin/docs"},
		{Kind: api.OpDelete, ID: bin.ID, Base: seq},
	}
	h.must(put("docs/page.txt", "two", page.Rev))
	h.refused(api.CodeStale, ops...)
	h.want(h.read("docs/page.txt"), "two")
	ops[1].Base = h.seq()
	h.must(ops...)
	h.gone("bin")
}

// approvingKeepsMovedIn: the same in two commits that wait for a person.
func approvingKeepsMovedIn(h *harness) {
	var ops []api.Op
	for i := range 40 {
		ops = append(ops, put(fmt.Sprintf("old/%02d.txt", i), "x", 0), put(fmt.Sprintf("bin/%02d.txt", i), "x", 0))
	}
	h.must(ops...)
	page := h.write("docs/page.txt", "one")
	id := map[string]api.Entry{}
	for _, p := range []string{"old", "bin", "docs"} {
		e, err := h.Stat(h.ctx, p)
		h.want(err, nil)
		id[p] = e
	}
	seq := h.seq()
	b := h.as(Grant{Actor: bob})
	for i, ops := range [][]api.Op{
		{{Kind: api.OpDelete, ID: id["old"].ID, Base: seq}, {Kind: api.OpMove, ID: id["docs"].ID, Base: id["docs"].Rev, To: "bin/docs"}},
		{{Kind: api.OpDelete, ID: id["bin"].ID, Base: seq}},
	} {
		_, err := b.Commit(b.ctx, api.CommitRequest{Key: fmt.Sprint(i), Ops: ops})
		h.code(err, api.CodeHeld)
	}
	h.must(put("docs/page.txt", "two", page.Rev))
	list, err := h.Holds(h.ctx)
	h.want(err, nil)
	done, err := Settle(h.ctx, h, list[0].ID, true)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 2, Files: 80, Kept: 1})
	h.want(h.read("bin/docs/page.txt"), "two")
}

// onlyWhatWasShown: an agent adds to what waits while a person looks at it.
func onlyWhatWasShown(h *harness) {
	var ops []api.Op
	for i := range 200 {
		ops = append(ops, put(fmt.Sprintf("f/%03d.txt", i), "x", 0))
	}
	h.must(ops...)
	all := h.paths(api.ListOptions{Folder: "f"})
	b := h.as(Grant{Actor: bob})
	ask := func(key string, from, to int) {
		h.Helper()
		var ops []api.Op
		for _, p := range all[from:to] {
			ops = append(ops, api.Op{Kind: api.OpDelete, Path: p, Base: h.stat(p).Rev})
		}
		_, err := b.Commit(b.ctx, api.CommitRequest{Key: key, Ops: ops})
		h.code(err, api.CodeHeld)
	}
	look := func(id string) api.HeldDetail {
		h.Helper()
		d, err := h.Held(h.ctx, id)
		h.want(err, nil)
		return d
	}
	holds := func() []api.Hold {
		h.Helper()
		list, err := h.Holds(h.ctx)
		h.want(err, nil)
		return list
	}
	left := func() int { return len(h.paths(api.ListOptions{Folder: "f"})) }

	ask("1", 0, 30)
	id := holds()[0].ID
	seen := look(id)
	h.want([]any{seen.Hold.Files, len(seen.Commits)}, []any{30, 1})
	ask("the same again", 0, 30)
	h.want(look(id).Mark, seen.Mark)
	ask("2", 30, 130)
	h.want(look(id).Hold.Files, 130)

	_, err := h.SettleHold(h.ctx, id, true, "")
	h.code(err, api.CodeInvalid)
	_, err = h.SettleHold(h.ctx, id, true, seen.Mark)
	h.code(err, api.CodeStale)
	h.want(left(), 200)

	// From here on it does not grow, so the next answer counts.
	seen = look(id)
	ask("3", 130, 150)
	ask("2 again", 30, 130)
	h.want([]any{look(id).Mark, look(id).Hold.Files}, []any{seen.Mark, 130})
	list := holds()
	h.want([]any{len(list), list[0].ID, list[1].Files}, []any{2, id, 20})
	done, err := h.SettleHold(h.ctx, id, true, seen.Mark)
	h.want(err, nil)
	h.want(done, api.HoldResult{Applied: 2, Files: 130})
	h.want(left(), 70)

	// A mark of one hold is none of another, and a no needs none.
	id = list[1].ID
	ask("4", 150, 151)
	h.want(look(id).Hold.Files, 21)
	_, err = h.SettleHold(h.ctx, id, true, seen.Mark)
	h.code(err, api.CodeStale)
	ask("5", 151, 152)
	_, err = h.SettleHold(h.ctx, id, false, "")
	h.want(err, nil)
	list = holds()
	h.want([]any{len(list), list[0].Files, left()}, []any{1, 1, 70})
	_, err = h.SettleHold(h.ctx, list[0].ID, false, "")
	h.want(err, nil)
	h.want(len(holds()), 0)
}

// onlyWhatItDoes: what a yes comes to is another thing than what was shown,
// though nobody added to what waits.
func onlyWhatItDoes(h *harness) {
	var ops []api.Op
	for i := range 30 {
		ops = append(ops, put(fmt.Sprintf("old/%02d.txt", i), "x", 0))
	}
	for i := range 150 {
		ops = append(ops, put(fmt.Sprintf("work/%03d.txt", i), "w", 0))
	}
	h.must(ops...)
	b := h.as(Grant{Actor: bob})
	_, err := b.Commit(b.ctx, api.CommitRequest{Key: "old", Ops: []api.Op{{Kind: api.OpDelete, Path: "old", Base: h.seq()}}})
	h.code(err, api.CodeHeld)
	list, err := h.Holds(h.ctx)
	h.want(err, nil)
	id, seq := list[0].ID, h.seq()
	look := func(files, kept int) api.HeldDetail {
		h.Helper()
		d, err := h.Held(h.ctx, id)
		h.want(err, nil)
		h.want(*d.Would, api.HoldResult{Applied: 1, Files: files, Kept: kept})
		h.want([]int{d.Hold.Files, len(d.Hold.Paths), len(d.Goes)}, []int{files, min(files, api.HoldPaths), files})
		again, err := h.Held(h.ctx, id)
		h.want(err, nil)
		h.want(again.Mark, d.Mark)
		return d
	}
	no := func(mark string) {
		h.Helper()
		_, err := h.SettleHold(h.ctx, id, true, mark)
		h.code(err, api.CodeStale)
	}
	seen := look(30, 0)
	h.want(h.seq(), seq) // looking changes nothing
	h.want(len(h.paths(api.ListOptions{Folder: "old"})), 30)
	mine, err := b.Held(b.ctx, id)
	h.want(err, nil)
	h.want([]any{mine.Mark, mine.Would == nil, len(mine.Goes)}, []any{"", true, 0})

	var moves []api.Op
	for _, p := range h.paths(api.ListOptions{Folder: "work"}) {
		moves = append(moves, api.Op{Kind: api.OpMove, Path: p, Base: h.stat(p).Rev, To: "old/" + strings.ReplaceAll(p, "/", "-")})
	}
	b.must(moves...)
	h.write("old/new.txt", "n")
	no(seen.Mark)
	seen = look(30, 151)
	h.write("old/07.txt", "edited")
	no(seen.Mark)
	seen = look(29, 152)
	h.write("elsewhere.txt", "e") // nothing that the yes is about
	h.write("old/07.txt", "edited again")
	done, err := h.SettleHold(h.ctx, id, true, seen.Mark)
	h.want(err, nil)
	h.want(done, *seen.Would)
	h.want(len(h.paths(api.ListOptions{Folder: "old"})), 152)
}

// aheadOfTheDrive: a revision that is still to come would pass for having seen
// every change until then.
func aheadOfTheDrive(h *harness) {
	file, other := h.write("a/one.txt", "one"), h.write("a/two.txt", "two")
	h.must(api.Op{Kind: api.OpDelete, ID: other.ID, Base: other.Rev})
	content := put("", "mine", 0).Content
	for _, base := range []int64{h.seq() + 1, 1 << 62} {
		for _, op := range []api.Op{
			{Kind: api.OpPut, ID: file.ID, Content: content},
			{Kind: api.OpPut, ID: file.ID, Content: content, OnConflict: api.Merge},
			{Kind: api.OpPut, ID: file.ID, Content: content, OnConflict: api.Copy},
			{Kind: api.OpPut, Path: "b/new.txt", Content: content, OnConflict: api.Copy},
			{Kind: api.OpMove, ID: file.ID, To: "b.txt"},
			{Kind: api.OpDelete, ID: file.ID},
			{Kind: api.OpDelete, Path: "a"},
			{Kind: api.OpRestore, ID: other.ID},
			{Kind: api.OpMkdir, Path: "b"},
		} {
			op.Base = base
			h.want(h.refused(api.CodeStale, put("fine.txt", "f", 0), op).Op, 1)
		}
	}
	h.want(h.paths(api.ListOptions{Recursive: true}), []string{"a", "a/one.txt"})
	h.must(api.Op{Kind: api.OpDelete, Path: "a", Base: h.seq()})
}

func heldOnce(h *harness) {
	var ops []api.Op
	for i := range 30 {
		ops = append(ops, put(fmt.Sprintf("a/%02d.txt", i), "x", 0))
	}
	h.must(ops...)
	a, err := h.Stat(h.ctx, "a")
	h.want(err, nil)
	seq := h.seq()
	var some []api.Op
	for i := range 25 {
		e, err := h.Stat(h.ctx, fmt.Sprintf("a/%02d.txt", i))
		h.want(err, nil)
		some = append(some, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
	}
	b := h.as(Grant{Actor: bob})
	_, err = b.Commit(b.ctx, api.CommitRequest{Key: "files", Ops: some})
	h.code(err, api.CodeHeld)
	_, err = b.Commit(b.ctx, api.CommitRequest{Key: "folder", Ops: []api.Op{{Kind: api.OpDelete, ID: a.ID, Base: seq}}})
	h.code(err, api.CodeHeld)
	list, err := h.Holds(h.ctx)
	h.want(err, nil)
	h.want([]any{list[0].Files, list[0].Commits, len(list[0].Paths)}, []any{30, 2, api.HoldPaths})
}

func onlyTheResult(h *harness) {
	h.write("mine/keep.txt", "k")
	secret := h.write("private/plan.txt", "the old secret")
	b := h.as(Grant{Actor: bob, Prefix: "mine"})
	at := h.seq()
	// Moved in and written over: what it said outside stays outside.
	moved := h.must(
		api.Op{Kind: api.OpMove, ID: secret.ID, Base: secret.Rev, To: "mine/plan.txt"},
		api.Op{Kind: api.OpPut, ID: secret.ID, Base: secret.Rev, Content: put("", "public", 0).Content},
	)[1].Entry
	page, err := b.Changes(b.ctx, at, 0)
	h.want(err, nil)
	h.want(len(page.Changes), 1)
	h.want([]any{page.Changes[0].Kind, page.Changes[0].Entry.CID, page.Changes[0].From}, []any{api.OpRestore, moved.CID, ""})

	// Written over and moved out: the folder sees it go as it knew it.
	at = h.seq()
	h.must(
		api.Op{Kind: api.OpPut, ID: moved.ID, Base: moved.Rev, Content: put("", "a new secret", 0).Content},
		api.Op{Kind: api.OpMove, ID: moved.ID, Base: moved.Rev, To: "private/plan.txt"},
	)
	page, err = b.Changes(b.ctx, at, 0)
	h.want(err, nil)
	h.want(len(page.Changes), 1)
	gone := page.Changes[0]
	h.want([]any{gone.Kind, gone.Entry.Path, gone.Entry.CID, gone.Entry.Deleted}, []any{api.OpDelete, "mine/plan.txt", moved.CID, true})
}

func watch(h *harness) {
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	seqs, err := h.Watch(ctx, h.seq())
	h.want(err, nil)
	b := h.as(Grant{Actor: bob})
	for i := range 5 {
		b.write(fmt.Sprintf("%d.txt", i), "x")
	}
	last := int64(0)
	for last < 5 {
		select {
		case seq, ok := <-seqs:
			if !ok || seq <= last {
				h.Fatalf("got %d after %d, open %v", seq, last, ok)
			}
			last = seq
		case <-h.ctx.Done():
			h.Fatalf("stopped at %d", last)
		}
	}
	cancel()
	for range seqs {
	}
}

func grep(h *harness) {
	h.write("a.md", "alpha\nBeta one\ngamma\n")
	h.write("src/b.go", "beta two\r\nlast")
	h.write("bin.dat", "beta\x00")
	page, err := h.Grep(h.ctx, api.GrepOptions{Pattern: "beta", IgnoreCase: true, Context: 1})
	h.want(err, nil)
	h.want(len(page.Matches), 2)
	h.want(page.Complete, true)
	h.want(page.Skipped, 1)
	m := page.Matches[0]
	h.want([]any{m.Path, m.Line, m.Text, m.Before, m.After}, []any{"a.md", 2, "Beta one", []string{"alpha"}, []string{"gamma"}})
	h.want(page.Matches[1].Text, "beta two")
	page, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "beta", IgnoreCase: true, Limit: 1})
	h.want(err, nil)
	h.want(page.Complete, false)
	h.want(page.Skipped, 0)
	page, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "beta", IgnoreCase: true, Limit: 1, Cursor: page.Cursor})
	h.want(err, nil)
	h.want(page.Matches[0].Path, "src/b.go")
	h.want(page.Skipped, 1) // bin.dat, which the page before had not come to
	h.write("empty", "")
	page, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "^$"})
	h.want(err, nil)
	h.want(len(page.Matches), 0) // an empty file has no lines
	page, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "a.", Literal: true, Glob: "*.go"})
	h.want(err, nil)
	h.want(len(page.Matches), 0)
	_, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "("})
	h.code(err, api.CodeInvalid)
	for _, lines := range []int{-1, api.MaxContext + 1} {
		_, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "beta", Context: lines})
		h.code(err, api.CodeInvalid)
	}
	h.write("long.json", strings.Repeat("é", api.MaxLine)+"needle"+strings.Repeat("é", api.MaxLine)+"\nshort\r\nneedle")
	page, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "needle", Context: 1})
	h.want(err, nil)
	h.want([]any{page.Matches[0].Cut, len(page.Matches[0].Text) <= api.MaxLine, strings.Contains(page.Matches[0].Text, "needle")}, []any{true, true, true})
	h.want(page.Matches[0].After, []string{"short"})
	h.write("a.md", "nothing now\n")
	page, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "Beta one"})
	h.want(err, nil)
	h.want(len(page.Matches), 0)
	page, err = h.Grep(h.ctx, api.GrepOptions{Pattern: "(?i)BETA", Count: true})
	h.want(err, nil)
	h.want([]any{page.Complete, len(page.Matches), page.Counts}, []any{true, 0, []api.Count{{Of: "src/b.go", Lines: 1}}})
}

func searches(h *harness) {
	find := func(h *harness, opt api.SearchOptions) api.SearchPage {
		h.Helper()
		page, err := h.Search(h.ctx, opt)
		h.want(err, nil)
		h.want(page.Complete, true)
		return page
	}
	paths := func(page api.SearchPage) []string {
		found := []string{}
		for _, hit := range page.Hits {
			found = append(found, hit.Path)
		}
		return found
	}
	h.write("notes/plan.md", "# Plan\nThe launch waits for the billing review.\n")
	h.write("notes/other.md", "billing\n")
	h.write("src/pay.go", "// review of billing\n")
	h.write("private/launch.md", "launch launch\n")

	page := find(h, api.SearchOptions{Query: "launch billing"})
	h.want(paths(page)[0], "notes/plan.md") // the only one with both words
	h.want([]int{len(page.Hits), page.Total}, []int{4, 4})
	h.want(page.Hits[0].Lines, []api.HitLine{{Line: 2, Text: "The launch waits for the billing review."}})
	h.want(paths(find(h, api.SearchOptions{Query: `"billing review"`})), []string{"notes/plan.md"})
	h.want(paths(find(h, api.SearchOptions{Query: "billing -launch", Folder: "notes"})), []string{"notes/other.md"})
	h.want(paths(find(h, api.SearchOptions{Query: "reviews", Glob: "*.go"})), []string{"src/pay.go"})
	page = find(h, api.SearchOptions{Query: "billing", Limit: 1})
	h.want([]int{len(page.Hits), page.Total}, []int{1, 3})
	page = find(h, api.SearchOptions{Query: "nowhere"})
	h.want([]any{page.Hits, page.Total}, []any{[]api.Hit{}, 0})
	_, err := h.Search(h.ctx, api.SearchOptions{Query: " "})
	h.code(err, api.CodeInvalid)
	_, err = h.Search(h.ctx, api.SearchOptions{Query: "x", Folder: "none"})
	h.code(err, api.CodeNotFound)

	// It always reflects the last commit.
	saved := h.write("notes/other.md", "nowhere\n")
	page = find(h, api.SearchOptions{Query: "nowhere"})
	h.want([]any{page.Hits[0].Path, page.Hits[0].ID, page.Hits[0].Rev}, []any{"notes/other.md", saved.ID, saved.Rev})

	b := h.as(Grant{Actor: bob, Prefix: "notes"})
	page = find(b, api.SearchOptions{Query: "launch"})
	h.want([]any{paths(page), page.Total}, []any{[]string{"notes/plan.md"}, 1})
	_, err = b.Search(b.ctx, api.SearchOptions{Query: "launch", Folder: "private"})
	h.code(err, api.CodeNotFound)
}

func prefixGrant(h *harness) {
	secret := h.write("private/key.txt", "secret needle")
	h.write("shared/a.txt", "open needle")
	b := h.as(Grant{Actor: bob, Prefix: "shared"})
	info, err := b.Info(b.ctx)
	h.want(err, nil)
	h.want(info.Prefix, "shared")
	h.want(b.read("shared/a.txt"), "open needle")
	b.gone("private/key.txt")
	b.gone("private")
	_, err = b.StatID(b.ctx, secret.ID)
	h.code(err, api.CodeNotFound)
	_, err = b.Manifest(b.ctx, secret.ID, secret.Rev)
	h.code(err, api.CodeNotFound)
	_, err = b.ReadBlock(b.ctx, api.HashBlock([]byte("secret needle")), 0, -1)
	h.code(err, api.CodeNotFound)
	h.want(b.paths(api.ListOptions{Recursive: true}), []string{"shared", "shared/a.txt"})
	_, err = b.List(b.ctx, api.ListOptions{Folder: "private"})
	h.code(err, api.CodeNotFound)
	page, err := b.Grep(b.ctx, api.GrepOptions{Pattern: "needle"})
	h.want(err, nil)
	h.want(len(page.Matches), 1)
	for _, get := range []func() (api.ChangePage, error){
		func() (api.ChangePage, error) { return b.Changes(b.ctx, 0, 0) },
		func() (api.ChangePage, error) { return b.History(b.ctx, api.HistoryOptions{}) },
		func() (api.ChangePage, error) { return b.History(b.ctx, api.HistoryOptions{ID: secret.ID}) },
	} {
		page, err := get()
		h.want(err, nil)
		for _, c := range page.Changes {
			if !strings.HasPrefix(c.Entry.Path, "shared") || strings.Contains(c.From, "private") {
				h.Fatalf("leaked %+v", c)
			}
		}
	}

	b.write("shared/deep/b.txt", "fine")
	b.refused(api.CodeForbidden, put("private/new.txt", "x", 0))
	b.refused(api.CodeForbidden, put("private/key.txt", "x", secret.Rev))
	b.refused(api.CodeNotFound, api.Op{Kind: api.OpPut, ID: secret.ID, Base: secret.Rev, Content: text("x")})
	b.refused(api.CodeNotFound, api.Op{Kind: api.OpDelete, ID: secret.ID, Base: secret.Rev})
	mine, err := b.Stat(b.ctx, "shared/a.txt")
	h.want(err, nil)
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpMove, ID: mine.ID, Base: mine.Rev, To: "taken.txt"})
	top, err := b.Stat(b.ctx, "shared")
	h.want(err, nil)
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpDelete, ID: top.ID, Base: b.seq()})

	seen := h.seq()
	h.must(api.Op{Kind: api.OpMove, ID: mine.ID, Base: mine.Rev, To: "private/a.txt"})
	h.must(api.Op{Kind: api.OpMove, ID: secret.ID, Base: secret.Rev, To: "shared/key.txt"})
	page2, err := b.Changes(b.ctx, seen, 0)
	h.want(err, nil)
	h.want(len(page2.Changes), 2)
	out, in := page2.Changes[0], page2.Changes[1]
	h.want([]any{out.Kind, out.Entry.Path, out.Entry.Deleted, out.From}, []any{api.OpDelete, "shared/a.txt", true, ""})
	h.want([]any{in.Kind, in.Entry.Path, in.From}, []any{api.OpRestore, "shared/key.txt", ""})
	h.want(b.read("shared/key.txt"), "secret needle")
}

func readOnly(h *harness) {
	e := h.write("a.txt", "1")
	b := h.as(Grant{Actor: bob, ReadOnly: true})
	info, err := b.Info(b.ctx)
	h.want(err, nil)
	h.want(info.Write, false)
	h.want(b.read("a.txt"), "1")
	b.refused(api.CodeForbidden, put("a.txt", "2", e.Rev))
	b.refused(api.CodeForbidden, api.Op{Kind: api.OpDelete, Path: "a.txt", Base: e.Rev})
	h.code(b.PutBlock(b.ctx, api.HashBlock([]byte("x")), []byte("x")), api.CodeForbidden)
	h.want(h.read("a.txt"), "1")
}

func privateBlocks(h *harness) {
	data := []byte("only Ada has these bytes")
	hash := api.HashBlock(data)
	h.write("private/a.txt", string(data))
	h.must(api.Op{Kind: api.OpMkdir, Path: "shared"})
	b := h.as(Grant{Actor: bob, Prefix: "shared"})
	missing, err := b.MissingBlocks(b.ctx, []string{hash})
	h.want(err, nil)
	h.want(missing, []string{hash})
	claim := api.Op{Kind: api.OpPut, Path: "shared/stolen.txt", Content: &api.Content{Size: int64(len(data)), Blocks: []string{hash}}}
	h.want(b.refused(api.CodeMissing, claim).Blocks, []string{hash})
	if err := b.PutBlock(b.ctx, hash, data); err != nil {
		h.Fatal(err)
	}
	b.must(claim)
	h.want(b.read("shared/stolen.txt"), string(data))
}

func concurrentWriters(h *harness) {
	h.write("log.txt", "")
	const writers, each = 8, 10
	var wg sync.WaitGroup
	for w := range writers {
		d := h.open(h.T, Grant{Actor: api.Actor{User: fmt.Sprintf("usr_%d", w), Name: fmt.Sprint(w)}})
		wg.Go(func() {
			for i := range each {
				for attempt := 0; ; attempt++ {
					e, err := d.Stat(h.ctx, "log.txt")
					if err != nil {
						h.Error(err)
						return
					}
					old, err := ReadAll(h.ctx, d, e.ID, e.Rev)
					if err != nil {
						h.Error(err)
						return
					}
					_, err = d.Commit(h.ctx, api.CommitRequest{Key: fmt.Sprintf("%d-%d-%d", w, i, attempt), Ops: []api.Op{put("log.txt", fmt.Sprintf("%s%d-%d\n", old, w, i), e.Rev)}})
					if err == nil {
						break
					}
					if api.CodeOf(err) != api.CodeStale {
						h.Error(err)
						return
					}
				}
			}
		})
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(h.read("log.txt")), "\n")
	slices.Sort(lines)
	h.want(len(slices.Compact(lines)), writers*each)
}

// replay rebuilds the drive from its changes alone and compares it with a listing.
func replay(h *harness) {
	rng := rand.New(rand.NewPCG(7, 7))
	name := func() string { return fmt.Sprintf("%c/%c", 'a'+rng.IntN(4), 'p'+rng.IntN(4)) }
	for i := range 150 {
		entries, err := h.List(h.ctx, api.ListOptions{Recursive: true})
		h.want(err, nil)
		op := put(name(), fmt.Sprint(i), 0)
		if len(entries.Entries) > 0 && rng.IntN(3) > 0 {
			e := entries.Entries[rng.IntN(len(entries.Entries))]
			switch {
			case rng.IntN(3) == 0:
				op = api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}
				if e.Kind == api.Folder {
					op.Base = h.seq()
				}
			case rng.IntN(2) == 0:
				op = api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: name()}
			case e.Kind == api.File:
				op = api.Op{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: text(fmt.Sprint(i))}
			}
		}
		if _, err := h.commit(op); err != nil {
			if code := api.CodeOf(err); code != api.CodeExists && code != api.CodeInvalid {
				h.Fatalf("%+v: %v", op, err)
			}
		}
	}
	local := map[string]string{}
	after := int64(0)
	for {
		page, err := h.Changes(h.ctx, after, 10)
		h.want(err, nil)
		for _, c := range page.Changes {
			under := func(root string, each func(p, rest string)) {
				for p := range local {
					if p == root || strings.HasPrefix(p, root+"/") {
						each(p, strings.TrimPrefix(p, root))
					}
				}
			}
			switch c.Kind {
			case api.OpDelete:
				under(c.Entry.Path, func(p, _ string) { delete(local, p) })
			case api.OpMove:
				moved := map[string]string{}
				under(c.From, func(p, rest string) { moved[c.Entry.Path+rest] = local[p]; delete(local, p) })
				for p, cid := range moved {
					local[p] = cid
				}
			default:
				local[c.Entry.Path] = c.Entry.CID
			}
		}
		after = page.Next
		if !page.More {
			break
		}
	}
	remote := map[string]string{}
	page, err := h.List(h.ctx, api.ListOptions{Recursive: true})
	h.want(err, nil)
	for _, e := range page.Entries {
		remote[e.Path] = e.CID
	}
	h.want(local, remote)
}

// A conflict copy names the file it is a copy of only to who can see that file.
func copyOfStaysInside(h *harness) {
	old := h.write("team/a.txt", "base")
	h.write("team/a.txt", "theirs")
	mine := put("team/a.txt", "mine", old.Rev)
	mine.OnConflict = api.Copy
	made := h.must(mine)[0].Copy
	h.want(made.CopyOf, old.ID)
	part := h.as(Grant{Actor: bob, Prefix: "team"})
	seen, err := part.StatID(h.ctx, made.ID)
	h.want(err, nil)
	h.want(seen.CopyOf, old.ID)

	now, err := h.Stat(h.ctx, "team/a.txt")
	h.want(err, nil)
	h.must(api.Op{Kind: api.OpMove, ID: old.ID, Base: now.Rev, To: "other/a.txt"})

	seen, err = part.StatID(h.ctx, made.ID)
	h.want(err, nil)
	h.want(seen.CopyOf, "")
	seen, err = part.Stat(h.ctx, made.Path)
	h.want(err, nil)
	h.want(seen.CopyOf, "")
	list, err := part.List(h.ctx, api.ListOptions{Recursive: true})
	h.want(err, nil)
	for _, e := range list.Entries {
		h.want(e.CopyOf, "")
	}
	manifest, err := part.Manifest(h.ctx, made.ID, made.Rev)
	h.want(err, nil)
	h.want(manifest.Entry.CopyOf, "")
	changes, err := part.Changes(h.ctx, 0, 0)
	h.want(err, nil)
	history, err := part.History(h.ctx, api.HistoryOptions{ID: made.ID})
	h.want(err, nil)
	for _, c := range append(changes.Changes, history.Changes...) {
		if c.Entry.ID == made.ID {
			h.want(c.Entry.CopyOf, "")
		}
	}
	moved := part.must(api.Op{Kind: api.OpMove, ID: made.ID, Base: made.Rev, To: "team/b.txt"})
	h.want(moved[0].Entry.CopyOf, "")
	seen, err = h.StatID(h.ctx, made.ID)
	h.want(err, nil)
	h.want(seen.CopyOf, old.ID)
}
