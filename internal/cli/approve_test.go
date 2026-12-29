package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

// asked runs then every time that the question was written, before an answer is typed.
type asked struct {
	bytes.Buffer
	question string
	then     func(times int) (answer string)
	times    int
	typed    io.Writer
}

func (a *asked) Write(p []byte) (int, error) {
	a.Buffer.Write(p)
	if bytes.Contains(p, []byte(a.question)) {
		a.times++
		answer := a.then(a.times)
		go io.WriteString(a.typed, answer)
	}
	return len(p), nil
}

func TestApproveOnlyWhatWasShown(t *testing.T) {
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
	for i := range 220 {
		add = append(add, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("f/%03d.txt", i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
	}
	made, err := owner.Commit(ctx, api.CommitRequest{Key: "add", Ops: add})
	if err != nil {
		t.Fatal(err)
	}
	left := func() int {
		t.Helper()
		page, err := owner.List(ctx, api.ListOptions{Folder: "f"})
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Entries)
	}
	remove := func(from, to int) {
		t.Helper()
		var ops []api.Op
		for _, r := range made.Results[from:to] {
			ops = append(ops, api.Op{Kind: api.OpDelete, ID: r.Entry.ID, Base: r.Entry.Rev})
		}
		if _, err := agent.Commit(ctx, api.CommitRequest{Key: fmt.Sprint("remove ", from), Ops: ops}); api.CodeOf(err) != api.CodeHeld {
			t.Fatalf("not held: %v", err)
		}
	}
	remove(0, 30)
	holds, err := owner.Holds(ctx)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}

	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = old })
	stdin, typed := io.Pipe()
	defer typed.Close()
	screen := &asked{question: "Delete them?", typed: typed}
	screen.then = func(times int) string {
		if n := left(); n != 220 {
			t.Errorf("asked %d times, and %d files are left", times, n)
		}
		remove(30*times, 30*times+30) // the agent does not stop
		return "y\n"
	}
	var out bytes.Buffer
	if status := run(ctx, Env{Stdin: stdin, Stdout: &out, Stderr: screen, Getenv: func(k string) string { return c[k] }}, []string{"approve", holds[0].ID}); status != 0 {
		t.Fatalf("%d %s%s", status, screen, &out)
	}
	said := screen.String()
	if screen.times != 2 || !strings.Contains(said, "delete 30 files") || !strings.Contains(said, "not the same any more") || !strings.Contains(said, "delete 60 files") {
		t.Errorf("asked %d times:\n%s", screen.times, said)
	}
	if !strings.Contains(out.String(), "Deleted 60 files.") || !strings.Contains(out.String(), "More waits for you") || left() != 160 {
		t.Errorf("%s%d files left", &out, left())
	}
	if holds, err = owner.Holds(ctx); err != nil || len(holds) != 1 || holds[0].Files != 30 {
		t.Errorf("what came later: %+v %v", holds, err)
	}
	if _, err := owner.SettleHold(ctx, holds[0].ID, false, ""); err != nil {
		t.Fatal(err)
	}

	// The agent and a member put more into a folder while the person looks at what goes with it.
	seq := func() int64 {
		t.Helper()
		info, err := owner.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return info.Seq
	}
	add = add[:0]
	for i := range 30 {
		add = append(add, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("old/%02d.txt", i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
	}
	if _, err := owner.Commit(ctx, api.CommitRequest{Key: "old", Ops: add}); err != nil {
		t.Fatal(err)
	}
	folder := api.Op{Kind: api.OpDelete, Path: "old", Base: 1 << 62}
	if _, err := agent.Commit(ctx, api.CommitRequest{Key: "ahead", Ops: []api.Op{folder}}); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("a revision that is still to come: %v", err)
	}
	folder.Base = seq()
	if _, err := agent.Commit(ctx, api.CommitRequest{Key: "folder", Ops: []api.Op{folder}}); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	if holds, err = owner.Holds(ctx); err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	screen.Reset()
	out.Reset()
	screen.times = 0
	screen.then = func(times int) string {
		if times > 1 {
			return "y\n"
		}
		page, err := owner.List(ctx, api.ListOptions{Folder: "f"})
		if err != nil {
			t.Error(err)
		}
		var moves []api.Op
		for _, e := range page.Entries[:155] {
			moves = append(moves, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "old/moved-" + e.Name})
		}
		if _, err := agent.Commit(ctx, api.CommitRequest{Key: "move", Ops: moves}); err != nil {
			t.Error(err)
		}
		if _, err := owner.Commit(ctx, api.CommitRequest{Key: "new", Ops: []api.Op{{Kind: api.OpPut, Path: "old/new.txt", Content: &api.Content{Size: 1, Inline: []byte("n")}}}}); err != nil {
			t.Error(err)
		}
		return "y\n"
	}
	if status := run(ctx, Env{Stdin: stdin, Stdout: &out, Stderr: screen, Getenv: func(k string) string { return c[k] }}, []string{"approve", holds[0].ID}); status != 0 {
		t.Fatalf("%d %s%s", status, screen, &out)
	}
	page, err := owner.List(ctx, api.ListOptions{Folder: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if said := screen.String(); screen.times != 2 || strings.Count(said, "delete 30 files") != 2 || !strings.Contains(said, "came there since: 156 files") || !strings.Contains(out.String(), "Deleted 30 files.") || len(page.Entries) != 156 {
		t.Errorf("asked %d times, and %d files are left:\n%s%s", screen.times, len(page.Entries), said, &out)
	}
}
