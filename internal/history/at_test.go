package history

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/store"
)

func TestAtAfterTheClockWasPutRight(t *testing.T) {
	mem := apitest.NewMem("test")
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	mem.SetClock(func() time.Time { return now })
	d := &drive{T: t, Drive: mem.Open(apitest.Grant{Actor: ada})}
	start := now
	for _, s := range []time.Duration{10, 30, 15} {
		now = start.Add(s * time.Second)
		d.write("a.md", s.String())
	}
	for s, want := range map[time.Duration]int64{9: 0, 10: 1, 14: 1, 15: 3, 20: 3, 30: 3} {
		if seq, err := At(t.Context(), d, start.Add(s*time.Second)); seq != want || err != nil {
			t.Errorf("at %d s: %d %v, want %d", s, seq, err, want)
		}
	}
}

func TestAtInAFolderBesideManyChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("creates more changes than one page looks at")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(t.TempDir(), store.Options{})
	must(err)
	t.Cleanup(func() { s.Close() })
	first, err := s.Setup(ctx, ada.Name, "laptop")
	must(err)
	boss, err := s.Account(first.Secret, "")
	must(err)
	info, err := boss.CreateDrive(ctx, "d")
	must(err)
	whole, err := boss.Open(ctx, info.ID)
	must(err)
	d := &drive{T: t, Drive: whole}
	d.write("docs/a.md", "1")
	for i := range 25 {
		d.write("other/note.md", fmt.Sprint(i))
	}
	for i := range 21 {
		var ops []api.Op
		for j := range api.MaxOps {
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("other/%d/%d", i, j), Content: &api.Content{}})
		}
		d.commit(ops...)
	}
	last := d.write("docs/a.md", "2")
	made, err := boss.CreateToken(ctx, api.TokenRequest{Label: "agent", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: "docs"}}})
	must(err)
	agent, err := s.Account(made.Secret, "")
	must(err)
	docs, err := agent.Open(ctx, info.ID)
	must(err)
	if seq, err := At(ctx, docs, time.Now().Add(time.Hour)); seq != last || err != nil {
		t.Fatalf("%d %v, want %d", seq, err, last)
	}
}

// A folder can have a page with nothing on it but an older page to ask for.
type blankHistory struct {
	api.Drive
	pages int
	stuck bool
}

func (d *blankHistory) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	d.pages++
	if d.pages > 2 {
		return api.ChangePage{}, fmt.Errorf("asked again for the same page")
	}
	if opt.Before == 0 || d.stuck {
		return api.ChangePage{Next: 2, More: true}, nil
	}
	return d.Drive.History(ctx, opt)
}

func TestAtWithAnEmptyHistoryPage(t *testing.T) {
	d := newDrive(t)
	d.write("a.md", "first")
	d.write("b.md", "hidden")
	for _, stuck := range []bool{false, true} {
		pages := &blankHistory{Drive: d, stuck: stuck}
		got, err := At(t.Context(), pages, time.Now().Add(time.Hour))
		if pages.pages != 2 || !stuck && (got != 1 || err != nil) || stuck && (got != 0 || err == nil) {
			t.Errorf("stuck %v: got %d, %v after %d pages", stuck, got, err, pages.pages)
		}
	}
}
