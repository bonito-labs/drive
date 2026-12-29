package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

func TestStatusClosedMount(t *testing.T) {
	c := newComputer(t)
	r := appMountRecord(t, c, "notes", "writer")
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		t.Errorf("unexpected request to the drive: %s", req.URL.Path)
	}))
	defer server.Close()
	r.URL = server.URL
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(r.save())
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	m := apitest.NewMem("Notes")
	owner := m.Open(apitest.Grant{Owner: true})
	actor := api.Actor{Kind: api.AgentToken, User: "writer", Label: "agent"}
	writer := m.Open(apitest.Grant{Actor: actor})
	_, err := owner.SetRules(ctx, api.Rules{Rules: []api.Rule{{
		ID: "own", What: []api.Act{api.ActCreate}, Where: []string{"denied.txt", "review.txt"}, Effect: api.RuleHold,
	}}})
	must(err)
	open := func(d api.Drive) *vfs.FS {
		t.Helper()
		// Match mount.line.own so this mount recognizes its approved create.
		own := func(a api.Actor) bool { return a.User == actor.User && a.Label == actor.Label && a.Kind == actor.Kind }
		fs, err := vfs.Open(ctx, vfs.Options{Dir: filepath.Join(r.state, "files"), Drive: d, Own: own})
		must(err)
		return fs
	}
	save := func(fs *vfs.FS, name string) {
		t.Helper()
		a, err := fs.Create(ctx, fsys.Root, name, 0o644, true)
		must(err)
		must(fs.Write(ctx, a.Ino, []byte("local "+name), 0))
		must(fs.Sync(ctx, a.Ino))
	}
	fs := open(unsentMount{writer})
	save(fs, "first.txt")
	must(fs.Close())
	if out := c.ok(t, "status").out; !strings.Contains(out, "Not sent yet: 1 change (first.txt). Kept on this computer. To send it, run bonito login "+r.URL+" and then bonito mount --as writer Notes.") {
		t.Fatal(out)
	}
	if out := c.ok(t, "status", "--json").out; strings.Contains(out, "last_known_problems") {
		t.Fatal(out)
	}
	fs = open(writer)
	if fs.Flush(ctx) != 0 {
		t.Fatal(fs.Status())
	}
	save(fs, "denied.txt")
	if fs.Flush(ctx) != 1 {
		t.Fatal(fs.Status())
	}
	save(fs, "review.txt")
	if fs.Flush(ctx) != 2 {
		t.Fatal(fs.Status())
	}
	must(fs.Close())
	holds, err := owner.Holds(ctx)
	must(err)
	if len(holds) != 2 {
		t.Fatalf("holds: %v", holds)
	}
	var review string
	for _, h := range holds {
		if slices.Contains(h.Paths, "denied.txt") {
			_, err = apitest.Settle(ctx, owner, h.ID, false)
			must(err)
		} else {
			review = h.ID
		}
	}
	// The decision has not reached this computer.
	first := c.ok(t, "status").out
	if !strings.Contains(first, "denied.txt, review.txt: Last seen waiting for approval") || strings.Contains(first, "refused") || strings.Contains(first, "To send it") {
		t.Errorf("unseen decision: %s", first)
	}
	fs = open(unsentMount{writer})
	for {
		st := fs.Status()
		if len(st.Problems) == 2 && strings.Contains(st.Problems[0].Message, "refused") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for refusal: %+v", st)
		case <-time.After(10 * time.Millisecond):
		}
	}
	save(fs, "offline.txt")
	must(fs.Close())
	out := c.ok(t, "status").out
	for _, want := range []string{
		"denied.txt: A person refused", "save it again", "review.txt: Last seen waiting for approval",
		"Not sent yet: 1 change (offline.txt)", "bonito login " + r.URL + " and then bonito mount --as writer Notes",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if strings.Contains(out, "bonito approve") || strings.Contains(out, "To send it, run") {
		t.Errorf("unsafe advice: %s", out)
	}
	report := func() statusMount {
		t.Helper()
		var result statusReport
		raw := c.ok(t, "status", "--json").out
		must(json.Unmarshal([]byte(raw), &result))
		if strings.Contains(raw, review) {
			t.Fatal("exposed an old approval ID")
		}
		if len(result.Mounts) != 1 {
			t.Fatalf("mounts: %+v", result.Mounts)
		}
		return result.Mounts[0]
	}
	closed := report()
	paths := []string{"denied.txt", "offline.txt", "review.txt"}
	if closed.Mounted || !slices.Equal(closed.Unsent, paths) || len(closed.LastKnown) != 2 ||
		closed.LastKnown[0].Path != paths[0] || closed.LastKnown[0].Reason != "refused" ||
		closed.LastKnown[1].Path != paths[2] || closed.LastKnown[1].Reason != "approval_requested" {
		t.Fatalf("closed: %+v", closed)
	}

	answer, err := apitest.Settle(ctx, owner, review, true)
	must(err)
	if answer.Applied != 1 {
		t.Fatalf("owner approval: %+v", answer)
	}
	if got := c.ok(t, "status").out; got != out {
		t.Fatalf("decision made while closed: %s", got)
	}
	fs = open(writer)
	defer fs.Close()
	if left := fs.Flush(ctx); left != 1 {
		t.Fatalf("after approval: %+v", fs.Status())
	}
	for _, path := range paths {
		a, err := fs.Lookup(ctx, fsys.Root, path)
		must(err)
		buf := make([]byte, 128)
		n, _, err := fs.Read(ctx, a.Ino, buf, 0)
		must(err)
		if got := string(buf[:n]); got != "local "+path {
			t.Errorf("%s: got %q", path, got)
		}
	}
	if _, err := owner.Stat(ctx, paths[0]); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("refused change on drive: %v", err)
	}
	for _, path := range paths[1:] {
		entry, err := owner.Stat(ctx, path)
		must(err)
		data, err := apitest.ReadAll(ctx, owner, entry.ID, entry.Rev)
		must(err)
		if string(data) != "local "+path {
			t.Errorf("drive %s: got %q", path, data)
		}
	}
	live := httptest.NewServer(control("test", func() mountState {
		return mountState{Folder: r.Folder, Drive: r.Drive, As: r.As, Status: fs.Status()}
	}, nil))
	defer live.Close()
	r.Address, r.Key = strings.TrimPrefix(live.URL, "http://"), "test"
	must(r.save())
	reopened := report()
	if !reopened.Mounted || len(reopened.LastKnown) != 0 || !slices.Equal(reopened.Status.UnsentPaths, paths[:1]) {
		t.Fatalf("reopened: %+v", reopened)
	}
}

func TestStatusWaitingOnFolder(t *testing.T) {
	var out bytes.Buffer
	m := statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{
		State: vfs.Connected, Unsent: 3, UnsentPaths: []string{"box", "box/a", "other"},
		Refused: 1, Problems: []vfs.Problem{{Path: "box", Message: "Refused."}},
		Blocked: 1, BlockedPaths: []string{"box/a"},
	}}}
	m.print(&out)
	if !strings.Contains(out.String(), "On the way to the server: 1 change (other).") ||
		!strings.Contains(out.String(), "Waiting on a folder change: 1 change (box/a).") {
		t.Fatal(out.String())
	}
}
