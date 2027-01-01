package cli

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func init() {
	registerFiles("diff", "Show what changed in a file or a commit", `Usage: bonito diff PATH [FROM [TO]]
       bonito diff --file-id ID [FROM [TO]]
       bonito diff --commit COMMIT

  bonito diff docs/plan.md
  bonito diff docs/plan.md 12
  bonito diff --file-id ID
  bonito diff --file-id ID 12 15 --json
  bonito diff --commit 152

FROM and TO are version numbers from bonito history PATH. With neither, diff
shows the last edit. With FROM alone, it compares with the current version.

Use the id from bonito cat --json or bonito get --json on the same drive.
Find entry.rev with bonito history --file-id ID --json.
For a deleted file, compare two versions from before deletion.

  --file-id ID  follow one file across moves, even if another took its name
  --commit N    show everything a commit changed
`, func(flags *flag.FlagSet) fileRun {
		fileID := readIDFlag(flags)
		commit := flags.Int64("commit", 0, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if c.given("commit") {
				if *fileID != "" {
					return Usagef("use --commit without --file-id.")
				}
				if *commit < 1 || len(args) > 0 {
					return Usagef("give one commit number, without a path.")
				}
				d, err := c.open(ctx)
				if err != nil {
					return err
				}
				all, err := history.DiffCommit(ctx, d, *commit)
				if err != nil {
					return err
				}
				return c.showDiffs(all)
			}
			var path string
			var err error
			if *fileID == "" {
				if len(args) < 1 || len(args) > 3 {
					return Usagef("give a path, and up to two versions of it.")
				}
				if path, err = c.readPath(ctx, args[0]); err != nil {
					return err
				}
				args = args[1:]
			} else if len(args) > 2 {
				return Usagef("with --file-id, give up to two version numbers without a path.")
			}
			var revs [2]int64
			for i, arg := range args {
				if revs[i], err = strconv.ParseInt(arg, 10, 64); err != nil || revs[i] < 1 {
					if *fileID != "" {
						return Usagef("with --file-id, give positive version numbers without a path. Got %q.", oneLine(arg))
					}
					return Usagef("%q is not a version number. bonito history PATH shows them.", oneLine(arg))
				}
			}
			d, err := c.openRead(ctx, *fileID)
			if err != nil {
				return err
			}
			id, err := lookupReadID(ctx, d, path, *fileID)
			if err != nil {
				return err
			}
			var f history.FileDiff
			if revs[0] == 0 {
				f, err = history.DiffLast(ctx, d, id)
			} else {
				f, err = history.Diff(ctx, d, id, revs[0], revs[1])
			}
			if err != nil {
				return about(readLabel(path, id), err)
			}
			if revs[1] != 0 && !c.json && len(f.Hunks) == 0 {
				f.Summary = fmt.Sprintf("rev %d -> rev %d  %s", f.From.Rev, f.To.Rev, f.Summary)
			}
			return c.showDiffs([]history.FileDiff{f})
		}
	})
}

func (c *fileCall) showDiffs(all []history.FileDiff) error {
	out := c.buffered()
	encoder := jsonLines(out)
	raw := !isOutTerminal(c.env.Stdout)
	for i, f := range all {
		if c.json {
			if err := encoder.Encode(f); err != nil {
				return err
			}
			continue
		}
		if i > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintf(out, "%s: %s\n", oneLine(f.Path), oneLine(f.Summary))
		if len(f.Hunks) > 0 {
			fmt.Fprintf(out, "--- %s\n+++ %s\n", side(f.From), side(f.To))
			for _, h := range f.Hunks {
				writeHunk(out, h, raw, carriageReturn)
			}
		}
	}
	return out.Flush()
}

func side(e *api.Entry) string {
	if e == nil {
		return "/dev/null"
	}
	return fmt.Sprintf("%s\trev %d, %s, %s", oneLine(e.Path), e.Rev, who(e.Actor), stamp(e.ModTime))
}

const carriageReturn = "<U+000D>"

func showHunk(out *bufio.Writer, h history.Hunk, raw bool) {
	writeHunk(out, h, raw, carriageReturn)
}

func writeHunk(out *bufio.Writer, h history.Hunk, raw bool, cr string) {
	fmt.Fprintf(out, "@@ -%d,%d +%d,%d @@\n", h.FromLine, h.FromCount, h.ToLine, h.ToCount)
	quoted := !raw && cr != "" && slices.ContainsFunc(h.Lines, func(l history.Line) bool {
		return strings.Contains(l.Text, "\r")
	}) && slices.ContainsFunc(h.Lines, func(l history.Line) bool {
		return strings.Contains(l.Text, cr)
	})
	// A CRLF file shows as before. A mark is needed only where the endings differ.
	differ := slices.ContainsFunc(h.Lines, func(l history.Line) bool {
		return strings.HasSuffix(l.Text, "\r") == l.Open
	})
	if quoted {
		fmt.Fprintln(out, "\\ Lines quoted to show carriage returns as \\r")
	}
	for _, l := range h.Lines {
		text := l.Text
		if quoted {
			text = strconv.Quote(text)
		} else if !raw {
			if cr == "" || !differ {
				text = strings.TrimSuffix(text, "\r")
			}
			if cr != "" {
				text = strings.ReplaceAll(text, "\r", cr)
			}
			parts := strings.Split(text, "\t")
			for i := range parts {
				parts[i] = oneLine(parts[i])
			}
			text = strings.Join(parts, "\t")
		}
		fmt.Fprintf(out, "%s%s\n", l.Op, text)
		if l.Open {
			fmt.Fprintln(out, `\ No newline at end of file`)
		}
	}
}
