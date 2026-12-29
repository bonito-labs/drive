package mcp

import (
	"context"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type appendLookups struct {
	editLookups
	byID int
}

func (d *appendLookups) StatID(ctx context.Context, id string) (api.Entry, error) {
	d.byID++
	return d.Drive.StatID(ctx, id)
}

func TestAppendFileIDRace(t *testing.T) {
	for _, tc := range []struct {
		name, row  string
		sameWriter bool
	}{
		{"same writer, same row", "mine", true},
		{"same writer, distinct rows", "other", true},
		{"different writers, same row", "mine", false},
		{"different writers, distinct rows", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, w := fileWriters()
			e := put(t, d, "log", "seed\n")
			peer := d
			if tc.sameWriter {
				peer = w
			}
			other := connect(t, peer)
			r := &racing{Drive: w, before: func() {
				other.ok("write", in{"path": "log", "append": true, "file_id": e.ID, "content": tc.row}, "rev 2")
			}}
			trace := &appendLookups{editLookups: editLookups{Drive: r}}
			a := connect(t, trace)
			a.ok("write", in{"path": "log", "append": true, "file_id": e.ID, "content": "mine"}, "Appended", "rev 3")
			want(t, trace.stats, 1)
			want(t, trace.byID, 0)
			want(t, content(t, d, "log"), "seed\n"+tc.row+"\nmine\n")
			want(t, readID(t, a, in{"path": "log"}), e.ID)
		})
	}
}

func TestAppendFileIDReuseDuringCommit(t *testing.T) {
	d, w := fileWriters()
	made := commit(t, d, putOp("live/log", "seed\n"), putOp("next/log", "seed\n"))
	r := &racing{Drive: w, before: func() {
		commit(t, d, moveOp("live", "old"), moveOp("next", "live"))
	}}
	a := connect(t, r)
	args := in{"path": "live/log", "append": true, "content": "mine", "file_id": made[0].Entry.ID}
	a.refused("write", args)
	want(t, readID(t, a, in{"path": "live/log"}), made[1].Entry.ID)
	want(t, content(t, d, "live/log"), "seed\n")
	want(t, content(t, d, "old/log"), "seed\n")
	args["path"] = "old/log"
	a.ok("write", args, "Appended")
	want(t, content(t, d, "old/log"), "seed\nmine\n")
}

func TestAppendFileIDUnconfirmed(t *testing.T) {
	d, w := fileWriters()
	e := put(t, d, "log", "seed\n")
	link := &lostCommitAnswer{Drive: w, reply: api.Errorf(api.CodeUnavailable, "reply lost")}
	a := connect(t, link)
	args := in{"path": "log", "append": true, "content": "mine", "file_id": e.ID}
	a.refused("write", args, "Do not resend", e.ID, "prev_rev 1", "offset 5", "history")
	want(t, link.attempts, 2)
	want(t, content(t, d, "log"), "seed\nmine\n")
}

func TestAppendFileIDDeleted(t *testing.T) {
	d, w := fileWriters()
	e := put(t, d, "log", "seed\n")
	a := connect(t, &racing{Drive: w, before: func() {
		commit(t, d, api.Op{Kind: api.OpDelete, Path: "log"})
	}})
	args := in{"path": "log", "append": true, "file_id": e.ID, "content": "mine"}
	a.refused("write", args, "gone", e.ID)
	a.refused("write", args, "gone", e.ID)
	want(t, paths(t, d), "")
	put(t, d, "log", "seed\n")
	a.refused("write", args, "gone", e.ID)
	want(t, content(t, d, "log"), "seed\n")
}
