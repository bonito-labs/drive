package api

import (
	"context"
	"time"
)

// Drafts is what an Account can also do on a server that keeps drafts.
//
// A draft is a drive that starts as a copy of another one, or of one folder of
// it. Open takes its id, or "drive/name of the draft". Its seqs and revs go on
// from those of the drive: up to where it was made they mean the same versions
// in both, and later ones are its own.
type Drafts interface {
	// Drafts lists the drafts of a drive that the caller can see, also dropped
	// ones that can be opened again. Newest first.
	Drafts(ctx context.Context, drive string) ([]Draft, error)
	CreateDraft(ctx context.Context, drive string, req DraftRequest) (Draft, error)
	// ReviewDraft says what accepting would change.
	ReviewDraft(ctx context.Context, draft string) (DraftReview, error)
	// UpdateDraft brings in what happened on the drive since the draft was made
	// or last updated.
	UpdateDraft(ctx context.Context, draft string) (DraftReview, error)
	// AcceptDraft makes one commit on the drive. Only a person who may write there can.
	AcceptDraft(ctx context.Context, draft string, req AcceptRequest) (Acceptance, error)
	// DropDraft throws a draft away. ReopenDraft brings it back for some time.
	DropDraft(ctx context.Context, draft string) error
	ReopenDraft(ctx context.Context, draft string) error
}

// DraftCleaner releases an unused task snapshot. Checking for any intervening
// work and dropping the draft must happen in the same transaction.
type DraftCleaner interface {
	DropUnusedDraft(ctx context.Context, draft string) error
}

// DraftAsker lets the creator ask people who can accept a draft to review it.
type DraftAsker interface {
	// AskDraft returns CodeStale if the draft has changed since the caller looked.
	AskDraft(ctx context.Context, draft string, req AskRequest) error
}

// AskRequest takes the Seq and Round of the draft the caller reviewed.
type AskRequest struct {
	Seq   int64 `json:"seq"`
	Round int64 `json:"round,omitempty"`
}

// DraftAsk records who asked for a review of this version.
type DraftAsk struct {
	By   Actor     `json:"by"`
	Time time.Time `json:"time"`
	Seq  int64     `json:"seq"`
}

// MaxDraftChanges is how many entries one acceptance can change.
const MaxDraftChanges = 50000

// DraftRequest asks for a draft. Without a folder it covers all that the caller sees.
type DraftRequest struct {
	Name   string `json:"name"`
	Folder string `json:"folder,omitempty"`
}

// Draft describes a draft.
type Draft struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Drive   string     `json:"drive"`            // id of the drive it is a draft of
	Folder  string     `json:"folder,omitempty"` // what it covers, or empty for the whole drive
	Creator Actor      `json:"creator"`
	Created time.Time  `json:"created"`
	Worked  time.Time  `json:"worked"` // when someone last did something in it
	Seq     int64      `json:"seq"`
	Changes int        `json:"changes"`           // how many entries differ from the drive
	Behind  int64      `json:"behind,omitempty"`  // commits of the drive that are not in it yet
	Round   int64      `json:"round,omitempty"`   // distinguishes versions when accepting or dropping leaves Seq unchanged
	Asked   *DraftAsk  `json:"asked,omitempty"`   // shown to people who may accept it
	Dropped *time.Time `json:"dropped,omitempty"` // it can be opened again for 30 days
}

// DraftChange is one entry that differs from the drive.
type DraftChange struct {
	Kind  OpKind `json:"kind"`  // put, mkdir, move, delete or restore; a file that was moved and edited is a put
	Entry Entry  `json:"entry"` // in the draft; for a delete, where it was
	// Was is the entry on the drive that this change replaces, as of the last
	// update. Its rev is one of the drive.
	Was *Entry `json:"was,omitempty"`
	// Conflict is a file in the draft with what the drive says, when both
	// changed the same lines. To settle it, put what should stay into Entry and
	// delete the file.
	Conflict *Entry `json:"conflict,omitempty"`
	Reason   string `json:"reason,omitempty"` // why this one cannot be accepted, or was not
	Files    int    `json:"files,omitempty"`  // how many files go with a deleted folder; 0 from an older server
}

// DraftReview is a draft at one moment. Send its Seq, Base and, when present,
// Opening to AcceptDraft.
type DraftReview struct {
	Draft
	Base    int64         `json:"base"`              // seq of the drive it is compared with
	Changed []DraftChange `json:"changed"`           // by path
	Opening string        `json:"opening,omitempty"` // identifies this draft until it is dropped or the server restored
}

// AcceptRequest picks what to accept. A second request with the same key gets
// the answer of the first.
type AcceptRequest struct {
	Key     string   `json:"key"`
	Seq     int64    `json:"seq"` // Seq and Base of the review. If anything picked changed since, the request is refused with CodeStale
	Base    int64    `json:"base"`
	Only    []string `json:"only,omitempty"` // ids of entries, or none for all
	Message string   `json:"message,omitempty"`
	Opening string   `json:"opening,omitempty"` // CodeStale if this no longer matches the review
}

// Acceptance says what an accept did. What is in Left stays in the draft.
type Acceptance struct {
	Seq      int64         `json:"seq,omitempty"` // of the commit, or 0 if there was nothing to accept
	Accepted int           `json:"accepted"`
	Left     []DraftChange `json:"left"`
}

// Accepted is on a commit that came from a draft. Its actor is who worked in
// the draft, or the person who accepted it if several did.
type Accepted struct {
	By      Actor   `json:"by"`
	Draft   string  `json:"draft"`
	Name    string  `json:"name"`
	Writers []Actor `json:"writers,omitempty"` // when there are several
}
