package api_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestHeldDeleteFolders(t *testing.T) {
	goes := []string{
		"README.md", "about.txt",
		"archive/a.txt", "archive/old/a.txt", "archive/old/b.txt", "archive/z.txt",
		"drafts/v1/a.txt", "drafts/v1/b.txt", "exports/a.txt", "exports/b.txt",
	}
	media := api.MaxGoes - len(goes) + 3
	for i := range media {
		goes = append(goes, fmt.Sprintf("media/%06d.jpg", i))
	}
	// Only the root and media have files on both sides of the preview limit.
	goes = append(goes, "private/a", "private/b", "private/c", "private/d", "z.txt")

	would := api.HoldResult{Applied: 2, Stale: 1, Files: len(goes), Kept: 7}
	d := api.HeldDetail{Hold: api.Hold{Reason: api.HeldDeletes, Files: would.Files + would.Kept}}
	d.Shows("review", would, slices.Clone(goes))
	if d.Mark != "review" || d.Would == nil || *d.Would != would || d.Hold.Files != would.Files ||
		!slices.Equal(d.Hold.Paths, goes[:api.HoldPaths]) || !slices.Equal(d.Goes, goes[:api.MaxGoes]) {
		t.Fatal("folder summary changed the delete preview")
	}

	folders := func(d api.HeldDetail) json.RawMessage {
		t.Helper()
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		return fields["folders"]
	}
	want := fmt.Sprintf(`{"count":7,"top":[
		{"path":"media","files":%d},
		{"path":"","files":3},
		{"path":"archive","files":2},
		{"path":"archive/old","files":2},
		{"path":"drafts/v1","files":2}
	]}`, media)
	var gotSummary, wantSummary any
	if err := json.Unmarshal([]byte(want), &wantSummary); err != nil {
		t.Fatal(err)
	}
	if got := folders(d); len(got) == 0 {
		t.Error("missing folders for truncated delete preview")
	} else if err := json.Unmarshal(got, &gotSummary); err != nil || !reflect.DeepEqual(gotSummary, wantSummary) {
		t.Errorf("folders = %s, want %s", got, want)
	}

	for _, tc := range []struct {
		name          string
		reason        api.HoldReason
		files, listed int
	}{
		{"at limit", api.HeldDeletes, api.MaxGoes, api.MaxGoes},
		{"missing file", api.HeldDeletes, len(goes), len(goes) - 1},
		{"extra file", api.HeldDeletes, len(goes) - 1, len(goes)},
		{"rule", api.HeldByRule, len(goes), len(goes)},
	} {
		reused := d
		reused.Hold.Reason = tc.reason
		reused.Shows("updated", api.HoldResult{Files: tc.files}, goes[:tc.listed])
		if got := folders(reused); got != nil {
			t.Errorf("%s: expected folders to be omitted, got %s", tc.name, got)
		}
	}
}
