package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
	"github.com/bonito-labs/drive/internal/textedit"
)

const (
	appendCandidate = `Look for a put with the same entry.id, prev_rev and entry.actor.user.
Check entry.actor.session and message if available. Set rev to its entry.rev.`
	appendBatch    = "In a fresh local directory, save your exact rows as batch with the final newline."
	appendEvidence = "Even one match cannot prove it was your request. Leave the append unconfirmed."
)

func init() {
	registerFiles("append", "Add lines to a shared text file", `Usage: bonito append PATH [--file-id ID] [-m MESSAGE]

PowerShell and sh
  echo 'worker-1,done' | bonito append results.csv
cmd.exe
  echo worker-1,done| bonito append results.csv

Send independent rows on stdin. Each batch stays together, in commit order.
The file must already exist and be empty or end with a newline. A final
newline is added to your input if needed. Send up to 64 KiB including it.
The file can grow to 32 MiB. Use edit for changes that depend on earlier rows.

If you lose the reply, do not resend. Your rows may still arrive.
On the same drive, set id and prev to the error's file ID and prev_rev (sh).
  bonito history --file-id "$id" --json -n 100
`+appendCandidate+`
  bonito diff --file-id "$id" "$prev" "$rev"

`+appendBatch+`
If you know your user ID and session, set writer and session. This needs
whole-drive access and works even above 4 MiB. Exit 0 means you have a report.
  bonito check-append --file-id "$id" --after "$prev" --user "$writer" --session "$session" < batch
Above 4 MiB, diff omits the text. Check both IDs and revisions before comparing.
  bonito get --file-id "$id" --json --rev "$prev" before
  bonito get --file-id "$id" --json --rev "$rev" after
  cat before batch | cmp - after
`+appendEvidence+`

  --file-id ID  append only if PATH still names the file you read. Use the
                id from bonito cat --json or bonito get --json. Other writers
                can still add rows to that file.
  -m MESSAGE    say why
`, func(flags *flag.FlagSet) fileRun {
		message := flags.String("m", "", "")
		var fileID editFileID
		flags.Func("file-id", "", fileID.set)
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) != 1 || strings.HasSuffix(args[0], "/") {
				return Usagef("give one file to append to.")
			}
			if err := c.paths(ctx, &args[0]); err != nil {
				return err
			}
			p, err := drivePath(args[0])
			if err != nil {
				return err
			}
			lines, err := io.ReadAll(io.LimitReader(c.env.Stdin, api.MaxInline+1))
			if err != nil {
				return err
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			var file api.Entry
			if fileID == "" {
				file, err = lookupFile(ctx, d, p)
			} else {
				file, err = d.Stat(ctx, p)
				if api.CodeOf(err) == api.CodeNotFound || err == nil && (file.ID != string(fileID) || file.Kind != api.File) {
					return appendTargetGone(ctx, d, p, string(fileID))
				}
			}
			if err != nil {
				return err
			}
			req := api.CommitRequest{Message: *message, Session: session(c.env), Reads: c.sources(ctx, d)}
			done, err := textedit.Append(ctx, d, file, lines, req, editPatience)
			if err != nil {
				var unc *textedit.UnconfirmedError
				if errors.As(err, &unc) {
					// Returned errors lose line breaks. Keep each command on its own line.
					fmt.Fprintf(c.env.Stderr, "bonito append: %s\n", appendRecovery(unc, c.drive))
					return Exit(exitStatus(err), nil)
				}
				if fileID != "" && api.CodeOf(err) == api.CodeNotFound {
					return appendTargetGone(ctx, d, p, string(fileID))
				}
				return err
			}
			return c.report(done)
		}
	})
}

func appendTargetGone(ctx context.Context, d api.Drive, path, id string) error {
	next := lookupMovedFileHint(ctx, d, path, id)
	if next == "" {
		next = "Check history and read the file you mean."
	}
	return api.Errorf(api.CodeStale, "The file you read is no longer at %s. Nothing was appended. %s", oneLine(path), next)
}

func appendRecovery(unc *textedit.UnconfirmedError, drive string) string {
	var b strings.Builder
	b.WriteString(oneLine(unc.Error()))
	size := unc.BaseSize + int64(unc.AddedBytes)
	fmt.Fprintf(&b, "\n%s, file ID %s, prev_rev %d (%d -> %d bytes, +%d)",
		oneLine(unc.Path), oneLine(unc.FileID), unc.BaseRev, unc.BaseSize, size, unc.AddedBytes)
	if unc.Session != "" {
		fmt.Fprintf(&b, ", session %q", oneLine(unc.Session))
	}
	if unc.Message != "" {
		fmt.Fprintf(&b, ", message %q", oneLine(unc.Message))
	}
	target := " --file-id " + quote(unc.FileID)
	if drive != "" {
		target += " --drive " + quote(drive)
	}
	fmt.Fprintf(&b, "\nFollow this ID on the same drive, even after a move (sh).\n  bonito history%s --json -n 100\n", target)
	b.WriteString(appendCandidate + "\n")
	if size <= merge.MaxSize {
		fmt.Fprintf(&b, "  bonito diff%s %d \"$rev\"\n", target, unc.BaseRev)
	}
	hasSession := unc.Session != "" && clean(unc.Session) == unc.Session
	if hasSession || size > merge.MaxSize {
		b.WriteString(appendBatch + "\n")
	}
	if hasSession {
		b.WriteString("With whole-drive access, set writer to your user ID and check for matches.\n")
		fmt.Fprintf(&b, "  bonito check-append%s --after %d --user \"$writer\" --session %s < batch\n", target, unc.BaseRev, quote(unc.Session))
	}
	if size > merge.MaxSize {
		b.WriteString("For this file (> 4 MiB), check both IDs and revisions before comparing.\n")
		fmt.Fprintf(&b, "  bonito get%s --json --rev %d before\n  bonito get%s --json --rev \"$rev\" after\n", target, unc.BaseRev, target)
		b.WriteString("  cat before batch | cmp - after\n")
	}
	b.WriteString(appendEvidence)
	return b.String()
}
