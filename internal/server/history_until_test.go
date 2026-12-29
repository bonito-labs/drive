package server

import (
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestHistoryUntil(t *testing.T) {
	l := newLinking(t)
	l.put("a.txt", []byte("a"))
	saved, err := l.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(), Session: "notes",
		Ops: []api.Op{{Kind: api.OpMkdir, Path: "notes"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	commit, err := l.drive.CommitAt(t.Context(), saved.Seq)
	if err != nil {
		t.Fatal(err)
	}
	l.put("b.txt", []byte("b"))
	for when, want := range map[time.Time]int{
		commit.Time: 1, commit.Time.Add(-time.Nanosecond): 0,
	} {
		page, err := l.drive.History(t.Context(), api.HistoryOptions{Until: &when, Session: "notes"})
		if err != nil || len(page.Changes) != want || want == 1 && page.Changes[0].Seq != saved.Seq {
			t.Errorf("until %v: %v, %v, want %d change(s) for notes", when, page.Changes, err, want)
		}
	}
	info, err := l.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "yesterday", "2026-05-01", "2026-02-30T00:00:00Z"} {
		if status := l.get(l.owner, "/v1/drives/"+info.ID+"/history?until="+invalid, &api.ChangePage{}); status != http.StatusBadRequest {
			t.Errorf("until=%q: status %d", invalid, status)
		}
	}
}

func TestHistoryUntilFarMoments(t *testing.T) {
	l := newLinking(t)
	l.put("a.txt", []byte("a"))
	west, east := time.FixedZone("west", -7*3600), time.FixedZone("east", 9*3600)
	for when, want := range map[time.Time]int{
		time.Date(9999, 12, 31, 23, 59, 59, 0, west):      1, // the next year in UTC
		time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC):      1,
		time.Unix(0, math.MaxInt64).Add(time.Nanosecond):  1,
		time.Unix(0, math.MinInt64).Add(-time.Nanosecond): 0,
		time.Date(0, 1, 1, 0, 0, 0, 0, east):              0, // the year before in UTC
		time.Time{}:                                       0,
	} {
		page, err := l.drive.History(t.Context(), api.HistoryOptions{Until: &when})
		if err != nil || len(page.Changes) != want {
			t.Errorf("until %v: %d changes, %v, want %d", when, len(page.Changes), err, want)
		}
	}
}
