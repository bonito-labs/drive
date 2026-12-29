package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// The server remembers one place per person for the whole drive.
type mountNoticeDrive struct {
	api.Drive
	news      api.SteeringNews
	seen      []int64
	starts    []int64
	newMember bool
}

func (d *mountNoticeDrive) StartSteering(ctx context.Context, seq int64) error {
	d.starts = append(d.starts, seq)
	if d.newMember {
		return d.SawSteering(ctx, seq)
	}
	return nil
}

func (d *mountNoticeDrive) SteeringNews(ctx context.Context) (api.SteeringNews, error) {
	if d.newMember {
		d.SawSteering(ctx, d.news.Seq)
	}
	return d.news, nil
}

func (d *mountNoticeDrive) SawSteering(_ context.Context, seq int64) error {
	d.newMember = false
	d.seen = append(d.seen, seq)
	d.news.Changes = slices.DeleteFunc(d.news.Changes, func(c api.SteeringChange) bool { return c.Entry.Rev <= seq })
	return nil
}

func showMountNotice(t *testing.T, r *rig, folder string) string {
	t.Helper()
	agent := api.Actor{User: "u2", Name: "Bo", Kind: api.AgentToken}
	d := r.mem.Open(apitest.Grant{Actor: agent, Prefix: folder})
	info, err := d.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f := &feed{t: t, drive: d, path: steeringPath(t.TempDir())}
	f.start()
	defer f.stop()
	f.w.kept.User = agent.User
	f.list()
	f.knows()
	plan := mountRecord{As: "helper", Scope: folder, Prefix: info.Prefix}
	live := mountState{As: plan.As, Drive: info.Name, Folder: "work", Steering: f.w.note()}
	var out strings.Builder
	env := Env{Stdout: &out, Getenv: func(string) string { return "" }}
	if err := plan.printMounted(env, live, false, false); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestMountSteeringNews(t *testing.T) {
	r := newRig(t)
	person := &mountNoticeDrive{Drive: r.drive}
	r.drive = person

	r.write("docs/notes.md", "ordinary")
	if out := showMountNotice(t, r, "docs"); strings.Contains(out, "--steering") || len(person.seen) != 0 || len(person.starts) != 0 {
		t.Fatalf("no notices: %q, seen %v, starts %v", out, person.seen, person.starts)
	}
	inside := r.write("docs/CLAUDE.md", "one")
	outside := r.write("tools/AGENTS.md", "two")
	person.news = api.SteeringNews{Seq: outside.Rev, Changes: []api.SteeringChange{{Entry: outside}, {Entry: inside}}}
	if out := showMountNotice(t, r, "docs"); !strings.Contains(out, "It is docs/CLAUDE.md") || strings.Contains(out, "tools/") {
		t.Fatalf("folder notice: %q", out)
	}
	news := steeringNews(t.Context(), person)
	if news == nil || len(news.Changes) != 2 || len(person.seen) != 0 || !slices.Equal(person.starts, []int64{outside.Rev}) ||
		news.Changes[0].Entry.Path != outside.Path || news.Changes[1].Entry.Path != inside.Path {
		t.Fatalf("after one folder, both notices should still be waiting: %+v, seen %v, starts %v", news, person.seen, person.starts)
	}
	code, out, errOut := r.cli("", "find", "--steering")
	if code != 0 || errOut != "" || strings.Count(out, inside.Path) != 1 || strings.Count(out, outside.Path) != 1 {
		t.Fatalf("whole drive: %d %q %q", code, out, errOut)
	}
	if steeringNews(t.Context(), person) != nil || !slices.Equal(person.seen, []int64{outside.Rev}) {
		t.Fatalf("after looking at both: %+v, seen %v", person.news, person.seen)
	}
	latest := r.write("docs/.envrc", "three")
	person.news = api.SteeringNews{Seq: latest.Rev, Changes: []api.SteeringChange{{Entry: latest}}}
	if out := showMountNotice(t, r, ""); !strings.Contains(out, "The newest is docs/.envrc") ||
		steeringNews(t.Context(), person) != nil || !slices.Equal(person.seen, []int64{outside.Rev, latest.Rev}) {
		t.Fatalf("whole drive as agent: %q, seen %v", out, person.seen)
	}
}

func TestMountSteeringFirstView(t *testing.T) {
	r := newRig(t)
	person := &mountNoticeDrive{Drive: r.drive, newMember: true}
	r.drive = person
	first := r.write("docs/CLAUDE.md", "one")
	person.news = api.SteeringNews{Seq: first.Rev, Changes: []api.SteeringChange{{Entry: first}}}
	if out := showMountNotice(t, r, "docs"); !strings.Contains(out, first.Path) {
		t.Fatalf("first folder summary: %q", out)
	}
	next := r.write("tools/AGENTS.md", "two")
	person.news.Seq = next.Rev
	person.news.Changes = append([]api.SteeringChange{{Entry: next}}, person.news.Changes...)
	news := steeringNews(t.Context(), person)
	if news == nil || len(news.Changes) != 1 || news.Changes[0].Entry.Path != next.Path {
		t.Fatalf("after first folder view, expected only %s, got %+v", next.Path, news)
	}
}
