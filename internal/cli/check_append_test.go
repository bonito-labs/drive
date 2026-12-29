package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestCheckAppendLoopback(t *testing.T) {
	d := newDesk(t)
	ctx := t.Context()
	info, err := d.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	alice, err := d.store.AddUser(ctx, api.User{ID: "alice", Name: "Alice"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.owner.SetMember(ctx, info.ID, alice.ID, api.Editor); err != nil {
		t.Fatal(err)
	}
	token, err := d.store.Issue(ctx, alice.ID, api.TokenRequest{Kind: api.DeviceToken, Label: "writer"})
	if err != nil {
		t.Fatal(err)
	}
	d.vars["BONITO_SESSION"] = "alpha"
	writer := maps.Clone(d.vars)
	writer["BONITO_URL"], writer["BONITO_TOKEN"] = d.url, token.Secret

	const path, header, row = "results.csv", "worker,status\n", "worker-1,done"
	add := func(vars map[string]string) {
		t.Helper()
		if r := bonito(vars, row, "append", path); r.status != 0 {
			t.Fatalf("append: %+v", r)
		}
	}
	seed := func(text string) api.Entry {
		t.Helper()
		d.at("team", path, text)
		e, err := d.drive.Stat(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	check := func(e api.Entry, through int64, complete bool, matches ...int64) {
		t.Helper()
		args := []string{"check-append", "--drive", "team", "--file-id", e.ID, "--after", fmt.Sprint(e.Rev),
			"--user", "alice", "--session", "alpha"}
		r := bonito(d.vars, row+"\n", append(args, "--json")...)
		var got struct {
			Matches  []int64
			Through  int64
			Complete bool
			Summary  string
			Warning  string
		}
		if r.status != 0 || r.errOut != "" || json.Unmarshal([]byte(r.out), &got) != nil ||
			got.Matches == nil || !slices.Equal(got.Matches, matches) || got.Through != through ||
			got.Complete != complete || !strings.Contains(got.Warning, "Do not resend") ||
			!strings.Contains(got.Warning, "may still arrive") || !strings.Contains(got.Warning, "which request") {
			t.Fatalf("want matches %v through %d complete %v, got %+v", matches, through, complete, r)
		}
		r = bonito(d.vars, row, args...)
		if r.status != 0 || r.errOut != "" || !strings.Contains(r.out, got.Warning) ||
			got.Summary == "" || !strings.Contains(r.out, got.Summary) ||
			!strings.Contains(r.out, fmt.Sprintf("through drive revision %d", through)) ||
			strings.Contains(r.out, "incomplete") == complete ||
			(len(matches) == 0 && !strings.Contains(r.out, "No match")) ||
			(len(matches) == 1 && !strings.Contains(r.out, fmt.Sprintf("Match at revision %d.", matches[0]))) ||
			(len(matches) > 1 && !strings.Contains(r.out, "Multiple matches at revisions 3, 4")) {
			t.Fatalf("text: %+v", r)
		}
		t.Logf("through %d, complete %v, matches %v", through, complete, got.Matches)
	}

	original := seed(header)
	check(original, 1, true) // nothing yet
	add(d.vars)              // identical text and session, different user
	check(original, 2, true)
	add(writer)
	check(original, 3, true, 3)
	add(writer)
	d.ok("mv", path, "saved.csv")
	seed(header)
	add(writer)                       // same writer and rows at the old name
	d.at("team", "saved.csv", header) // later edit removes the original rows
	check(original, 8, true, 3, 4)
	check(api.Entry{ID: original.ID, Rev: 6}, 8, false) // wrong starting revision

	big := seed(strings.Repeat("x", api.BlockSize+63) + "\n")
	add(writer)
	check(big, 10, true, 10)
	// Same tail and size increase, but a byte changed in an earlier block.
	changed := "y" + strings.Repeat("x", api.BlockSize+62) + "\n" + row + "\n" + row + "\n"
	if r := bonito(writer, changed, "put", "--replace", "-", path); r.status != 0 {
		t.Fatalf("replace: %+v", r)
	}
	check(big, 11, true, 10)
}

func TestCheckAppendUsage(t *testing.T) {
	r := newRig(t)
	status, out, errOut := r.cli("", "check-append", "--help")
	if status != 0 || errOut != "" || !strings.Contains(out, "bonito check-append --file-id") ||
		!strings.Contains(out, "entry.actor.user") || !strings.Contains(out, "Do not resend") {
		t.Fatalf("help: %d %q %q", status, out, errOut)
	}
	r.expect(ExitUsage, "", "--session", "check-append", "--file-id", "id", "--after", "1", "--user", "alice")
	r.expect(ExitUsage, "", "--file-id", "check-append", "results.csv", "--after", "1", "--user", "alice", "--session", "alpha")
}

func TestCheckAppendFileID(t *testing.T) {
	r := newRig(t)
	id := r.write("log", "one\n").ID
	other := r.write("other", "one\n").ID
	args := []string{"check-append", "--after", "1", "--user", "u2", "--session", "s-1", "--json", "--file-id"}
	for _, flags := range [][]string{{"  "}, {id, "--file-id", other}} {
		status, out, msg := r.cli("row", append(args, flags...)...)
		if status != ExitUsage || out != "" || !strings.Contains(msg, "nonempty id") {
			t.Errorf("invalid ID %q: %d %q %q", flags, status, out, msg)
		}
	}

	r.drive = latestFileReply{r.drive, other}
	status, out, msg := r.cli("row", append(args, id)...)
	if status != ExitFailed || out != "" || !strings.Contains(msg, "different file") || !strings.Contains(msg, "Do not resend") {
		t.Fatalf("mismatched history: %d %q %q", status, out, msg)
	}
}
