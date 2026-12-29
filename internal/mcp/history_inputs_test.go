package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestHistoryInputsFollowIDs(t *testing.T) {
	m := apitest.NewMem("test")
	m.SetClock(func() time.Time { return time.Unix(0, 0) })
	d := m.Open(ada)
	a := connect(t, d)
	order := put(t, d, "live/order", "400")
	rate := put(t, d, "rate", "1")
	offer := put(t, d, "offer", "free")
	for _, e := range []api.Entry{order, rate, offer} {
		a.ok("read", in{"path": e.Path})
	}
	a.ok("write", in{"path": "draft", "content": "recommend 400"})
	a.ok("move", in{"from": "draft", "to": "report"})
	a.ok("move", in{"from": order.Path, "to": "queue/order"})
	put(t, d, order.Path, "400")
	put(t, d, "queue/order", "1400")
	a.ok("move", in{"from": rate.Path, "to": "rates/new"})
	a.ok("delete", in{"paths": []string{offer.Path}})
	put(t, d, offer.Path, "free")

	out, err := d.Stat(t.Context(), "report")
	if err != nil {
		t.Fatal(err)
	}
	reader := connect(t, m.Open(apitest.Grant{Actor: bot.Actor, ReadOnly: true}))
	got := reader.ok("history", in{"path": "./report", "inputs": true})
	want(t, got, fmt.Sprintf(`"report" rev 5, File ID %s. Content written in seq 4 by Ada on 1970-01-01 00:00 UTC.
Recorded inputs (paths at each revision and now)
  gone  File ID %s  recorded "offer" rev 3, now missing or no longer visible
  changed  File ID %s  recorded "live/order" rev 1, now "queue/order" rev 8 by Ada
  current  File ID %s  recorded "rate" rev 2, now "rates/new" rev 9`, out.ID, offer.ID, order.ID, rate.ID))

	// Inspecting metadata must not record the sources on a later write.
	other := connect(t, d)
	other.ok("history", in{"path": "report", "inputs": true})
	other.ok("write", in{"path": "unrelated", "content": "note"}, "rev 12")
	commit, err := d.CommitAt(t.Context(), 12)
	if err != nil {
		t.Fatal(err)
	}
	want(t, len(commit.Reads), 0)
}

func TestHistoryInputsVisibilityAndRestore(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	a := connect(t, d)
	private := put(t, d, "private/source", "one")
	a.ok("read", in{"path": private.Path})
	a.ok("write", in{"path": "reports/out", "content": "A"})
	a.ok("write", in{"path": "private/note", "content": "B"})
	a.ok("move", in{"from": "private/note", "to": "reports/moved"})
	reader := connect(t, m.Open(apitest.Grant{Actor: bot.Actor, Prefix: "reports", ReadOnly: true}))
	got := reader.ok("history", in{"path": "reports/out", "inputs": true}, "No recorded inputs are visible")
	if strings.Contains(got, "private") || strings.Contains(got, private.ID) {
		t.Fatal(got)
	}
	got = reader.ok("history", in{"path": "reports/moved", "inputs": true})
	want(t, got, "reports/moved was restored at revision 4. The original writer and inputs are unknown. Check the sources manually.")
}

func TestHistoryInputsAmbiguousRestore(t *testing.T) {
	m := apitest.NewMem("test")
	m.SetClock(func() time.Time { return time.Unix(100, 0) })
	d := m.Open(ada)
	a := connect(t, d)
	put(t, d, "candidate", "source")
	a.ok("read", in{"path": "candidate"})
	a.ok("write", in{"path": "out", "content": "A"})
	// Two independent writes have the same content and timestamp.
	for _, text := range []string{"B", "A", "C"} {
		put(t, d, "out", text)
	}
	a.ok("restore", in{"path": "out", "rev": 2})
	a.ok("move", in{"from": "out", "to": "final"})
	got := a.ok("history", in{"path": "final", "inputs": true})
	want(t, got, "final was restored at revision 6. The original writer and inputs are unknown. Check the sources manually.")
}

func TestHistoryInputsArguments(t *testing.T) {
	d, a := pair(t)
	put(t, d, "docs/note", "one")
	for _, args := range []in{
		{}, {"path": "/"},
		{"path": "docs/note", "stale": true},
		{"path": "docs/note", "before": 2},
		{"path": "docs/note", "limit": 1},
		{"path": "docs/note", "session": "me"},
	} {
		args["inputs"] = true
		a.refused("history", args, "only inputs and the path")
	}
	a.refused("history", in{"path": "docs", "inputs": true}, "folder")
	a.refused("history", in{"path": "missing", "inputs": true}, "nothing at missing")
	a.ok("history", in{"path": "docs/note", "inputs": true}, "No recorded inputs are visible")
}

type inputHistory struct {
	api.Drive
	hidden  string
	queries []api.HistoryOptions
}

func (d *inputHistory) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	d.queries = append(d.queries, opt)
	if opt.ID == d.hidden {
		return api.ChangePage{}, nil
	}
	return d.Drive.History(ctx, opt)
}

func TestHistoryInputsUnavailablePath(t *testing.T) {
	d, a := pair(t)
	source := put(t, d, "source", "data")
	a.ok("read", in{"path": source.Path})
	a.ok("write", in{"path": "out", "content": "report"})
	a.ok("move", in{"from": source.Path, "to": "new"})
	wrapped := &inputHistory{Drive: d, hidden: source.ID}
	reader := connect(t, wrapped)
	reader.ok("history", in{"path": "out", "limit": 300}, "1 now\treport")
	want(t, wrapped.queries, []api.HistoryOptions{{Path: "out", Limit: 200}})
	reader.ok("history", in{"path": "out", "inputs": true}, `recorded (path unavailable) rev 1, now "new" rev 3`)
	want(t, len(wrapped.queries), 3)
	want(t, wrapped.queries[2], api.HistoryOptions{ID: source.ID, Before: 2, Limit: 1})
}

func TestHistoryInputsTextBudget(t *testing.T) {
	d, agents := overServer(t, 1)
	req := api.CommitRequest{Key: api.NewKey()}
	for i := range api.MaxReads {
		path := fmt.Sprintf("%04d-%s", i, strings.Repeat("é", 100))
		req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{}})
	}
	sources, err := d.Commit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req = api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "out", Content: &api.Content{}}}}
	for _, op := range sources.Results {
		req.Reads = append(req.Reads, api.Read{ID: op.Entry.ID, Rev: op.Entry.Rev})
	}
	if _, err := d.Commit(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	got := agents[0].ok("history", in{"path": "out", "inputs": true}, "limit of 1000 recorded reads", "Earlier reads may be missing")
	shown := strings.Count(got, "\n  current  File ID ")
	if shown == 0 || len(got) > maxText || !utf8.ValidString(got) || !strings.Contains(got, fmt.Sprintf("\n%d more inputs omitted.", api.MaxReads-shown)) {
		t.Fatalf("%d bytes for %d inputs, ending %q", len(got), shown, got[max(0, len(got)-120):])
	}
	t.Logf("%d bytes for %d of %d inputs", len(got), shown, api.MaxReads)
}
