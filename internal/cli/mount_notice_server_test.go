package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

type mountNoticeAccount struct {
	*fakeAccount
	drive *mountNoticeDrive
}

func (a *mountNoticeAccount) Open(_ context.Context, id string) (api.Drive, error) {
	return a.drive, a.call("open %s", id)
}

func TestMountNoticeServer(t *testing.T) {
	for _, view := range []string{"whole", "folder"} {
		t.Run(view, func(t *testing.T) {
			vars := map[string]string{"BONITO_HOME": t.TempDir(), "HOME": t.TempDir()}
			var out strings.Builder
			env := Env{Stdout: &out, Getenv: func(k string) string { return vars[k] }}
			if err := config.Update(env.Getenv, func(c *config.Config) error {
				c.Set(config.Server{Name: "home", URL: "https://home.invalid"})
				c.Set(config.Server{Name: "work", URL: "https://work.invalid"})
				c.Default = "home/Drive"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			newServer := func(id, sibling string) *mountNoticeAccount {
				a := &fakeAccount{drives: []api.DriveInfo{{ID: id, Name: "Drive"}}}
				news := api.SteeringNews{Seq: 4, Changes: []api.SteeringChange{
					{Entry: api.Entry{Path: sibling, Rev: 4}},
					{Entry: api.Entry{Path: "docs/CLAUDE.md", Rev: 3}},
				}}
				return &mountNoticeAccount{a, &mountNoticeDrive{news: news}}
			}
			home, work := newServer("d1", "garden/AGENTS.md"), newServer("d2", "tools/AGENTS.md")
			old := dial
			t.Cleanup(func() { dial = old })
			dial = func(s config.Server, _ string) api.Account {
				return map[string]*mountNoticeAccount{"home": home, "work": work}[s.Name]
			}
			r, err := planMountAs(t.Context(), env, "", "work/Drive", "")
			if err != nil || r.Server != "work" || r.DriveID != "d2" {
				t.Fatalf("plan: %s/%s, %v", r.Server, r.DriveID, err)
			}
			n := &steeringNote{Files: 2, Newest: "tools/AGENTS.md", By: "Ann", Seq: 4}
			if view == "folder" {
				r.As, r.Prefix, r.Scope = "helper", "docs", "docs"
				n.Files, n.Newest = 1, "docs/CLAUDE.md"
			}
			live := mountState{As: r.As, Server: r.Server, Drive: r.Drive, Folder: r.Folder, Steering: n}
			if err := r.printMounted(env, live, false, false); err != nil {
				t.Fatal(err)
			}
			if len(home.calls) != 0 || len(home.drive.news.Changes) != 2 || len(home.drive.starts) != 0 {
				t.Fatalf("the default drive was touched: %v, seen %v, starts %v", home.calls, home.drive.seen, home.drive.starts)
			}
			if !slices.Equal(work.calls, []string{"open d2"}) || !strings.Contains(out.String(), "--drive work/Drive") {
				t.Fatalf("work drive: %v, %q", work.calls, out.String())
			}
			if view == "folder" {
				if !slices.Equal(work.drive.starts, []int64{4}) || len(work.drive.news.Changes) != 2 || strings.Contains(out.String(), "tools/") {
					t.Fatalf("folder: %+v, %q", work.drive, out.String())
				}
			} else if !slices.Equal(work.drive.seen, []int64{4}) || len(work.drive.news.Changes) != 0 {
				t.Fatalf("whole drive: %+v", work.drive)
			}
		})
	}
}
