package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestWaitingIsBounded(t *testing.T) {
	defer func(n int, b int64) { maxWaiting, maxWaitingBytes = n, b }(maxWaiting, maxWaitingBytes)
	maxWaiting = 3
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	gone := many(t, d, "team", 40)
	sub := many(t, d, "team/sub", 5)
	by, bot := agent(t, a, d, "team", 0)
	req, _ := putAside(t, bot, gone[:30]...)
	full := func(d api.Drive, ops ...api.Op) {
		t.Helper()
		if err := commitOps(d, ops...); api.CodeOf(err) != api.CodeFull {
			t.Fatal(err)
		}
	}
	for range 2 { // asking again takes a place too
		if err := commitOps(bot, req.Ops...); api.CodeOf(err) != api.CodeHeld {
			t.Fatal(err)
		}
	}
	full(bot, req.Ops...)
	full(bot, gone[30])
	// A narrower access that it made has no room of its own.
	_, child := agent(t, by, bot, "team/sub", 0)
	full(child, sub[0])
	if _, err := bot.Commit(bg, req); api.CodeOf(err) != api.CodeHeld {
		t.Fatal("the first one still waits:", err)
	}
	maxWaiting, maxWaitingBytes = 100, 100
	full(bot, gone...)
	if files, err := d.List(bg, api.ListOptions{Folder: "team", Recursive: true}); err != nil || len(files.Entries) != 46 {
		t.Fatal("a refused commit deleted:", len(files.Entries), err)
	}
}
