package cli

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Both jobs edit the same revision, with the same agent and message. The
// supervisor should be able to choose by session before seeing either diff.
func TestApproveWriterSessions(t *testing.T) {
	d := newDesk(t)
	d.at("team", "report.txt", "before\n")
	d.ok("rules", "add", "ask-first")
	info, err := d.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	writer, err := d.owner.CreateToken(t.Context(), api.TokenRequest{
		Label: "writer", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Write: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	original, err := d.drive.Stat(t.Context(), "report.txt")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	agent := map[string]string{"HOME": home, "USERPROFILE": home, "BONITO_HOME": home, "BONITO_URL": d.url, "BONITO_TOKEN": writer.Secret}
	submit := func(session, text string) string {
		t.Helper()
		agent["BONITO_SESSION"] = session
		r := bonito(agent, text, "put", "--base", fmt.Sprint(original.Rev), "--file-id", original.ID, "-m", "Update report", "-", original.Path)
		id := regexp.MustCompile(`hold_\w+`).FindString(r.errOut)
		if r.status != ExitHeld || id == "" {
			t.Fatalf("no pending change for %q: status %d", session, r.status)
		}
		return id
	}
	north := submit("job-north", "North\n")
	south := submit("job-south", "South\n")
	if north == south {
		t.Fatal("different edits shared an approval")
	}
	list := d.ok("approve").out
	for job, id := range map[string]string{"job-north": north, "job-south": south} {
		_, after, found := strings.Cut(list, "Session "+job)
		_, command, _ := strings.Cut(after, "bonito approve ")
		if !found || !strings.HasPrefix(command, id+"\n") {
			t.Fatalf("no matching approval for %s (%s) in:\n%s", job, id, list)
		}
	}
	terminal := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = terminal })
	preview := bonito(d.vars, "n\n", "approve", south)
	if preview.status != 0 || !strings.Contains(preview.errOut, "job-south") || strings.Contains(preview.errOut, "job-north") ||
		!strings.Contains(preview.errOut, "+South") || !strings.Contains(preview.out, "Still waiting") {
		t.Fatalf("preview: %+v", preview)
	}
	d.reads("team", "report.txt", "before\n")
	d.ok("approve", south, "--yes")
	if holds, err := d.drive.Holds(t.Context()); err != nil || len(holds) != 1 || holds[0].ID != north {
		t.Fatalf("wrong request left: %v, %v", holds, err)
	}
	d.ok("approve", north, "--refuse")
	if holds, err := d.drive.Holds(t.Context()); err != nil || len(holds) != 0 {
		t.Fatalf("still pending: %v, %v", holds, err)
	}
	d.reads("team", "report.txt", "South\n")
	saved, err := d.drive.Stat(t.Context(), original.Path)
	if err != nil || saved.ID != original.ID || saved.Actor.Session != "job-south" || saved.Rev <= original.Rev {
		t.Fatalf("saved %s at rev %d, session %q: %v", saved.ID, saved.Rev, saved.Actor.Session, err)
	}
	t.Logf("refused %s, approved %s, %s %s rev %d, session %s", north, south, saved.Path, saved.ID, saved.Rev, saved.Actor.Session)
}

func TestApproveSessionMetadata(t *testing.T) {
	render := func(first string, sessions ...string) string {
		t.Helper()
		shown := api.HeldDetail{Hold: api.Hold{Actor: api.Actor{Label: "writer", Session: first}, Reason: api.HeldDeletes}}
		for _, session := range sessions {
			shown.Commits = append(shown.Commits, api.HeldCommit{Actor: api.Actor{Session: session}})
		}
		var out strings.Builder
		if err := showHold(t.Context(), &out, nil, shown, "team", "bonito"); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := render("", ""); strings.Contains(strings.ToLower(got), "session") {
		t.Errorf("session on older server: %q", got)
	}
	if got := render("job-summary", ""); !strings.Contains(got, "Session job-summary") {
		t.Errorf("missing commit actor: %q", got)
	}
	if got := render("", "one\u200bjob"); !strings.Contains(got, "one<U+200B>job") || !strings.Contains(got, "first request") || !strings.Contains(got, "Identical requests") {
		t.Errorf("first commit: %q", got)
	}
	got := render("job-a", "job-a", "job-b", "job-a", "", "bon_example")
	if !strings.Contains(got, "One decision covers 5 commits") || strings.Count(got, "job-a") != 1 || !strings.Contains(got, "job-b") ||
		!strings.Contains(got, "Some commits have no session shown") || strings.Contains(got, "bon_example") {
		t.Errorf("shared decision: %q", got)
	}
	if got := render("", "one", "two", "three", "four", "five", "six"); !strings.Contains(got, "Showing 5 of 6 sessions") || strings.Contains(got, "six") {
		t.Errorf("many sessions: %q", got)
	}
}

type otherHoldDrive struct {
	api.Drive
}

func (otherHoldDrive) Held(context.Context, string) (api.HeldDetail, error) {
	return api.HeldDetail{
		Hold: api.Hold{ID: "hold_south"}, Mark: "south",
		Commits: []api.HeldCommit{{Actor: api.Actor{Session: "job-south"}}},
	}, nil
}

func TestApproveSessionMismatch(t *testing.T) {
	shown, err := heldFor(t.Context(), otherHoldDrive{}, "hold_north")
	if err == nil || shown.Mark != "" || len(shown.Commits) != 0 {
		t.Fatalf("another request's review reached the caller: %+v, %v", shown, err)
	}
}
