package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestAppend(t *testing.T) {
	r := newRig(t)
	r.write("log.csv", "writer,n\n")
	status, out, errOut := r.cli("A,1\nA,2\n", "append", "log.csv", "-m", "two rows")
	if status != 0 || out != "log.csv rev 2\n" || errOut != "" {
		t.Fatalf("append: %d, %q, %q", status, out, errOut)
	}
	commit, err := r.drive.CommitAt(t.Context(), 2)
	if err != nil || commit.Actor.Session != "s-1" || commit.Message != "two rows" {
		t.Fatalf("history: %+v %v", commit, err)
	}
	status, out, errOut = r.cli("B,1", "append", "--json", "log.csv")
	if status != 0 || !strings.Contains(out, `"outcome":"applied"`) || errOut != "" {
		t.Fatalf("append: %d, %q, %q", status, out, errOut)
	}
	if got := r.read("log.csv"); got != "writer,n\nA,1\nA,2\nB,1\n" {
		t.Fatalf("rows: %q", got)
	}
	r.readOnly()
	if status, _, _ := r.cli("C,1", "append", "log.csv"); status != ExitDenied {
		t.Fatalf("read only: exit %d", status)
	}
}

type lostAppendReply struct {
	api.Drive
	calls int
	key   string
}

func (d *lostAppendReply) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.calls++
	if d.calls == 1 {
		d.key = req.Key
	} else if req.Key != d.key {
		return api.CommitResult{}, api.Errorf(api.CodeInvalid, "retried with a different key")
	}
	result, err := d.Drive.Commit(ctx, req)
	if err == nil && d.calls == 1 {
		return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "reply lost")
	}
	return result, err
}

func TestAppendLostReply(t *testing.T) {
	r := newRig(t)
	r.write("log", "")
	d := &lostAppendReply{Drive: r.drive}
	r.drive = d
	status, _, errOut := r.cli("done", "append", "log")
	if status != 0 || d.calls != 2 || r.read("log") != "done\n" {
		t.Fatalf("lost reply: exit %d after %d requests, %s", status, d.calls, errOut)
	}
}

func TestAppendUnconfirmed(t *testing.T) {
	r := newRig(t)
	seed := r.write("log", "")
	d := &offlineAfterSave{Drive: r.drive}
	r.drive = d
	got := bonito(map[string]string{"BONITO_SESSION": "qa's $work"}, "done", "append", "--json", "--drive", "team logs", "log")
	if rows := r.read("log"); got.status != ExitFailed || got.out != "" || d.retries != 1 || rows != "done\n" {
		t.Fatalf("unconfirmed append: exit %d, stdout %q, retries %d, rows %q", got.status, got.out, d.retries, rows)
	}
	for _, want := range []string{
		"Do not resend", "history", "may still arrive",
		seed.ID, "prev_rev 1", "entry.actor.user", "entry.actor.session", "entry.rev",
		"\n  bonito history --file-id " + seed.ID + " --drive 'team logs' --json -n 100\n",
		"\n  bonito diff --file-id " + seed.ID + " --drive 'team logs' 1 \"$rev\"\n",
		"\n  bonito check-append --file-id " + seed.ID + " --drive 'team logs' --after 1 --user \"$writer\" --session 'qa'\\''s $work' < batch\n",
		"cannot prove", "unconfirmed",
	} {
		if !strings.Contains(got.errOut, want) {
			t.Fatalf("missing %q in %q", want, got.errOut)
		}
	}
}

func TestAppendUnconfirmedLargeFile(t *testing.T) {
	r := newRig(t)
	big := strings.Repeat("x", (4<<20)+63) + "\n"
	seed := r.write("big.csv", big)
	d := &offlineAfterSave{Drive: r.drive}
	r.drive = d
	status, out, errOut := r.cli("row,1", "append", "-m", "batch-big", "big.csv")
	if status != ExitFailed || out != "" || d.retries != 1 {
		t.Fatalf("unconfirmed large append: exit %d, stdout %q, retries %d, err %q", status, out, d.retries, errOut)
	}
	for _, want := range []string{
		"Do not resend",
		seed.ID,
		"prev_rev 1",
		"4194368 -> 4194374 bytes, +6",
		`session "s-1"`,
		`message "batch-big"`,
		"\n  bonito history --file-id " + seed.ID + " --json -n 100\n",
		"\n  bonito check-append --file-id " + seed.ID + " --after 1 --user \"$writer\" --session s-1 < batch\n",
		"> 4 MiB",
		"\n  bonito get --file-id " + seed.ID + " --json --rev 1 before\n",
		"\n  bonito get --file-id " + seed.ID + " --json --rev \"$rev\" after\n",
		"\n  cat before batch | cmp - after\n", "final newline", "cannot prove", "unconfirmed",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("missing %q in %q", want, errOut)
		}
	}
}

func TestAppendRecoveryWithoutSession(t *testing.T) {
	r := newRig(t)
	e := r.write("log", "seed\n")
	r.drive = &offlineAfterSave{Drive: r.drive}
	got := bonito(nil, "row", "append", "log", "-m", "one\nline")
	if got.status != ExitFailed || got.out != "" || !strings.Contains(got.errOut, "Do not resend") ||
		!strings.Contains(got.errOut, "bonito diff --file-id "+e.ID+` 1 "$rev"`) ||
		strings.Contains(got.errOut, "bonito check-append") || strings.Contains(got.errOut, "one\nline") ||
		!strings.Contains(got.errOut, "unconfirmed") {
		t.Fatalf("without a session: %+v", got)
	}
}

func TestAppendRecoveryHelp(t *testing.T) {
	r := newRig(t)
	status, out, errOut := r.cli("", "append", "--help")
	if status != 0 || errOut != "" {
		t.Fatalf("append --help: %d %q %q", status, out, errOut)
	}
	for _, want := range []string{
		"do not resend",
		`bonito history --file-id "$id" --json -n 100`,
		"entry.id", "entry.actor.user", "entry.actor.session", "entry.rev",
		"prev_rev",
		`bonito check-append --file-id "$id" --after "$prev" --user "$writer" --session "$session" < batch`,
		"whole-drive access",
		`bonito diff --file-id "$id" "$prev" "$rev"`,
		`bonito get --file-id "$id" --json --rev "$prev" before`,
		`bonito get --file-id "$id" --json --rev "$rev" after`,
		"cmp",
		"cannot prove",
		"unconfirmed",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in append --help:\n%s", want, out)
		}
	}
}

func TestAppendBoundaries(t *testing.T) {
	r := newRig(t)
	r.write("log", "")
	for _, input := range []string{"", "\xff\n", "zero\x00\n", strings.Repeat("x", api.MaxInline)} {
		if status, _, _ := r.cli(input, "append", "log"); status == 0 || r.read("log") != "" {
			t.Fatalf("accepted invalid batch of %d bytes", len(input))
		}
	}
	for _, prior := range []string{"partial", "binary\x00\n"} {
		r.write("log", prior)
		if status, _, _ := r.cli("row", "append", "log"); status == 0 || r.read("log") != prior {
			t.Fatalf("appended to %q", prior)
		}
	}
	large := strings.Repeat("x", api.MaxInline-1) + "\n"
	r.write("log", large)
	if status, _, msg := r.cli(large, "append", "log"); status != 0 || r.read("log") != large+large {
		t.Fatalf("block upload: exit %d, %s", status, msg)
	}
}
