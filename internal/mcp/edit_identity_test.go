package mcp

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestEditAfterFolderReplacement(t *testing.T) {
	const p = "stage/order.txt"
	for _, mode := range []string{"save", "ask"} {
		t.Run(mode, func(t *testing.T) {
			d, w := twoWriters[1].open(t)
			made := commit(t, d, putOp("live/order.txt", firstText), putOp("next/order.txt", firstText))
			first, next := made[0].Entry, made[1].Entry
			want(t, first.Rev, next.Rev)
			o := &others{Drive: w}
			a := connect(t, o)
			// Both files were read. Only the agent's own move should carry the read along.
			want(t, readID(t, a, in{"path": "next/order.txt"}), next.ID)
			want(t, readID(t, a, in{"path": "./live/order.txt"}), first.ID)
			a.ok("move", in{"from": "live", "to": "stage"})
			commit(t, d, moveOp("stage", "old"), moveOp("next", "stage"))
			if mode == "ask" {
				rules, err := d.Rules(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.SetRules(t.Context(), api.Rules{Rev: rules.Rev, Rules: []api.Rule{{ID: "ask-first"}}}); err != nil {
					t.Fatal(err)
				}
			}

			a.refused("read", in{"path": p, "start_line": 99})
			edit := in{"action": "edit", "path": p, "old_text": "matte", "new_text": "foil"}
			args := in{"changes": []in{{"action": "write", "path": "note", "content": "ready"}, edit}}
			a.refused("change", args, "Change 2", "old/order.txt", "Read")
			a.refused("edit", in{"path": p, "old_text": "matte", "new_text": "foil"}, "Read")
			a.refused("write", in{"path": p, "content": savedText}, "Read")
			a.refused("write", in{"path": p, "rev": first.Rev, "content": savedText}, "Read")
			want(t, readID(t, a, in{"path": p}), next.ID)
			edit["file_id"] = first.ID
			a.refused("change", args, "Change 2", "old/order.txt", "Read")
			want(t, o.commits, 1) // the agent's move only
			want(t, content(t, d, "note"), "(not_found)")
			want(t, content(t, d, p), firstText)
			holds, err := d.Holds(t.Context())
			if err != nil || len(holds) != 0 {
				t.Fatalf("unexpected approval requests: %d, %v", len(holds), err)
			}

			delete(edit, "file_id")
			if mode == "ask" {
				a.refused("change", args, "approval")
				holds, err = d.Holds(t.Context())
				if err != nil || len(holds) != 1 {
					t.Fatalf("expected one approval request: %d, %v", len(holds), err)
				}
				held, err := d.Held(t.Context(), holds[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				want(t, len(held.Commits), 1)
				want(t, len(held.Commits[0].Ops), 2)
				want(t, held.Commits[0].Ops[1].ID, next.ID)
				want(t, content(t, d, "note"), "(not_found)")
				want(t, content(t, d, p), firstText)
			} else {
				a.ok("change", args)
				want(t, content(t, d, "note"), "ready")
				want(t, content(t, d, p), savedText)
			}
			want(t, o.commits, 2)
			want(t, content(t, d, "old/order.txt"), firstText)
		})
	}
}

func TestEditFileIDTakesPrecedence(t *testing.T) {
	d, a := pair(t)
	first := put(t, d, "order", firstText)
	want(t, readID(t, a, in{"path": "order", "lines": 1}), first.ID)
	commit(t, d, api.Op{Kind: api.OpDelete, Path: "order"})
	next := put(t, d, "order", firstText)
	edit := in{"path": "order", "old_text": "matte", "new_text": "foil"}
	a.refused("edit", edit, "Read")
	for _, id := range []any{"", nil, 42, first.ID} {
		edit["file_id"] = id
		a.refused("edit", edit)
	}
	edit["file_id"] = next.ID
	a.ok("edit", edit)
	want(t, content(t, d, "order"), savedText)
	edit["old_text"], edit["new_text"], edit["file_id"] = "foil", "silk", first.ID
	a.refused("edit", edit, "Read")
	delete(edit, "file_id")
	a.ok("edit", edit)
}

type editLookups struct {
	api.Drive
	mu             sync.Mutex
	stats, uploads int
}

func (d *editLookups) Stat(ctx context.Context, p string) (api.Entry, error) {
	d.mu.Lock()
	d.stats++
	d.mu.Unlock()
	return d.Drive.Stat(ctx, p)
}

func (d *editLookups) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	d.uploads++
	return d.Drive.MissingBlocks(ctx, hashes)
}

func TestChangeChecksEditIDsBeforeUpload(t *testing.T) {
	d, w := fileWriters()
	made := commit(t, d, putOp("live/x", firstText), putOp("next/x", firstText))
	trace := &editLookups{Drive: w}
	a := connect(t, trace)
	want(t, readID(t, a, in{"path": "live/x"}), made[0].Entry.ID)
	commit(t, d, moveOp("live", "old"), moveOp("next", "live"))
	first := in{"action": "edit", "path": "/live/x", "old_text": "matte", "new_text": "foil"}
	last := in{"action": "edit", "path": "./out/live/x", "old_text": "foil", "new_text": "silk", "file_id": made[0].Entry.ID}
	args := in{"changes": []in{
		{"action": "write", "path": "note", "content": strings.Repeat("a", api.MaxInline+1)},
		first, {"action": "move", "path": "live", "to": "out/"}, last,
	}}
	a.refused("change", args, "Change 4")
	last["file_id"] = made[1].Entry.ID
	first["file_id"] = made[0].Entry.ID
	a.refused("change", args, "file_id")
	want(t, trace.uploads, 0)
	want(t, content(t, d, "note"), "(not_found)")
	want(t, content(t, d, "live/x"), firstText)

	// An ID on the later edit applies to the same file before the move.
	delete(first, "file_id")
	trace.stats = 0
	a.ok("change", args)
	want(t, trace.stats, 4) // note, live/x, live and out/live
	want(t, trace.uploads, 1)
	want(t, content(t, d, "out/live/x"), strings.Replace(firstText, "matte", "silk", 1))
	want(t, content(t, d, "old/x"), firstText)
}
