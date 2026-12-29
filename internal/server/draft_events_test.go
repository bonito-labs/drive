package server

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestDraftReviewEvents(t *testing.T) {
	x := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	viewer, err := x.s.Store.AddUser(ctx, api.User{Name: "Reader"})
	x.must(err)
	x.must(x.boss.SetMember(ctx, x.drive.ID, viewer.ID, api.Viewer))
	reader, err := x.s.Store.Issue(ctx, viewer.ID, api.TokenRequest{Label: "desk", Kind: api.DeviceToken})
	x.must(err)
	token, err := x.boss.CreateToken(ctx, api.TokenRequest{Label: "writer", Kind: api.AgentToken})
	x.must(err)
	agent := client.New(x.as(token.Secret))
	id, seq := x.draftWithWork(agent)

	next := func(stream *bufio.Scanner, want string) {
		t.Helper()
		var lines []string
		for stream.Scan() {
			if stream.Text() == "" {
				if got := strings.Join(lines, "\n"); got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
				return
			}
			lines = append(lines, stream.Text())
		}
		t.Fatalf("waiting for %q: %v", want, stream.Err())
	}
	listen := func(secret string) *bufio.Scanner {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", x.url+"/v1/drives/"+x.drive.ID+"/events", nil)
		x.must(err)
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		x.must(err)
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatal(resp.Status)
		}
		stream := bufio.NewScanner(resp.Body)
		next(stream, ": connected")
		return stream
	}

	person := listen(x.token)
	ask := func() { x.must(agent.(api.DraftAsker).AskDraft(ctx, id, api.AskRequest{Seq: seq})) }
	ask()
	const changed = "event: holds\ndata: {}"
	next(person, changed)
	next(listen(x.token), changed)
	ask()

	// A real parent commit follows the initial snapshot on each stream. Neither
	// a retry nor a request hidden from the caller should send anything first.
	view, bot := listen(reader.Secret), listen(token.Secret)
	commit := func(drive, path string) int64 {
		d, err := x.boss.Open(ctx, drive)
		x.must(err)
		res, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: path}}})
		x.must(err)
		return res.Seq
	}
	n := commit(x.drive.ID, "published")
	for _, stream := range []*bufio.Scanner{person, view, bot} {
		next(stream, fmt.Sprintf("id: %d\nevent: seq\ndata: {\"seq\":%d}", n, n))
	}
	seq = commit(id, "more")
	next(person, changed)

	x.must(x.boss.SetMember(ctx, x.drive.ID, viewer.ID, api.Editor))
	ask()
	next(person, changed)
	next(view, changed)
	x.must(x.boss.SetMember(ctx, x.drive.ID, viewer.ID, api.Viewer))
	next(view, changed) // The previously visible request disappears.
	commit(id, "last")
	next(person, changed)
	n = commit(x.drive.ID, "again")
	next(view, fmt.Sprintf("id: %d\nevent: seq\ndata: {\"seq\":%d}", n, n))
}
