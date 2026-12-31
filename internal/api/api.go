// Package api is the contract between every part of Bonito Drive: the wire
// types, the error codes and the Drive interface. The HTTP client, the server
// and the in-memory fake all implement Drive and pass the suite in apitest.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"time"
)

const (
	// BlockSize is the fixed size of every block of a file except its last.
	BlockSize = 4 << 20
	// MaxInline is the largest content that may be sent inside a commit.
	MaxInline = 64 << 10
	// MaxPage is the largest page any listing returns.
	MaxPage = 1000
	// MaxOps is the largest number of operations in one commit.
	MaxOps = 1000
	// MaxLine is the most bytes of one line a search returns.
	MaxLine = 4 << 10
	// MaxContext is the most lines a search returns before or after a match.
	MaxContext = 50
	// MaxReads is the largest number of reads one commit may name.
	MaxReads = 1000
	// MaxUndoes is the largest number of commits one commit may take back.
	MaxUndoes = 10000
)

// WaitHeader is what a client sends with a change when it understands the 102
// Processing answers that come while the server still works on it.
const WaitHeader = "Bonito-Wait"

// Kind tells files and folders apart.
type Kind string

const (
	File   Kind = "file"
	Folder Kind = "folder"
)

// RootID is the parent of entries at the top of a drive.
const RootID = "root"

// Actor says who made a change.
type Actor struct {
	User    string    `json:"user"`              // stable user id
	Name    string    `json:"name"`              // display name
	Label   string    `json:"label,omitempty"`   // label of the token, such as "Claude Code on studio"
	Kind    TokenKind `json:"kind,omitempty"`    // kind of the token, which tells an agent from a person at a computer
	Session string    `json:"session,omitempty"` // agent session, as the client named it
}

// Entry is a file or folder as of one revision.
type Entry struct {
	ID      string    `json:"id"` // survives renames and moves
	Parent  string    `json:"parent"`
	Name    string    `json:"name"`
	Path    string    `json:"path"` // derived from the parents, slash separated, no leading slash
	Kind    Kind      `json:"kind"`
	Rev     int64     `json:"rev"` // seq of the commit that last changed this entry itself
	Size    int64     `json:"size"`
	CID     string    `json:"cid,omitempty"` // names the content; equal for equal content
	Exec    bool      `json:"exec,omitempty"`
	ModTime time.Time `json:"mod_time"`
	Actor   Actor     `json:"actor"`
	Deleted bool      `json:"deleted,omitempty"`
	CopyOf  string    `json:"copy_of,omitempty"` // for a conflict copy, the id of the file it is a copy of
}

// Manifest lists the blocks of one file revision, in order.
type Manifest struct {
	Entry  Entry    `json:"entry"`
	Blocks []string `json:"blocks"` // hex SHA-256 of each block
}

// DriveInfo describes a drive to someone who may use it.
type DriveInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Seq  int64  `json:"seq"`
	// Epoch changes when the server was restored from a backup. Revs and seqs
	// may then mean something else: keep unsent edits, forget what was cached
	// and list again. Do the same when Seq is lower than one seen before.
	Epoch  string `json:"epoch"`
	Prefix string `json:"prefix,omitempty"` // the only folder this caller can see, or empty
	Write  bool   `json:"write"`
	Role   Role   `json:"role,omitempty"` // of the person, even when the token may do less
	Limits Limits `json:"limits"`
	Draft  string `json:"draft,omitempty"` // for a draft, the id of the drive it is a draft of
	// Forked is the seq at which a draft was made. The commits up to it are those
	// of the drive, and so are later ones whose actor has no user.
	Forked int64 `json:"forked,omitempty"`
}

// Limits are what the server will accept.
type Limits struct {
	MaxFileSize int64 `json:"max_file_size"`
}

// OpKind is one kind of change.
type OpKind string

const (
	OpPut     OpKind = "put"     // create or replace a file, making missing folders
	OpMkdir   OpKind = "mkdir"   // create a folder and any missing parents; an existing folder is fine
	OpMove    OpKind = "move"    // rename or move an entry, making missing folders
	OpDelete  OpKind = "delete"  // delete a file, or a folder and everything in it
	OpRestore OpKind = "restore" // bring back a deleted entry, or an earlier revision of a file
	// OpExpect changes nothing, and refuses the commit unless the folder ID is at
	// Path. It takes no Base. A server that does not know it refuses the commit too.
	OpExpect OpKind = "expect"
)

// OnConflict says what to do when Base is not the current revision.
type OnConflict string

const (
	Refuse OnConflict = "refuse" // fail the commit with CodeStale; the default
	Merge  OnConflict = "merge"  // merge the content, or refuse if that is not clear
	Copy   OnConflict = "copy"   // merge if clear, or keep this content in a conflict copy
)

// Content is the new content of a file. Set Inline, or Blocks that the server already holds.
type Content struct {
	Size   int64    `json:"size"`
	Blocks []string `json:"blocks,omitempty"`
	Inline []byte   `json:"inline,omitempty"`
}

// Op is one change. Name the entry by ID, or by Path. If both are set, ID wins
// and Path must still be where the entry is.
//
// Base must equal the entry's current rev, not counting earlier ops in the same
// commit. For deleting a folder, Base is instead the drive seq the caller has
// seen: the delete is stale if anything in the folder changed after it.
//
// With Merge or Copy, an edit survives a rename or a delete it did not know
// about: it goes to the entry's new place, or brings the entry back.
type Op struct {
	Kind       OpKind     `json:"kind"`
	ID         string     `json:"id,omitempty"`
	Path       string     `json:"path,omitempty"`
	Base       int64      `json:"base"` // rev this change was based on; 0 means nothing is there
	To         string     `json:"to,omitempty"`
	Folder     string     `json:"folder,omitempty"` // for To: the id of the folder it has to be in, instead of making one that is missing
	Content    *Content   `json:"content,omitempty"`
	Exec       bool       `json:"exec,omitempty"`
	ModTime    *time.Time `json:"mod_time,omitempty"`
	RestoreRev int64      `json:"restore_rev,omitempty"`
	OnConflict OnConflict `json:"on_conflict,omitempty"`
}

// Read is a file revision someone had read.
type Read struct {
	ID  string `json:"id"`
	Rev int64  `json:"rev"`
}

// CommitRequest applies every op or none of them.
type CommitRequest struct {
	Key     string  `json:"key"` // unique per intended commit; reuse it only to retry the same request
	Message string  `json:"message,omitempty"`
	Session string  `json:"session,omitempty"`
	Reads   []Read  `json:"reads,omitempty"`  // what this change was made from; reads the caller cannot see are dropped
	Undoes  []int64 `json:"undoes,omitempty"` // the commits this one takes back
	Ops     []Op    `json:"ops"`
	Past    *Past   `json:"past,omitempty"` // for history that is brought in; only a person's own computer can send it

	// Deletes decides whether a commit that deletes a lot waits for a person.
	// One that has to wait is answered with CodeHeld, and so is its retry until
	// someone decides: then the retry gets the result, or CodeForbidden.
	Deletes DeleteGuard `json:"deletes,omitempty"`

	// SharedUndo names the shared creations (ID to revision) reviewed for
	// deletion in this batch of Undo. Omission means none, even for old clients.
	SharedUndo map[string]int64 `json:"shared_undo,omitempty"`

	// AnswerFor alone reads the answer or pending hold with the original key and
	// request hash. Send no operations, so even an older server cannot apply
	// the change. CodeNotFound does not rule out a commit still in progress.
	AnswerFor []byte `json:"answer_for,omitempty"`

	// WithdrawIf also withdraws an unshared rule-held save if every
	// operation is obsolete. Only a matching Error.Withdrawn confirms withdrawal.
	WithdrawIf *SaveWithdrawal `json:"withdraw_if,omitempty"`

	// SplitRuleHold asks for CodeRetryEach instead of one hold for several new
	// or changed files that do not need each other. An older server ignores it,
	// so it is not part of RequestHash.
	SplitRuleHold bool `json:"split_rule_hold,omitempty"`
}

type SaveWithdrawal struct {
	Epoch    string `json:"epoch"`    // drive epoch at submission
	Hold     string `json:"hold"`     // id from CodeHeld
	Obsolete []int  `json:"obsolete"` // one-based operation numbers in order

	// Replan also permits superseded edits, moves and folder creation.
	// Older drives ignore it and keep these requests pending.
	Replan bool `json:"replan,omitempty"`
}

// Covers requires an explicit cancellation for every operation, including
// those that did not trigger the rule. A partial batch stays intact.
func (w SaveWithdrawal) Covers(ops []Op) bool {
	if len(ops) == 0 || len(w.Obsolete) != len(ops) {
		return false
	}
	for i, op := range ops {
		if w.Obsolete[i] != i+1 {
			return false
		}
		if w.Replan && (op.Kind == OpPut || op.Kind == OpMove || op.Kind == OpMkdir) {
			continue
		}
		if op.Kind != OpPut || op.ID != "" || op.Base != 0 {
			return false
		}
	}
	return true
}

// RequestHash identifies the exact request whose answer belongs to this key.
func (r CommitRequest) RequestHash() ([sha256.Size]byte, error) {
	if w := r.WithdrawIf; w != nil && (r.AnswerFor == nil || w.Epoch == "" || w.Hold == "" || len(w.Obsolete) == 0 || len(w.Obsolete) > MaxOps) {
		return [sha256.Size]byte{}, Errorf(CodeInvalid, "To withdraw a save, send its answer request, drive epoch, hold id and obsolete operation numbers.")
	}
	if r.AnswerFor != nil {
		if len(r.AnswerFor) != sha256.Size || r.Key == "" || len(r.Key) > 200 ||
			len(r.Ops)+len(r.Reads)+len(r.Undoes) != 0 || r.Session != "" || r.Message != "" || r.Past != nil || r.Deletes != "" || r.SplitRuleHold || r.SharedUndo != nil {
			return [sha256.Size]byte{}, Errorf(CodeInvalid, "To look up an answer, send only the commit key and the hash of the request.")
		}
		return [sha256.Size]byte(r.AnswerFor), nil
	}
	r.SplitRuleHold = false
	data, err := json.Marshal(r)
	if err != nil {
		return [sha256.Size]byte{}, Errorf(CodeInvalid, "That commit cannot be read.")
	}
	return sha256.Sum256(data), nil
}

// Commit is what a commit says about itself. Changes has what it did.
type Commit struct {
	Seq     int64     `json:"seq"`
	Actor   Actor     `json:"actor"`
	Message string    `json:"message,omitempty"`
	Time    time.Time `json:"time"`
	Reads   []Read    `json:"reads,omitempty"` // only what the caller can see now
	Undoes  []int64   `json:"undoes,omitempty"`

	Accepted *Accepted `json:"accepted,omitempty"` // when it came from a draft
	Past     *Past     `json:"past,omitempty"`
}

// Past is who made a change before it was brought in from somewhere else, such
// as a git repository. Whoever brought it in says so. Actor and Time are what the server knows.
type Past struct {
	Author string    `json:"author"`
	Email  string    `json:"email,omitempty"`
	Time   time.Time `json:"time"`         // keeps its time zone
	ID     string    `json:"id,omitempty"` // what the commit was called there
}

// Outcome says how one op ended.
type Outcome string

const (
	Applied   Outcome = "applied"
	Merged    Outcome = "merged"    // Entry holds the merged content
	Copied    Outcome = "copied"    // Entry is what was there; Copy is the conflict copy
	Unchanged Outcome = "unchanged" // nothing to do, no new revision
)

// OpResult answers the op at the same index.
type OpResult struct {
	Outcome Outcome `json:"outcome"`
	Entry   Entry   `json:"entry"`
	Copy    *Entry  `json:"copy,omitempty"`
	Reason  string  `json:"reason,omitempty"` // why it was not merged, for Copied
	Files   *int    `json:"files,omitempty"`  // how many files went with a deleted folder; nil from an older server
}

// CommitResult answers a commit. Seq is the drive's seq after it. If nothing changed, no seq was used.
type CommitResult struct {
	Seq     int64      `json:"seq"`
	Results []OpResult `json:"results"`
}

// Change is one entry changed by one op. Changes of a commit share its seq and
// keep the order of its ops, folders made on the way first. A folder move or
// delete is a single change: apply it to everything below the folder. After a
// restore of a folder, list the folder to learn what is in it again.
//
// To a caller with a prefix, an entry moved out of the prefix looks deleted and
// one moved into it looks restored.
type Change struct {
	Seq     int64     `json:"seq"`
	Kind    OpKind    `json:"kind"`
	Entry   Entry     `json:"entry"`
	PrevRev int64     `json:"prev_rev,omitempty"`
	From    string    `json:"from,omitempty"` // earlier path, for a move
	Message string    `json:"message,omitempty"`
	Undo    bool      `json:"undo,omitempty"`  // the commit takes back others; CommitAt says which
	Draft   string    `json:"draft,omitempty"` // name of the draft that the commit came from; CommitAt says who accepted it
	Past    *Past     `json:"past,omitempty"`
	Time    time.Time `json:"time"`
	// Steers is set when an agent or sandbox changed a file that agents take
	// instructions or settings from, such as CLAUDE.md.
	Steers bool `json:"steers,omitempty"`
	// Only History with ForStale sets these. SameContent means the put
	// kept the previous bytes throughout the visible commit. DeviceReads
	// means a device without a session recorded reads this caller can see.
	SameContent bool `json:"same_content,omitempty"`
	DeviceReads bool `json:"device_reads,omitempty"`
	// Restored means this put shares its revision with a visible restore
	// of the file, possibly outside the requested path. Only for ForStale.
	Restored bool `json:"restored,omitempty"`
	// SharedCreate reports another request for the same creation, only when a
	// writer asks for the history of one entry for Undo. It stays set while
	// a folder above the file is in the trash.
	SharedCreate bool `json:"shared_create,omitempty"`
}

// ChangePage never splits a commit. Continue after Next while More is true.
type ChangePage struct {
	Changes  []Change  `json:"changes"`
	Next     int64     `json:"next"`
	More     bool      `json:"more"`
	Snapshot *Snapshot `json:"snapshot,omitempty"` // from Changes; nil in a History page or from an older server
	// Older servers ignore for_stale. Without this acknowledgement, a
	// missing hint cannot rule out a writer in a renamed folder.
	WriterHints bool `json:"writer_hints,omitempty"`
	// Early writer hints did not flag restores outside the path filter.
	// Only this acknowledgement makes a missing Restored hint conclusive.
	RestoreHints bool `json:"restore_hints,omitempty"`
	// Writers replace Changes when asked for with ForWriters: user, name and
	// label of who made the commits that this page covers, each once, in the
	// order of their oldest commit there, newest first.
	Writers []Actor `json:"writers,omitempty"`
}

// Snapshot is the state of the drive that one page was read from, in the terms
// of DriveInfo. Pages with different epochs do not belong together. Seq is the
// newest commit then, also when the page shows an earlier state.
type Snapshot struct {
	Epoch string `json:"epoch"`
	Seq   int64  `json:"seq"`
}

// ListOptions narrows a listing.
type ListOptions struct {
	Folder    string // path of the folder; empty is the top
	Recursive bool
	Glob      string // ** crosses folders; a pattern without a slash matches names at any depth
	Deleted   bool   // list what is in the trash instead
	Gone      string // with Deleted: answer Gone for this path instead, and use nothing else but Limit
	AsOf      int64  // list the drive as it was after this seq; 0 is now
	Cursor    string
	Limit     int
}

// EntryPage is one page of a listing, ordered by path.
type EntryPage struct {
	Entries  []Entry   `json:"entries"`
	Cursor   string    `json:"cursor,omitempty"`
	Snapshot *Snapshot `json:"snapshot,omitempty"` // nil from an older server
	Gone     []Gone    `json:"gone,omitzero"`      // when asked for; nil from an older server, which answers with the whole trash
}

// Gone is something that was at a path when it was deleted, by itself or with a
// folder above it. A restore op brings back exactly this one by the id and rev
// of Entry.
type Gone struct {
	Entry Entry     `json:"entry"`
	Seq   int64     `json:"seq"` // the commit that took it away
	Time  time.Time `json:"time"`
	By    Actor     `json:"by"`
	With  string    `json:"with,omitempty"` // the deleted folder it is still in
}

// HistoryOptions picks changes. Zero values do not filter. Newest first.
type HistoryOptions struct {
	Path     string // an entry, or a folder and everything below it
	ID       string
	User     string
	Session  string
	ForUndo  bool       // include SharedCreate with ID
	ForStale bool       // request writer hints for folder scans
	Before   int64      // continue below this seq
	Until    *time.Time // made no later than this moment. Older servers ignore it.
	Limit    int

	// ForWriters asks for Writers, of commits made at Since or later, whatever
	// Limit is. A server answers with Changes as if neither was set if it is
	// older, if there is a filter or if the caller does not see the whole drive.
	ForWriters bool
	Since      *time.Time
}

// GrepOptions is a search through text files.
type GrepOptions struct {
	Pattern    string `json:"pattern"` // RE2 syntax
	Literal    bool   `json:"literal,omitempty"`
	IgnoreCase bool   `json:"ignore_case,omitempty"`
	Folder     string `json:"folder,omitempty"`
	Glob       string `json:"glob,omitempty"`
	Context    int    `json:"context,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Cursor     string `json:"cursor,omitempty"`
	Count      bool   `json:"count,omitempty"` // answer Counts instead of Matches; Limit and Context do not apply
}

// Count is how many lines match for one text of the first group in the pattern,
// or in one file when the pattern has no group.
type Count struct {
	Of    string `json:"of"`
	Lines int    `json:"lines"`
}

// Match is one matching line.
type Match struct {
	Path   string   `json:"path"`
	ID     string   `json:"id"`
	Rev    int64    `json:"rev"`
	Line   int      `json:"line"` // from 1
	Text   string   `json:"text"`
	Cut    bool     `json:"cut,omitempty"` // Text is part of a line longer than MaxLine
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

// GrepPage says whether every file was searched. Skipped counts those that could
// not be, each on one page only. Counts of the same text on several pages add up.
type GrepPage struct {
	Matches  []Match `json:"matches"`
	Counts   []Count `json:"counts,omitempty"`
	Cursor   string  `json:"cursor,omitempty"`
	Complete bool    `json:"complete"`
	Skipped  int     `json:"skipped,omitempty"`
}

// Drive is one drive as one caller may use it. Implementations are safe for
// concurrent use, return *Error for every refusal, and never show anything
// outside the caller's grant.
type Drive interface {
	Info(ctx context.Context) (DriveInfo, error)

	Stat(ctx context.Context, path string) (Entry, error)
	StatID(ctx context.Context, id string) (Entry, error)
	List(ctx context.Context, opt ListOptions) (EntryPage, error)
	// Manifest returns the blocks of a file revision. Rev 0 is the current one.
	Manifest(ctx context.Context, id string, rev int64) (Manifest, error)

	// ReadBlock reads part of a block the caller can see through some file.
	// Length -1 reads to the end of the block.
	ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error)
	// MissingBlocks returns the hashes the server needs before a commit may use them.
	// It must not reveal whether a block exists in a place the caller cannot see.
	MissingBlocks(ctx context.Context, hashes []string) ([]string, error)
	PutBlock(ctx context.Context, hash string, data []byte) error
	Commit(ctx context.Context, req CommitRequest) (CommitResult, error)
	// CommitAt describes the commit with this seq, if the caller can see any of its changes.
	CommitAt(ctx context.Context, seq int64) (Commit, error)

	// Changes returns what happened after a seq, oldest first.
	Changes(ctx context.Context, after int64, limit int) (ChangePage, error)
	// Watch sends the drive's seq when it moves past after, coalescing bursts.
	// The channel closes when ctx ends or the connection is lost; call it again to resume.
	Watch(ctx context.Context, after int64) (<-chan int64, error)

	// Holds lists what waits for a person. A caller that is not a
	// person, or has a prefix, sees only its own.
	Holds(ctx context.Context) ([]Hold, error)
	// SettleHold applies what a hold keeps, or drops it. A person who may write
	// can decide. A caller can also take back its own rule-held request if it
	// is the only request waiting for that decision.
	// To approve, mark is that of the HeldDetail the person saw; to drop, it is not
	// needed. With another mark it applies nothing and fails with CodeStale. From
	// then on the hold takes no more commits, so the next look at it is the last one needed.
	SettleHold(ctx context.Context, id string, approve bool, mark string) (HoldResult, error)
	// Held shows a hold with its commits to those who see it in Holds.
	Held(ctx context.Context, id string) (HeldDetail, error)

	// Rules says what is decided about changes. A caller with a prefix sees only
	// the rules that reach there.
	Rules(ctx context.Context) (Rules, error)
	// SetRules replaces them. It fails with CodeStale unless Rev is the current
	// one. Only an owner can, on a computer they signed in on.
	SetRules(ctx context.Context, rules Rules) (Rules, error)

	History(ctx context.Context, opt HistoryOptions) (ChangePage, error)
	Grep(ctx context.Context, opt GrepOptions) (GrepPage, error)
	// Search finds files by words, the best first. See SearchOptions.
	Search(ctx context.Context, opt SearchOptions) (SearchPage, error)
}
