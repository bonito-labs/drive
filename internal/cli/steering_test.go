package cli

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/rules"
)

// feed does what a mount does with its drive.
type feed struct {
	t     *testing.T
	drive api.Drive
	path  string
	seq   int64
	w     *steeringWatch
	stop  func()
}

func (f *feed) start() {
	ctx, stop := context.WithCancel(context.WithoutCancel(f.t.Context()))
	w := watchSteering(ctx, f.path)
	f.w, f.stop = w, func() {
		done := make(chan struct{})
		w.do(func() { close(done) })
		select {
		case <-done:
		case <-ctx.Done():
		}
		stop()
	}
	f.t.Cleanup(f.stop) // the next test may change the time zone
}

func (f *feed) list() {
	f.t.Helper()
	info, err := f.drive.Info(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	f.seq = info.Seq
	if err := eachEntry(f.t.Context(), watchedDrive{f.drive, f.w}, api.ListOptions{Recursive: true, AsOf: info.Seq, Limit: 3}, func([]api.Entry) error { return nil }); err != nil {
		f.t.Fatal(err)
	}
}

func (f *feed) follow() {
	f.t.Helper()
	for {
		page, err := watchedDrive{f.drive, f.w}.Changes(f.t.Context(), f.seq, 2)
		if err != nil {
			f.t.Fatal(err)
		}
		f.seq = page.Next
		for _, c := range page.Changes {
			if c.Kind == api.OpRestore && c.Entry.Kind == api.Folder {
				f.list()
				break
			}
		}
		if !page.More {
			return
		}
	}
}

func inline(text string) *api.Content {
	return &api.Content{Size: int64(len(text)), Inline: []byte(text)}
}

// knows waits for the work in the background.
func (f *feed) knows() (paths []string) {
	done := make(chan struct{})
	f.w.do(func() { close(done) })
	<-done
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	for _, s := range f.w.kept.Files {
		paths = append(paths, s.Path)
	}
	slices.Sort(paths)
	return paths
}

func TestSteeringWatchKeepsUp(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	some := func(from []string) string { return from[random.IntN(len(from))] }
	for round := range 30 {
		mem := apitest.NewMem("x")
		d := mem.Open(apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ann", Kind: api.DeviceToken}})
		f := &feed{t: t, drive: d, path: filepath.Join(t.TempDir(), "steering.json")}
		f.start()
		folders, files := []string{"a", "a/.claude", ".vscode", "b", "b/c", ".github", ".github/prompts"}, []string{"CLAUDE.md", "tasks.json", "x.md", ".envrc", "prompts"}
		place := func() string { return some(folders) + "/" + some(files) }
		var gone []api.Entry
		last := "a/x.md"
		for step := range 40 {
			var op api.Op
			switch p := some(folders); random.IntN(8) {
			case 0, 1, 2, 3:
				op = api.Op{Kind: api.OpPut, Path: place(), Content: inline(fmt.Sprint(step))}
			case 4:
				op = api.Op{Kind: api.OpMove, Path: p, To: some(append(folders, "m1", "m2", "m1/.claude"))}
			case 5:
				op = api.Op{Kind: api.OpMove, Path: place(), To: place()}
			case 6:
				op = api.Op{Kind: api.OpDelete, Path: some([]string{p, last, last})}
			case 7:
				if len(gone) > 0 {
					e := gone[random.IntN(len(gone))]
					op = api.Op{Kind: api.OpRestore, ID: e.ID, Base: e.Rev}
				}
			}
			if op.Path != "" && op.Kind != api.OpRestore {
				if e, err := d.Stat(t.Context(), op.Path); err == nil {
					op.Base = e.Rev
					if op.Kind == api.OpDelete && e.Kind == api.Folder {
						info, err := d.Info(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						op.Base = info.Seq
					}
				}
			}
			result, err := d.Commit(t.Context(), api.CommitRequest{Key: fmt.Sprint(step), Ops: []api.Op{op}})
			if op.Kind == api.OpPut {
				last = op.Path
			}
			if err == nil && op.Kind == api.OpDelete && len(result.Results) > 0 {
				gone = append(gone, result.Results[0].Entry)
			}
			switch random.IntN(12) {
			case 0: // killed after the mount kept its place, or stopped in good order
				if f.follow(); random.IntN(2) == 0 {
					f.w.close()
				}
				f.stop()
				f.start()
			case 1:
				f.list()
			case 2, 3, 4, 5:
				f.follow()
			}
		}
		f.follow()
		var want []string
		if err := eachEntry(t.Context(), d, api.ListOptions{Recursive: true}, func(all []api.Entry) error {
			for _, e := range all {
				if e.Kind == api.File && rules.Steers(e.Path) {
					want = append(want, e.Path)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(want)
		if got := f.knows(); !slices.Equal(got, want) {
			t.Fatalf("round %d: %v, want %v", round, got, want)
		}
		f.stop()
	}
}

func TestSteeringNote(t *testing.T) {
	mem := apitest.NewMem("x")
	open := func(user, name string, kind api.TokenKind) api.Drive {
		return mem.Open(apitest.Grant{Actor: api.Actor{User: user, Name: name, Label: name + "'s", Kind: kind}})
	}
	me := open("u1", "Ann", api.DeviceToken)
	owner := mem.Open(apitest.Grant{Actor: api.Actor{User: "u1", Kind: api.DeviceToken}, Owner: true})
	if _, err := owner.SetRules(t.Context(), api.Rules{Rules: []api.Rule{{ID: "steering-off"}}}); err != nil {
		t.Fatal(err)
	}
	f := &feed{t: t, drive: me, path: filepath.Join(t.TempDir(), "steering.json")}
	f.start()
	defer f.stop()
	save := func(d api.Drive, ops ...api.Op) {
		t.Helper()
		if _, err := d.Commit(t.Context(), api.CommitRequest{Key: fmt.Sprint(time.Now().UnixNano()), Ops: ops}); err != nil {
			t.Fatal(err)
		}
		f.follow()
	}
	put := func(path string) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Content: inline(path)}
	}
	says := func(want string) {
		t.Helper()
		f.knows()
		var b strings.Builder
		f.w.note().print(&b, "team/my draft")
		if b.String() != want {
			t.Errorf("says %q, want %q", b.String(), want)
		}
	}
	const hint = "To look at them first: bonito find --steering --drive 'team/my draft'\n"
	says("")
	save(open("u2", "Bo", api.DeviceToken), put("CLAUDE.md"))
	says("") // nobody knows yet whose mount it is
	f.w.kept.User = "u1"
	says("1 file there that agents or programs follow was written by others or by agents. It is CLAUDE.md, by Bo (Bo's).\n" + hint)
	save(me, put("mine/.envrc"), put("tools/hook.sh"), put("notes.md"))
	save(open("u1", "Ann", api.AgentToken), put("a/.vscode/tasks.json"))
	says("2 files there that agents or programs follow were written by others or by agents. The newest is a/.vscode/tasks.json, by Ann (Ann's).\n" + hint)
	tools, err := me.Stat(t.Context(), "tools")
	if err != nil {
		t.Fatal(err)
	}
	save(open("u2", "Bo", api.DeviceToken), api.Op{Kind: api.OpMove, Path: "tools", Base: tools.Rev, To: ".husky"})
	says("3 files there that agents or programs follow were written by others or by agents. The newest is .husky/hook.sh, by Bo (Bo's).\n" + hint)

	long := "\x1b[31m" + strings.Repeat("ä", 500)
	var b strings.Builder
	(&steeringNote{Files: 1, Newest: long, By: long}).print(&b, "Drive")
	if strings.Count(b.String(), "\n") != 2 || strings.Contains(b.String(), "\x1b") || len(b.String()) > 700 {
		t.Errorf("%q", b.String())
	}
}

func TestFindSteering(t *testing.T) {
	r := newRig(t)
	for _, p := range []string{"CLAUDE.md", "docs/plan.md", "docs/.vscode/tasks.json", "tasks.json", "notes/a.md"} {
		r.write(p, "x")
	}
	status, out, _ := r.cli("", "find", "--steering")
	if lines := strings.Split(strings.TrimSpace(out), "\n"); status != 0 || len(lines) != 2 || !strings.Contains(lines[0], "Ann (laptop)") ||
		!strings.HasSuffix(lines[0], "  CLAUDE.md") || !strings.HasSuffix(lines[1], "  docs/.vscode/tasks.json") {
		t.Errorf("%d %s", status, out)
	}
	if status, out, _ := r.cli("", "find", "--steering", "docs"); status != 0 || strings.Contains(out, "CLAUDE.md") || !strings.Contains(out, "tasks.json") {
		t.Errorf("%d %s", status, out)
	}
	r.expect(ExitFailed, "", "", "find", "--steering", "notes")
	if status, _, errOut := r.cli("", "find", "--steering", "*.md", "docs"); status != ExitUsage || !strings.Contains(errOut, "no pattern") {
		t.Errorf("%d %s", status, errOut)
	}
}

// Real mounts, with BONITO_TEST_MOUNT=1.
func TestMountTellsWhatOthersWroteForAgents(t *testing.T) {
	if os.Getenv("BONITO_TEST_MOUNT") == "" {
		t.Skip("BONITO_TEST_MOUNT is not set")
	}
	showFolders(t)
	t.Setenv("BONITO_NOBROWSE", "1")
	computerHere := func() computer {
		c := newComputer(t)
		c["HOME"] = filepath.Join(c["HOME"], "me")
		dir := filepath.Join(c["HOME"], "Bonito", "Drive")
		t.Cleanup(func() {
			c.run("unmount", "--all", "--force")
			if on, _ := mount.Mounted(dir); on {
				t.Errorf("%s was still mounted", dir)
				mount.Detach(context.Background(), dir, true)
			}
		})
		return c
	}
	const words = "that agents or programs follow"
	quiet := func(r result) {
		t.Helper()
		if strings.Contains(r.out+r.errOut, words) {
			t.Errorf("says %s", r.out)
		}
	}
	a := computerHere()
	quiet(a.ok(t, "up"))
	bonito(a, "mine", "put", "-", "CLAUDE.md")
	a.ok(t, "unmount", "Drive")
	quiet(a.ok(t, "mount", "Drive"))
	link := linkIn(t, a.ok(t, "invite", "--yes").out)
	b := computerHere()
	r := b.ok(t, "join", link)
	if !strings.Contains(r.out, "1 file there "+words) || !strings.Contains(r.out, "It is CLAUDE.md, by ") {
		t.Errorf("join: %s", r.out)
	}
	quiet(b.ok(t, "mount"))
	b.ok(t, "unmount", "--all")
	bonito(a, "{}", "put", "-", ".vscode/tasks.json")
	r = b.ok(t, "mount")
	if !strings.Contains(r.out, "2 files there "+words) || !strings.Contains(r.out, "The newest is .vscode/tasks.json, by ") || strings.Count(r.out, "\n") != 4 {
		t.Errorf("mount: %s", r.out)
	}
	_, command, _ := strings.Cut(strings.TrimSpace(r.out), "first: bonito ")
	if r := b.ok(t, strings.Fields(command)...); strings.Count(r.out, "\n") != 2 {
		t.Errorf("%s: %+v", command, r)
	}
}
