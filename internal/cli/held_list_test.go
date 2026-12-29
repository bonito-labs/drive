package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestFolderCounts(t *testing.T) {
	var files []string
	add := func(folder string, n int) {
		for i := range n {
			files = append(files, strings.TrimPrefix(fmt.Sprintf("%s/%d", folder, i), "/"))
		}
	}
	check := func(want ...string) {
		t.Helper()
		var got []string
		for _, f := range byFolder(files, 4) {
			got = append(got, f.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
		files = nil
	}
	add("a/b/c", 60)
	check("60 files in a/b/c")
	add("a/b/c", 60)
	add("a/b/d", 5)
	add("a/b", 1)
	check("60 files in a/b/c", "5 files in a/b/d", "1 file directly in a/b")
	for i := range 9 {
		add(fmt.Sprint("many/", i), 10)
	}
	add("x/y", 80)
	add("", 2)
	check("90 files in many", "80 files in x/y", "2 files in no folder")
	for i := range 9 {
		add(fmt.Sprint(i), 10)
	}
	check("90 files in all of the drive")
}

func TestApproveSaysWhereManyFilesAre(t *testing.T) {
	ctx := context.Background()
	c := newComputer(t)
	c.up(t)
	secret := strings.TrimSpace(c.ok(t, "token", "create", "--label", "robot").out)
	agent, err := client.New(client.Config{URL: c.saved(t).URL, Token: secret}).Open(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := client.New(clientConfig(c.saved(t))).Open(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	var add []api.Op
	put := func(p string) {
		add = append(add, api.Op{Kind: api.OpPut, Path: p, Content: &api.Content{Size: 1, Inline: []byte("x")}})
	}
	for i := range 90 {
		put(fmt.Sprintf("Old/photos/%02d.jpg", i))
		put(fmt.Sprintf("keep/%02d.txt", i))
	}
	for i := range 8 {
		put(fmt.Sprintf("Old/notes/%02d.md", i))
	}
	put("one.txt")
	if _, err := owner.Commit(ctx, api.CommitRequest{Key: "add", Ops: add}); err != nil {
		t.Fatal(err)
	}
	old, err := owner.Stat(ctx, "Old")
	if err != nil {
		t.Fatal(err)
	}
	one, err := owner.Stat(ctx, "one.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Commit(ctx, api.CommitRequest{Key: "remove", Ops: []api.Op{{Kind: api.OpDelete, ID: old.ID, Base: one.Rev}, {Kind: api.OpDelete, Path: "one.txt", Base: one.Rev}}}); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	e, err := owner.Stat(ctx, "Old/notes/07.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Commit(ctx, api.CommitRequest{Key: "edit", Ops: []api.Op{{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: &api.Content{Size: 1, Inline: []byte("y")}}}}); err != nil {
		t.Fatal(err)
	}
	holds, err := owner.Holds(ctx)
	if err != nil || len(holds) != 1 || holds[0].Files != 99 {
		t.Fatal(holds, err)
	}
	id := holds[0].ID
	listed := strings.Split(strings.TrimSpace(c.ok(t, "approve", "--list", id).out), "\n")
	if len(listed) != 98 || slices.Contains(listed, "Old/notes/07.md") || !slices.Contains(listed, "one.txt") {
		t.Errorf("%d files listed: %q", len(listed), listed)
	}
	r := c.ok(t, "approve", id, "--yes")
	for _, want := range []string{"delete 98 files from Drive", "  90 files in Old/photos\n  7 files in Old/notes\n  1 file in no folder\nNot deleted, as they changed or came there since: 1 file\n", "approve --list " + id} {
		if !strings.Contains(r.errOut, want) {
			t.Errorf("%q is not in:\n%s", want, r.errOut)
		}
	}
	if !strings.Contains(r.out, "Deleted 98 files.\nKept 1 file") {
		t.Error(r.out)
	}
}
