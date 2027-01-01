package store

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

func TestDraftConflictPaths(t *testing.T) {
	// Leave 48 bytes for the file name. Both stems shorten to the same name.
	prefix := strings.Repeat(strings.Repeat("d", 252)+"/", 16)
	stem := strings.Repeat("n", 43)
	t.Run("both edited", func(t *testing.T) {
		s := fresh(t)
		made, err := s.Setup(bg, "Olive", "Jose\u0301")
		must(t, err)
		a, err := s.Account(made.Secret, "")
		must(t, err)
		info, err := a.CreateDrive(bg, "team")
		must(t, err)
		d := openAs(t, s, made.Secret, info.ID)
		files := []api.Entry{
			putFile(t, d, prefix+stem+"1.md", "base", 0),
			putFile(t, d, prefix+stem+"2.md", "base", 0),
		}
		draft, on := drafted(t, a, d, "try")
		for _, f := range files {
			putFile(t, on, f.Path, "mine", f.Rev)
			putFile(t, d, f.Path, "theirs", f.Rev)
		}
		r, err := a.UpdateDraft(bg, draft.ID)
		must(t, err)
		seen := map[string]bool{}
		for _, change := range r.Changed {
			c := change.Conflict
			if c == nil {
				continue
			}
			if len(c.Path) > names.MaxPath || !strings.HasPrefix(c.Path, prefix) || !strings.HasSuffix(c.Path, ").md") || seen[c.Path] {
				t.Fatalf("unexpected copy %q at %d bytes", c.Name, len(c.Path))
			}
			got, err := on.Stat(bg, c.Path)
			must(t, err)
			if got.CopyOf != change.Entry.ID || got.CID != change.Was.CID {
				t.Fatal("wrong drive copy")
			}
			seen[c.Path] = true
		}
		if len(seen) != 2 {
			t.Fatalf("got %d copies", len(seen))
		}
	})
	t.Run("no room for a conflict suffix", func(t *testing.T) {
		a, d := person(t, fresh(t))
		p := prefix + strings.Repeat("d", 46) + "/a"
		base := putFile(t, d, p, "base", 0)
		draft, on := drafted(t, a, d, "try")
		mine := putFile(t, on, p, "mine", base.Rev)
		theirs := putFile(t, d, p, "theirs", base.Rev)
		r, err := a.UpdateDraft(bg, draft.ID)
		must(t, err)
		got, err := on.Stat(bg, p)
		must(t, err)
		if got.CID != mine.CID || len(r.Changed) != 1 || r.Changed[0].Conflict == nil {
			t.Fatal("missing original or conflict copy")
		}
		copy, err := on.StatID(bg, r.Changed[0].Conflict.ID)
		must(t, err)
		if copy.CID != theirs.CID {
			t.Fatal("wrong conflict copy")
		}
	})
	t.Run("both created", func(t *testing.T) {
		a, d := person(t, fresh(t))
		putFile(t, d, prefix+"seed", "base", 0)
		draft, on := drafted(t, a, d, "try")
		mine := putFile(t, on, prefix+stem, "mine", 0)
		putFile(t, d, mine.Path, "theirs", 0)
		r, err := a.UpdateDraft(bg, draft.ID)
		must(t, err)
		got, err := on.StatID(bg, mine.ID)
		must(t, err)
		if len(got.Path) > names.MaxPath || !strings.Contains(got.Name, " (conflict try ") {
			t.Fatalf("unexpected name %q at %d bytes", got.Name, len(got.Path))
		}
		_, err = a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Seq: r.Seq, Base: r.Base, Key: api.NewKey()})
		must(t, err)
	})
	t.Run("folder replaced by file", func(t *testing.T) {
		a, d := person(t, fresh(t))
		folder := apply(t, d, api.Op{Kind: api.OpMkdir, Path: prefix + stem})
		draft, on := drafted(t, a, d, "try")
		mine := putFile(t, on, folder.Path+"/a", "mine", 0)
		apply(t, d, api.Op{Kind: api.OpDelete, ID: folder.ID, Base: folder.Rev})
		putFile(t, d, folder.Path, "theirs", 0)
		_, err := a.UpdateDraft(bg, draft.ID)
		must(t, err)
		got, err := on.StatID(bg, mine.ID)
		must(t, err)
		if len(got.Path) > names.MaxPath || !strings.Contains(got.Path, " (conflict try ") {
			t.Fatalf("unexpected rehomed path of %d bytes", len(got.Path))
		}
	})
}
