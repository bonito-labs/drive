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

// countedLog counts the pages that a lookup reads.
type countedLog struct {
	api.Drive
	pages   int
	forgets bool // Until, as an older server does
}

func (d *countedLog) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	d.pages++
	if d.forgets {
		opt.Until = nil
	}
	return d.Drive.History(ctx, opt)
}

func TestAtAsksOnce(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	start := now
	s, err := store.Open(t.TempDir(), store.Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	first, err := s.Setup(t.Context(), ada.Name, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	boss, err := s.Account(first.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := boss.CreateDrive(t.Context(), "d")
	if err != nil {
		t.Fatal(err)
	}
	whole, err := boss.Open(t.Context(), info.ID)
	if err != nil {
		t.Fatal(err)
	}
	mem := apitest.NewMem("test")
	mem.SetClock(func() time.Time { return now })
	for name, open := range map[string]api.Drive{"store": whole, "mem": mem.Open(apitest.Grant{Actor: ada})} {
		d := &drive{T: t, Drive: open}
		for i := range 30 {
			now = start.Add(time.Duration(i+1) * time.Second)
			d.write("a.md", fmt.Sprint(i))
		}
		for when, want := range map[time.Time]int64{
			time.Time{}: 0, start: 0, start.Add(time.Second): 1, start.Add(3*time.Second - 1): 2, start.Add(3 * time.Second): 3, start.Add(time.Hour): 30,
			time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC): 30, time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC): 0,
		} {
			for _, older := range []bool{false, true} {
				c := &countedLog{Drive: open, forgets: older}
				if seq, err := At(t.Context(), c, when); seq != want || err != nil {
					t.Errorf("%s, older server %v, at %v: %d %v, want %d", name, older, when, seq, err, want)
				}
				pages := 1
				if older && want < 30 {
					pages++ // First try a single change, then ask for a full page.
				}
				if c.pages != pages {
					t.Errorf("%s, older server %v, at %v: %d pages, want %d", name, older, when, c.pages, pages)
				}
			}
		}
	}
}
