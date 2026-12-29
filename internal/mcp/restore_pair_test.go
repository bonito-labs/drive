package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// A renamed file is deleted, its folder is moved, and both former paths
// are reused. Check the receipt against a fresh read after closing the store.
func TestRestoreRenamedFileAndMovedParent(t *testing.T) {
	const draft, deleted, dest = "outline.md", "team/agenda.md", "archive/agenda.md"
	const aside = "archive/next.md"
	dir := t.TempDir()
	var login, driveID string
	open := func(t *testing.T) api.Drive {
		t.Helper()
		ctx := t.Context()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		s, err := store.Open(dir, store.Options{})
		must(err)
		t.Cleanup(func() { must(s.Close()) })
		if login == "" {
			device, err := s.Setup(ctx, "Ada", "laptop")
			must(err)
			login = device.Secret
		}
		account, err := s.Account(login, "")
		must(err)
		if driveID == "" {
			info, err := account.CreateDrive(ctx, "meetings")
			must(err)
			driveID = info.ID
		}
		d, err := account.Open(ctx, driveID)
		must(err)
		return d
	}
	var first, edited, template, other, blocker api.Entry
	var before int64
	var reply string
	if !t.Run("retry after moving the occupant", func(t *testing.T) {
		d := open(t)
		a := connect(t, d)
		first = put(t, d, draft, "Monday\n")
		a.ok("move", in{"from": draft, "to": deleted})
		edited = put(t, d, deleted, "Tuesday\n")
		want(t, edited.ID, first.ID)
		a.ok("read", in{"path": deleted})
		a.ok("delete", in{"paths": []string{deleted}})
		a.ok("move", in{"from": "team", "to": "archive"})
		template = put(t, d, draft, "template")
		other = put(t, d, deleted, "new team")
		blocker = put(t, d, dest, "next meeting")
		args := in{"path": deleted, "id": first.ID, "rev": first.Rev}
		a.ok("restore", args, "Nothing was restored.", "Left alone")
		info, err := d.Info(t.Context())
		if err != nil || info.Seq != blocker.Rev {
			t.Fatalf("commit over occupied target: %+v, %v", info, err)
		}
		want(t, content(t, d, dest), "next meeting")
		a.ok("move", in{"from": dest, "to": aside})
		info, err = d.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		before = info.Seq
		reply = a.ok("restore", args)
	}) {
		return
	}

	d := open(t)
	ctx := t.Context()
	for _, f := range []struct {
		path, id, text string
		rev            int64
	}{
		{draft, template.ID, "template", template.Rev},
		{deleted, other.ID, "new team", other.Rev},
		{aside, blocker.ID, "next meeting", before},
	} {
		e, err := d.Stat(ctx, f.path)
		if err != nil || e.ID != f.id || e.Rev != f.rev || e.ID == first.ID {
			t.Fatalf("unexpected bystander at %s: %+v, %v", f.path, e, err)
		}
		want(t, content(t, d, f.path), f.text)
	}
	for rev, text := range map[int64]string{first.Rev: "Monday\n", edited.Rev: "Tuesday\n"} {
		e, data, err := api.ReadFile(ctx, d, first.ID, rev, api.MaxInline)
		if err != nil || e.ID != first.ID || e.Rev != rev || string(data) != text {
			t.Fatalf("history at %d: %+v, %q, %v", rev, e, data, err)
		}
	}
	info, err := d.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	back, err := d.Stat(ctx, dest)
	if api.CodeOf(err) == api.CodeNotFound && info.Seq == before && strings.HasPrefix(reply, "Nothing was restored.") {
		t.Fatalf("vacant destination refused after moving the occupant: %s", reply)
	}
	if err != nil || back.ID != first.ID || back.Parent != edited.Parent || back.Rev != before+1 || info.Seq != back.Rev {
		t.Fatalf("wrong restore after reopening: %+v, %v, seq %d, reply %q", back, err, info.Seq, reply)
	}
	want(t, content(t, d, dest), "Monday\n")
	expected := fmt.Sprintf("Restored %s to the content of rev %d, as new rev %d.\n- %s: It came back from the trash.", dest, first.Rev, back.Rev, dest)
	if reply != expected {
		t.Fatalf("receipt disagrees with reopened store: got %q, want %q", reply, expected)
	}
}
