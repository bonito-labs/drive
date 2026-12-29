package api

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// DeleteGuard says what should happen when a commit deletes a lot. Many small
// deletes by the same token within ten minutes count together.
type DeleteGuard string

const (
	// GuardDefault holds what agents and sandboxes delete, and lets a person's own commands through.
	GuardDefault DeleteGuard = ""
	// GuardHold always holds. Mounts and folder sync send it, as they cannot tell why files went away.
	GuardHold DeleteGuard = "hold"
	// GuardMeant lets a delete through that a person confirmed. Only a person's own
	// device can say so: from an agent or sandbox it means GuardDefault.
	GuardMeant DeleteGuard = "meant"
)

// ManyDeletes reports whether deleting this many files of a drive with total
// files needs a person's approval.
func ManyDeletes(deleted, total int) bool { return deleted > 20 || deleted > 5 && deleted*4 >= total }

// HoldWindow is how long deletes by one token, and the tokens it made, count
// together. A token made to see less than its maker is not charged with the
// maker's deletes; what it deletes is charged to the maker.
const HoldWindow = 10 * time.Minute

// HoldReason says why something waits for a person.
type HoldReason string

const (
	HeldDeletes HoldReason = "deletes" // it deletes a lot
	HeldByRule  HoldReason = "rule"    // a rule of the drive says so
)

// Hold is what waits for a person: all commits of a caller that deletes a lot, or
// one commit that a rule stops. Nothing in it has been applied.
type Hold struct {
	ID      string    `json:"id"`
	Actor   Actor     `json:"actor"`
	Message string    `json:"message,omitempty"` // of the first commit
	Files   int       `json:"files"`             // how many files would go, or are under the rule
	Paths   []string  `json:"paths"`             // the first few of them, or folders when Files is 0
	Commits int       `json:"commits"`
	Created time.Time `json:"created"`

	Reason HoldReason `json:"reason"`
	Rule   *Rule      `json:"rule,omitempty"`
}

// HeldDetail is all of a hold as it was at one moment. Those who can decide
// also see what a yes would do then. Mark stands for exactly that, and SettleHold
// wants it back with a yes. Files and Paths of the Hold of a large delete are then
// those that would go, which can be fewer than were asked for.
type HeldDetail struct {
	Hold    Hold         `json:"hold"`
	Commits []HeldCommit `json:"commits"`
	Mark    string       `json:"mark,omitempty"`
	Would   *HoldResult  `json:"would,omitempty"`
	Goes    []string     `json:"goes,omitempty"`    // the files that a yes deletes, at most MaxGoes
	Folders *HoldFolders `json:"folders,omitempty"` // only when Goes is truncated for a large delete

	// Each folder delete covers its whole subtree at the path it had
	// when deleted. Only a person deciding sees these. Older servers
	// omit both fields even when folders would go.
	DeletedFolders          []string `json:"deleted_folders,omitempty"`
	DeletedFoldersTruncated bool     `json:"deleted_folders_truncated,omitempty"`
}

// HoldFolders counts all direct parents of files that would go. Top names at
// most five with a file in Goes, by total files descending then path ascending.
type HoldFolders struct {
	Count int          `json:"count"`
	Top   []HoldFolder `json:"top"`
}

type HoldFolder struct {
	Path  string `json:"path"` // empty for the top folder
	Files int    `json:"files"`
}

const (
	MaxGoes           = 100_000
	MaxDeletedFolders = 1000
)

// AddDeletedFolder keeps the first MaxDeletedFolders paths in lexical order.
// The trial can visit siblings in a different order each time.
func (d *HeldDetail) AddDeletedFolder(path string) {
	i, found := slices.BinarySearch(d.DeletedFolders, path)
	if found {
		return
	}
	if len(d.DeletedFolders) == MaxDeletedFolders {
		d.DeletedFoldersTruncated = true
		if i == MaxDeletedFolders {
			return
		}
		d.DeletedFolders = d.DeletedFolders[:MaxDeletedFolders-1]
	}
	d.DeletedFolders = slices.Insert(d.DeletedFolders, i, path)
}

// Shows fills in what a yes would do. The paths in goes are sorted.
func (d *HeldDetail) Shows(mark string, would HoldResult, goes []string) {
	d.Mark, d.Would, d.Goes = mark, &would, goes[:min(len(goes), MaxGoes)]
	d.Folders = nil
	if d.Hold.Reason == HeldDeletes {
		d.Hold.Files, d.Hold.Paths = would.Files, goes[:min(len(goes), HoldPaths)]
		if len(goes) > MaxGoes && len(goes) == would.Files {
			d.Folders = deletionFolders(goes)
		}
	}
}

// Files in a folder can sort on either side of a subfolder. Keep its count
// until we leave its prefix, so only ancestors need space alongside the top five.
func deletionFolders(goes []string) *HoldFolders {
	type folder struct {
		prefix string
		files  int
		listed bool
	}
	var open []folder
	var result HoldFolders
	finish := func() {
		f := open[len(open)-1]
		open = open[:len(open)-1]
		result.Count++
		if !f.listed {
			return
		}
		result.Top = append(result.Top, HoldFolder{Path: strings.TrimSuffix(f.prefix, "/"), Files: f.files})
		slices.SortFunc(result.Top, func(a, b HoldFolder) int {
			return cmp.Or(cmp.Compare(b.Files, a.Files), cmp.Compare(a.Path, b.Path))
		})
		result.Top = result.Top[:min(5, len(result.Top))]
	}
	for i, path := range goes {
		prefix := path[:strings.LastIndexByte(path, '/')+1]
		for len(open) > 0 && !strings.HasPrefix(prefix, open[len(open)-1].prefix) {
			finish()
		}
		if len(open) == 0 || open[len(open)-1].prefix != prefix {
			open = append(open, folder{prefix: prefix, listed: i < MaxGoes})
		}
		open[len(open)-1].files++
	}
	for len(open) > 0 {
		finish()
	}
	return &result
}

// Ahead refuses a revision that the drive has not come to. A later change would
// pass for one that the caller has seen.
func Ahead(base, seq int64) error {
	if base <= seq {
		return nil
	}
	return Errorf(CodeStale, "This is based on revision %d, and the drive has only come to %d. Look at the drive again, then redo your change.", base, seq)
}

// SettledMark refuses a yes to other content than what a hold has now.
func SettledMark(given, now string) error {
	switch given {
	case now:
		return nil
	case "":
		return Errorf(CodeInvalid, "To let this go ahead, send the mark of what was shown to the person. The answer that shows what waits has it.")
	}
	return Errorf(CodeStale, "What waits is no longer what was shown. Nothing was changed. Look at it again.")
}

// Refused is what the one who asked is told when a person said no.
func Refused(reason HoldReason, by string) *Error {
	if reason == HeldByRule {
		return Errorf(CodeForbidden, "%s refused this change. Nothing was changed.", by)
	}
	return Errorf(CodeForbidden, "%s refused to delete these files. They are still there.", by)
}

// HoldPaths is how many paths a Hold names.
const HoldPaths = 20

// HoldResult says what approving a hold did. Files that changed while the
// delete waited are kept, and the others are deleted.
type HoldResult struct {
	Applied int `json:"applied"` // commits
	Stale   int `json:"stale"`   // commits left out because something in them had changed
	Files   int `json:"files"`   // files deleted
	Kept    int `json:"kept"`    // files left, as they changed while it waited
}
