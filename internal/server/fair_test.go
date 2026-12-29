package server

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// largeCommit sends a commit too large to be taken at once, and returns the status.
func (x *site) largeCommit(token, drive string, body io.Reader) int {
	r, err := http.NewRequest(http.MethodPost, x.url+"/v1/drives/"+drive+"/commits", body)
	if err != nil {
		return 0
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 45 * time.Second}).Do(r)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func wholeCommit() io.Reader {
	return strings.NewReader(`{"key":"` + api.NewKey() + `",` + strings.Repeat(" ", smallCommit) + `"ops":[{"kind":"mkdir","path":"a"}]}`)
}

func TestOnePersonCannotTakeEveryPlace(t *testing.T) {
	x := open(t)
	sam, err := x.s.Store.AddUser(t.Context(), api.User{Name: "Sam", Admin: true})
	x.must(err)
	theirs, err := x.s.Store.Issue(t.Context(), sam.ID, api.TokenRequest{Label: "desk", Kind: api.DeviceToken})
	x.must(err)
	account, err := x.s.Store.Account(theirs.Secret, "")
	x.must(err)
	drive, err := account.CreateDrive(t.Context(), "mine")
	x.must(err)

	var sending []*io.PipeWriter
	ended := make(chan int, largeCommits)
	defer func() {
		for _, w := range sending {
			w.Close()
		}
		for range sending {
			<-ended
		}
	}()
	for _, label := range []string{"one", "two", "three"} {
		token, err := x.boss.CreateToken(t.Context(), api.TokenRequest{Label: label, Kind: api.AgentToken})
		x.must(err)
		for range largeCommits / 3 {
			body, w := io.Pipe()
			sending = append(sending, w)
			go func() { ended <- x.largeCommit(token.Secret, x.drive.ID, body) }()
			_, err = w.Write([]byte("{"))
			x.must(err)
		}
	}
	// Each of them has a place or waits for one.
	for until := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		largeTurns.mu.Lock()
		n := 0
		for _, q := range largeTurns.of {
			n += q.users
		}
		largeTurns.mu.Unlock()
		if n == len(sending) {
			break
		}
		if time.Now().After(until) {
			t.Fatal("only so many arrived:", n)
		}
	}
	time.Sleep(100 * time.Millisecond)
	got := make(chan int, 1)
	go func() { got <- x.largeCommit(theirs.Secret, drive.ID, wholeCommit()) }()
	select {
	case status := <-got:
		if status != http.StatusOK {
			t.Fatal("status", status)
		}
	case <-time.After(5 * time.Second):
		t.Error("someone else waits behind one person's tokens")
		defer func() { <-got }()
	}
}

func TestACommitThatWaitedForItsPlaceIsRead(t *testing.T) {
	if testing.Short() {
		t.Skip("waits longer than a request may stall")
	}
	x := open(t)
	if !largeTurns.places.TryAcquire(largeCommits) {
		t.Fatal("places are taken")
	}
	got := make(chan int, 1)
	go func() { got <- x.largeCommit(x.token, x.drive.ID, wholeCommit()) }()
	time.Sleep(2*bodyWait + 2*time.Second)
	largeTurns.places.Release(largeCommits)
	if status := <-got; status != http.StatusOK {
		t.Fatal("status", status)
	}
}
