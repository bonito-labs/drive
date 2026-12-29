package server

import (
	"context"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

type staleTraffic struct {
	api.Drive
	cap                   int
	shared, byID, commits atomic.Int32
}

func (d *staleTraffic) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	if opt.ID == "" {
		d.shared.Add(1)
	} else {
		d.byID.Add(1)
	}
	if d.cap > 0 && (opt.Limit == 0 || opt.Limit > d.cap) {
		opt.Limit = d.cap
	}
	page, err := d.Drive.History(ctx, opt)
	if err == nil && page.WriterHints != (opt.ID == "") {
		return api.ChangePage{}, api.Errorf(api.CodeInternal, "Unexpected writer hints for ID %q.", opt.ID)
	}
	return page, err
}

func (d *staleTraffic) CommitAt(ctx context.Context, seq int64) (api.Commit, error) {
	d.commits.Add(1)
	return d.Drive.CommitAt(ctx, seq)
}

func TestHistoryHintsOnlyForStale(t *testing.T) {
	ctx := t.Context()
	l := newLinking(t)
	a, b := l.put("a", []byte("one")), l.put("b", []byte("two"))
	save := func(op api.Op, reads ...api.Read) api.Entry {
		t.Helper()
		r, err := l.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Reads: reads, Ops: []api.Op{op}})
		if err != nil {
			t.Fatal(err)
		}
		return r.Results[0].Entry
	}
	report := save(api.Op{Kind: api.OpPut, Path: "old/report", Content: &api.Content{}},
		api.Read{ID: a.ID, Rev: a.Rev}, api.Read{ID: b.ID, Rev: b.Rev})
	save(api.Op{Kind: api.OpPut, ID: a.ID, Base: a.Rev, Content: &api.Content{}})
	cur := report
	for i := range 25 {
		if i == 12 {
			save(api.Op{Kind: api.OpMove, Path: "old", Base: report.Rev, To: "reports"})
			l.put("reports/notes", []byte("unrelated"))
		}
		cur = save(api.Op{Kind: api.OpPut, ID: cur.ID, Base: cur.Rev, Exec: !cur.Exec, Content: &api.Content{}})
	}
	for _, opt := range []api.HistoryOptions{{}, {Path: "reports"}, {ID: report.ID}, {ID: report.ID, ForUndo: true}} {
		page, err := l.drive.History(ctx, opt)
		if err != nil || page.WriterHints || len(page.Changes) < 2 {
			t.Fatal(page, err)
		}
		for _, c := range page.Changes {
			if c.SameContent || c.DeviceReads {
				t.Errorf("history %+v included stale hints at revision %d", opt, c.Seq)
			}
		}
	}

	// Both the continuations and the seek before the rename need hints.
	// The only ID lookup in a folder scan is for checking the changed input.
	for _, tc := range []struct{ cap, filePages, folderPages int }{{0, 3, 2}, {10, 4, 4}} {
		file := &staleTraffic{Drive: l.drive, cap: tc.cap}
		o, hidden, err := history.StaleFile(ctx, file, cur, false)
		if err != nil || hidden != 0 || !o.Changed || o.Entry.Path != "reports/report" || o.Commit.Seq != report.Rev ||
			len(o.Inputs) != 2 || o.Inputs[0].State != history.Changed || o.Inputs[1].State != history.Current {
			t.Fatal(o, hidden, err)
		}
		folder := &staleTraffic{Drive: l.drive, cap: tc.cap}
		r, err := history.StaleWith(ctx, folder, history.StaleOptions{Folder: "reports"})
		if err != nil || !r.Checked || r.More || r.Hidden != 0 || !reflect.DeepEqual(r.Outputs, []history.Origin{o}) {
			t.Fatal(r, err)
		}
		if folder.byID.Load() != 1 || folder.commits.Load() != 1 || int(folder.shared.Load()) != tc.folderPages || int(file.byID.Load()) != tc.filePages {
			t.Fatalf("cap %d: folder %d shared, %d ID, %d commits, file %d ID", tc.cap, folder.shared.Load(), folder.byID.Load(), folder.commits.Load(), file.byID.Load())
		}
	}
	save(api.Op{Kind: api.OpPut, ID: cur.ID, Base: cur.Rev, Content: &api.Content{Size: 1, Inline: []byte("x")}})
	d := &staleTraffic{Drive: l.drive}
	r, err := history.StaleWith(ctx, d, history.StaleOptions{Folder: "reports"})
	if err != nil || r.Checked || r.More || len(r.Outputs) != 0 || d.commits.Load() != 0 || d.byID.Load() != 0 || d.shared.Load() != 1 {
		t.Fatal("ordinary overwrite", r, err)
	}
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if code := l.get(l.owner, "/v1/drives/"+info.ID+"/history?for_stale=bad", &api.ChangePage{}); code != http.StatusBadRequest {
		t.Fatalf("invalid for_stale: status %d", code)
	}
}
