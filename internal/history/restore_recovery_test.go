package history

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRestoreHistoryRecovery(t *testing.T) {
	ctx := t.Context()
	d := realDrives(t)(t)
	const draft, review, final = "drafts/outline.md", "review/proposal.md", "published/plan.md"
	first := d.write(draft, "outline")
	id := d.entry(draft).ID
	d.move(draft, review)
	second := d.write(review, "reviewed")
	d.move(review, final)
	latest := d.write(final, "approved")
	parent := d.entry(final).Parent

	// Other documents now occupy both earlier names.
	d.write(draft, "next outline")
	d.write(review, "next proposal")
	others := []api.Entry{d.entry(draft), d.entry(review)}

	type version struct {
		rev        int64
		path, text string
	}
	versions := []version{{first, draft, "outline"}, {second, review, "reviewed"}, {latest, final, "approved"}}
	checkHistory := func() {
		t.Helper()
		page, err := d.History(ctx, api.HistoryOptions{ID: id})
		if err != nil {
			t.Fatal(err)
		}
		byRev := make(map[int64]api.Entry)
		for _, c := range page.Changes {
			byRev[c.Seq] = c.Entry
		}
		for _, v := range versions {
			if e := byRev[v.rev]; e.ID != id || e.Path != v.path || e.Deleted {
				t.Fatalf("history of %s at %d: got %+v, want %s", id, v.rev, e, v.path)
			}
			e, data, err := api.ReadFile(ctx, d, id, v.rev, api.MaxInline)
			if err != nil || e.ID != id || e.Rev != v.rev || string(data) != v.text {
				t.Fatalf("read %s at %d: got %+v %q, %v, want %q", id, v.rev, e, data, err, v.text)
			}
		}
	}

	for _, v := range versions[:2] {
		deleted := d.remove(final)
		checkHistory()
		m := Moment{Path: final, ID: id, Rev: v.rev}
		r, err := Restore(ctx, d, m, Options{})
		if err != nil || len(r.Left) != 0 || len(r.Commits) != 1 || len(r.Done) != 1 ||
			r.Done[0].Action != Restored || r.Done[0].ID != id || r.Done[0].Path != final {
			t.Fatalf("restore %s at %d: %+v, %v", id, v.rev, r, err)
		}
		seq := r.Commits[0]
		if e := d.entry(final); e.ID != id || e.Parent != parent || e.Rev != seq || seq != deleted+1 {
			t.Fatalf("want %s at commit %d, got %+v", id, seq, e)
		}
		versions = append(versions, version{seq, final, v.text})
		checkHistory()

		r, err = Restore(ctx, d, m, Options{})
		if err != nil || len(r.Left)+len(r.Done)+len(r.Commits) != 0 || d.seq() != seq {
			t.Fatalf("replay %s at %d: %+v, %v", id, v.rev, r, err)
		}
		checkHistory()
		for _, other := range others {
			if e := d.entry(other.Path); e.ID != other.ID || e.Rev != other.Rev {
				t.Fatalf("restore touched %s: got %+v, want %+v", other.Path, e, other)
			}
		}
		d.want("drafts/\ndrafts/outline.md \"next outline\"\npublished/\npublished/plan.md \"" + v.text + "\"\nreview/\nreview/proposal.md \"next proposal\"\n")
	}
}
