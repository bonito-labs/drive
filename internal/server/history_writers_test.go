package server

import (
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestHistoryWriters(t *testing.T) {
	l := newLinking(t)
	e := l.put("a.txt", []byte("a"))
	l.put("b.txt", []byte("b"))
	commit, err := l.drive.CommitAt(t.Context(), e.Rev)
	if err != nil {
		t.Fatal(err)
	}
	west, east := time.FixedZone("west", -7*3600), time.FixedZone("east", 9*3600)
	for when, want := range map[time.Time]int{
		commit.Time:                                      1,
		commit.Time.Add(time.Hour):                       0,
		time.Time{}:                                      1,
		time.Unix(0, math.MinInt64):                      1,
		time.Date(0, 1, 1, 0, 0, 0, 0, east):             1, // the year before in UTC
		time.Date(9999, 12, 31, 23, 59, 59, 0, west):     0, // the next year in UTC
		time.Unix(0, math.MaxInt64).Add(time.Nanosecond): 0,
	} {
		page, err := l.drive.History(t.Context(), api.HistoryOptions{ForWriters: true, Since: &when})
		if err != nil || len(page.Writers) != want || len(page.Changes) != 0 || page.More {
			t.Errorf("since %v: %+v, %v, want %d writer(s)", when, page, err, want)
		}
		if want == 1 && len(page.Writers) == 1 && page.Writers[0] != (api.Actor{User: e.Actor.User, Name: "Boss", Label: "setup"}) {
			t.Errorf("since %v: %+v", when, page.Writers)
		}
	}
	info, err := l.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{
		"for_writers=maybe": http.StatusBadRequest, "for_writers=true&since=yesterday": http.StatusBadRequest,
		"for_writers=true&since=": http.StatusBadRequest, "since=yesterday": http.StatusOK,
	} {
		if status := l.get(l.owner, "/v1/drives/"+info.ID+"/history?"+query, &api.ChangePage{}); status != want {
			t.Errorf("%s: status %d, want %d", query, status, want)
		}
	}
}
