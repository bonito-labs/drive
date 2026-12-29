package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type legacyMountNews struct {
	*mountNoticeDrive
	reads   int
	readErr error
}

func (d *legacyMountNews) StartSteering(_ context.Context, seq int64) error {
	d.starts = append(d.starts, seq)
	return api.Errorf(api.CodeNotFound, "This server has no such address.")
}

func (d *legacyMountNews) SteeringNews(ctx context.Context) (api.SteeringNews, error) {
	d.reads++
	if d.readErr != nil {
		return api.SteeringNews{}, d.readErr
	}
	return d.mountNoticeDrive.SteeringNews(ctx)
}

func TestMountNoticeLegacy(t *testing.T) {
	for _, state := range []string{"first", "pending", "newer", "missing"} {
		t.Run(state, func(t *testing.T) {
			r := newRig(t)
			d := &legacyMountNews{mountNoticeDrive: &mountNoticeDrive{Drive: r.drive, newMember: state != "pending"}}
			r.drive = d
			inside := r.write("docs/CLAUDE.md", "one")
			d.news = api.SteeringNews{Seq: inside.Rev, Changes: []api.SteeringChange{{Entry: inside}}}
			more := func() {
				outside := r.write("tools/AGENTS.md", "two")
				d.news.Seq = outside.Rev
				d.news.Changes = append([]api.SteeringChange{{Entry: outside}}, d.news.Changes...)
			}
			if state == "newer" || state == "pending" {
				more()
			}
			if state == "missing" {
				d.readErr = api.Errorf(api.CodeNotFound, "No notices on this server.")
			}
			var out, warn strings.Builder
			env := Env{Stdout: &out, Stderr: &warn, Getenv: func(string) string { return "" }}
			plan := mountRecord{As: "helper", Prefix: "docs", Scope: "docs"}
			live := mountState{As: plan.As, Drive: "x", Folder: "work", Steering: &steeringNote{Files: 1, Newest: inside.Path, Seq: inside.Rev, By: "Ann"}}
			if err := plan.printMounted(env, live, false, false); err != nil {
				t.Fatal(err)
			}
			if d.reads != 1 || !slices.Equal(d.starts, []int64{inside.Rev}) {
				t.Fatalf("missing route: %v starts, %d status reads", d.starts, d.reads)
			}
			if strings.Contains(out.String(), "tools/") || !strings.Contains(out.String(), "bonito find --steering --drive x") {
				t.Fatalf("folder notice: %q", out.String())
			}
			const advice = " Review the mounted folder. If you can open the full drive, use bonito find --steering --drive x\n"
			switch state {
			case "first":
				more()
				if got := steeringNews(t.Context(), d.mountNoticeDrive); got == nil || len(got.Changes) != 1 || got.Changes[0].Entry.Path != "tools/AGENTS.md" || warn.Len() != 0 {
					t.Fatalf("next visit: %+v, %q", got, warn.String())
				}
			case "pending":
				if len(d.seen) != 0 || len(d.news.Changes) != 2 || warn.Len() != 0 {
					t.Fatalf("existing notices: %+v, %q", d, warn.String())
				}
			case "newer":
				if warn.String() != "The drive changed after this list. If tracking just started, status may miss those changes."+advice {
					t.Fatalf("later first read: %q", warn.String())
				}
			case "missing":
				if len(d.seen) != 0 || warn.String() != "Bonito could not check change notices."+advice {
					t.Fatalf("no tracking: %+v, %q", d, warn.String())
				}
			}
		})
	}
}
