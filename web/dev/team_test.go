package main

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestTeamSeed(t *testing.T) {
	ctx := context.Background()
	began := time.Now()
	srv, info := seeded(t, "team")
	t.Logf("seeded in %v", time.Since(began))
	d := open(t, srv, info.Token, info.Drive)
	files, copies, depth, total := 0, 0, 0, int64(0)
	types := map[string]int{}
	for _, name := range []string{"Halden", "Finance", "Clients"} {
		n := 0
		for _, e := range list(t, open(t, srv, info.Token, name), api.ListOptions{Recursive: true}) {
			if e.Kind == api.File {
				n++
				total += e.Size
				types[path.Ext(e.Name)]++
				depth = max(depth, strings.Count(e.Path, "/"))
				if strings.Contains(e.Name, "(conflict ") {
					copies++
				}
			}
		}
		t.Logf("%s: %d files", name, n)
		if name == "Halden" {
			files = n
		}
	}
	t.Logf("%d bytes, types %v", total, types)
	if files < 180 || files > 230 || copies != 1 || depth < 6 || total > 15<<20 {
		t.Errorf("files %d, copies %d, depth %d, bytes %d", files, copies, depth, total)
	}

	holds, err := d.Holds(ctx)
	if err != nil || len(holds) != 1 || holds[0].Files != 34 || holds[0].Actor.Label != "Cursor" {
		t.Errorf("holds %+v %v", holds, err)
	}
	if _, err := d.Stat(ctx, "Website/Archive/2025 landing page/hero-section-01.html"); err != nil {
		t.Errorf("a held file is gone: %v", err)
	}

	account, err := srv.Account(info.Token)
	if err != nil {
		t.Fatal(err)
	}
	drafts, err := account.(api.Drafts).Drafts(ctx, info.Drive)
	if err != nil || len(drafts) != 1 || drafts[0].Name != draftName || drafts[0].Creator.Label != "Claude" {
		t.Fatalf("drafts %+v %v", drafts, err)
	}
	review, err := account.(api.Drafts).ReviewDraft(ctx, drafts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range review.Changed {
		kinds = append(kinds, string(c.Kind))
	}
	slices.Sort(kinds)
	if got := strings.Join(kinds, " "); got != "delete put put put put" {
		t.Errorf("draft changes %s", got)
	}

	trash := list(t, d, api.ListOptions{Deleted: true})
	folders := 0
	for _, e := range trash {
		if e.Kind == api.Folder {
			folders++
		}
		t.Logf("trash: %s %s", e.Kind, e.Path)
	}
	if len(trash) < 9 || folders != 1 {
		t.Errorf("trash has %d items, %d folders", len(trash), folders)
	}

	for file, want := range map[string][2]int{launchPath: {9, 4}, pricePath: {5, 3}} {
		page, err := d.History(ctx, api.HistoryOptions{Path: file})
		if err != nil {
			t.Fatal(err)
		}
		authors := map[string]bool{}
		for _, c := range page.Changes {
			authors[c.Entry.Actor.Name+"/"+c.Entry.Actor.Label] = true
		}
		if len(page.Changes) != want[0] || len(authors) < want[1] {
			t.Errorf("%s: %d versions by %v", file, len(page.Changes), authors)
		}
	}

	report, err := d.Stat(ctx, reportPath)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := history.Inputs(ctx, d, report.ID, 0)
	if err != nil || len(origin.Inputs) != 2 || !origin.Changed {
		t.Errorf("inputs %+v %v", origin.Inputs, err)
	}

	page, err := d.History(ctx, api.HistoryOptions{Limit: 40})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	var ages []time.Duration
	for _, c := range page.Changes {
		if age := time.Since(c.Time); age < day && !seen[c.Seq] {
			seen[c.Seq] = true
			ages = append(ages, age.Round(time.Minute))
		}
	}
	t.Logf("last day: %v", ages)
	if len(ages) < 12 || ages[0] > 3*time.Minute {
		t.Errorf("last day: %v", ages)
	}

	encoded, err := json.Marshal(info)
	if err != nil || !strings.Contains(string(encoded), `"drive":"`+info.Drive+`"`) {
		t.Errorf("printed %s %v", encoded, err)
	}
	for i := range 24 {
		info.busy(i)
	}
	if after := list(t, d, api.ListOptions{Folder: "Testing", Glob: "Bench notes.md", Recursive: true}); len(after) != 1 {
		t.Errorf("busy wrote %v", after)
	}
}
