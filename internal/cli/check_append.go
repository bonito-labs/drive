package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func init() {
	registerFiles("check-append", "Look for matching rows after a lost append reply", `Usage: bonito check-append --file-id ID --after REV --user USER --session SESSION

  bonito check-append --file-id "$id" --after 1 --user alice --session alpha < batch

On the same drive, give the original file ID and the revision before the
append (prev_rev). Use the writer's entry.actor.user and entry.actor.session
as shown by bonito history --file-id ID --json. Supply the exact batch on
stdin, up to 64 KiB including the final newline. A missing newline is added.

The check follows moves and looks for commits where the only change was
adding those rows by that user and session. It needs whole-drive access
and reads up to five history pages and 64 candidate changes. Exit 0 means
you have a report. Incomplete history can hide matches.

Do not resend. Rows may still arrive. Even one match cannot prove which
request wrote the rows or whether they remain.

`, func(flags *flag.FlagSet) fileRun {
		id := readIDFlag(flags)
		after := flags.Int64("after", 0, "")
		user := flags.String("user", "", "")
		session := flags.String("session", "", "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) != 0 || *id == "" || *after <= 0 || *user == "" || *session == "" {
				return Usagef("give --file-id ID, --after REV, --user USER and --session SESSION. Send the batch on stdin.")
			}
			lines, err := io.ReadAll(io.LimitReader(c.env.Stdin, api.MaxInline+1))
			if err != nil {
				return err
			}
			d, err := c.openRead(ctx, *id)
			if err != nil {
				return fmt.Errorf("Append unconfirmed. Do not resend. %w", err)
			}
			found, err := history.CheckAppend(ctx, d, string(*id), *after, *user, *session, lines)
			if err != nil {
				return fmt.Errorf("Append unconfirmed. Do not resend. %w", err)
			}
			return c.reportAppend(string(*id), *after, *user, *session, found)
		}
	})
}

func (c *fileCall) reportAppend(id string, after int64, user, session string, found history.AppendEvidence) error {
	const warning = "Do not resend. Your rows may still arrive. Check pending approvals. Even one match cannot prove which request wrote the rows or whether they remain."
	var summary string
	switch len(found.Matches) {
	case 0:
		summary = "No match found."
	case 1:
		summary = fmt.Sprintf("Match at revision %d.", found.Matches[0])
	default:
		var revs []string
		for _, rev := range found.Matches {
			revs = append(revs, strconv.FormatInt(rev, 10))
		}
		summary = "Multiple matches at revisions " + strings.Join(revs, ", ") + "."
	}
	if !found.Complete {
		summary += " History is incomplete. Matches may be missing."
	}
	if c.json {
		return c.printJSON(struct {
			history.AppendEvidence
			FileID  string `json:"file_id"`
			After   int64  `json:"after"`
			User    string `json:"user"`
			Session string `json:"session"`
			Summary string `json:"summary"`
			Warning string `json:"warning"`
		}{found, id, after, user, session, summary, warning})
	}
	_, err := fmt.Fprintf(c.env.Stdout, "File %s after revision %d through drive revision %d, user %s, session %q\n%s\n%s\n",
		oneLine(id), after, found.Through, oneLine(user), session, summary, warning)
	return err
}
