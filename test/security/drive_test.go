package security

import (
	"context"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func mem(*testing.T) apitest.Open {
	m := apitest.NewMem("security")
	return func(_ *testing.T, g apitest.Grant) api.Drive { return m.Open(g) }
}

// memGaps are real weaknesses of apitest.Mem and the contract, recorded in the threat model.
var memGaps = map[string]string{
	"MoveInHidesEarlierRevisions":         "moving a file into a scope exposes and allows restoring its whole earlier history",
	"ScopeThatIsAFileCannotWriteBesideIt": "a conflict copy of the scope path itself lands outside the scope",
	"ErrorsNeverShowEntriesOutside":       "CodeExists carries the outside entry that stands where a parent of the scope should be",
	"RenameAboveTheScopeIsReported":       "renaming or deleting a parent of the scope produces no change for the scoped caller",
}

func TestDriveMem(t *testing.T) {
	known = maps.Clone(memGaps)
	defer func() { known = map[string]string{} }()
	Drive(t, mem)
}

// broken changes one thing about a correct drive.
type broken struct {
	name  string
	wrap  func(m *apitest.Mem, g apitest.Grant) api.Drive
	fails []string // checks that must notice
}

// existenceOracle answers forbidden for an id that is hidden rather than absent.
type existenceOracle struct {
	api.Drive
	all api.Drive
}

func (o existenceOracle) StatID(ctx context.Context, id string) (api.Entry, error) {
	e, err := o.Drive.StatID(ctx, id)
	if err != nil {
		if _, there := o.all.StatID(ctx, id); there == nil {
			return api.Entry{}, api.Errorf(api.CodeForbidden, "Not yours.")
		}
	}
	return e, err
}

// openBlocks reads blocks without asking who may.
type openBlocks struct {
	api.Drive
	all api.Drive
}

func (o openBlocks) ReadBlock(ctx context.Context, hash string, off, n int64) (io.ReadCloser, error) {
	return o.all.ReadBlock(ctx, hash, off, n)
}

// trustingGrep takes any amount of context.
type trustingGrep struct{ api.Drive }

func (g trustingGrep) Grep(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
	if opt.Context < 0 || opt.Context > api.MaxContext {
		panic("context out of range")
	}
	return g.Drive.Grep(ctx, opt)
}

// wordyCopies gives conflict copies names of any length.
type wordyCopies struct{ api.Drive }

func (w wordyCopies) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	res, err := w.Drive.Commit(ctx, req)
	for _, r := range res.Results {
		if r.Copy != nil {
			r.Copy.Path += strings.Repeat(" (conflict)", 30)
		}
	}
	return res, err
}

// uncheckedMove projects one folder move into a recursive listing as if only
// its destination had been checked. The rest of the tree stays where it was.
type uncheckedMove struct {
	api.Drive
	from, to string
}

func (d *uncheckedMove) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := d.Drive.Commit(ctx, req)
	if len(req.Ops) != 1 || req.Ops[0].Kind != api.OpMove || api.CodeOf(err) != api.CodeBadName {
		return result, err
	}
	op := req.Ops[0]
	entry, statErr := d.Drive.StatID(ctx, op.ID)
	if statErr != nil || entry.Kind != api.Folder {
		return result, err
	}
	d.from, d.to = entry.Path, op.To
	entry.Path = op.To
	return api.CommitResult{Results: []api.OpResult{{Outcome: api.Applied, Entry: entry}}}, nil
}

func (d *uncheckedMove) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	page, err := d.Drive.List(ctx, opt)
	if err == nil && d.from != "" {
		for i, e := range page.Entries {
			if e.Path == d.from || strings.HasPrefix(e.Path, d.from+"/") {
				page.Entries[i].Path = d.to + e.Path[len(d.from):]
			}
		}
	}
	return page, err
}

var mutants = []broken{
	{
		name: "moves that check only the destination",
		wrap: func(m *apitest.Mem, g apitest.Grant) api.Drive {
			return &uncheckedMove{Drive: m.Open(g)}
		},
		fails: []string{"MoveCannotMakeUnaddressablePaths"},
	},
	{
		name: "long conflict names",
		wrap: func(m *apitest.Mem, g apitest.Grant) api.Drive {
			return wordyCopies{m.Open(g)}
		},
		fails: []string{"ConflictCopyNameStaysLegal"},
	},
	{
		name: "scope ignored",
		wrap: func(m *apitest.Mem, g apitest.Grant) api.Drive {
			g.Prefix = ""
			return m.Open(g)
		},
		fails: []string{
			"HiddenLooksAbsent", "ScopedWritesStayInScope", "LookalikeAndTrickPaths", "LearnedIDsAfterMoveOut",
			"HistoryFiltersAndTimeTravel", "ForeignCursors", "BlocksAndKeys", "ConflictCopiesStayInScope",
			"RenamedOrDeletedScope", "RandomActivityNeverLeaks", "MovedOutOldRevisionsAreGone",
			"MoveOutHidesTheNewName", "UndoesNamesOnlyVisibleCommits", "MixedCommitMessageStaysOutside", "ReplayedKeyRespectsTheScope",
		},
	},
	{
		name: "read only ignored",
		wrap: func(m *apitest.Mem, g apitest.Grant) api.Drive {
			g.ReadOnly = false
			return m.Open(g)
		},
		fails: []string{"ReadOnlyChangesNothing"},
	},
	{
		name: "existence oracle",
		wrap: func(m *apitest.Mem, g apitest.Grant) api.Drive {
			return existenceOracle{m.Open(g), m.Open(apitest.Grant{Actor: g.Actor})}
		},
		fails: []string{"HiddenLooksAbsent"},
	},
	{
		name: "context unchecked",
		wrap: func(m *apitest.Mem, g apitest.Grant) api.Drive {
			return trustingGrep{m.Open(g)}
		},
		fails: []string{"NegativeGrepContextIsRefused"},
	},
	{
		name: "blocks unguarded",
		wrap: func(m *apitest.Mem, g apitest.Grant) api.Drive {
			return openBlocks{m.Open(g), m.Open(apitest.Grant{Actor: g.Actor})}
		},
		fails: []string{"HiddenLooksAbsent", "LearnedIDsAfterMoveOut", "RandomActivityNeverLeaks"},
	},
}

func TestDriveChecksCanFail(t *testing.T) {
	byName := map[string]check{}
	for _, c := range checks {
		byName[c.name] = c
	}
	seen := map[string]bool{}
	for _, b := range mutants {
		fresh := func(*testing.T) apitest.Open {
			m := apitest.NewMem("security")
			return func(_ *testing.T, g apitest.Grant) api.Drive { return b.wrap(m, g) }
		}
		for _, name := range b.fails {
			seen[name] = true
			if len(execute(t, fresh, byName[name])) == 0 {
				t.Errorf("%s did not notice: %s", name, b.name)
			}
		}
	}
	for _, c := range checks {
		if _, gap := memGaps[c.name]; !gap && !seen[c.name] {
			t.Errorf("no broken drive shows that %s can fail", c.name)
		}
	}
}
