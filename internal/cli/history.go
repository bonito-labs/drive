package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func init() {
	registerFiles("history", "Show who changed what", `Usage: bonito history [--by WHO] [--session ID] [--since WHEN] [-n COUNT] [-l]
                      [PATH | --file-id ID]
       bonito history --inputs FILE
       bonito history --stale [FOLDER]

  bonito history docs/plan.md
  bonito history --file-id ID --json -n 100
  bonito history --by codex --since 2h

Use the id from bonito cat --json or bonito get --json on the same drive.
To check a write, match entry.id, prev_rev, writer, session and message in
the JSON output. Use that change's entry.rev as REV for bonito diff --commit REV.

Each entry starts with its commit number, which bonito undo and diff take.
WHEN is a time back such as 30m, 2h or 3d, or a date such as 2026-12-24 or
"2026-12-24 15:04".

  --file-id ID  follow one file across moves and deletion, even if another
                file took its name
  --by WHO      only by this person or token
  --session ID  only by this agent session
  --since WHEN  only after this
  -n COUNT      show this many commits (default 20)
  -l            list every file of each commit
  --inputs      show what a file was made from, and what of that has changed
  --stale       list files made from something that has changed since,
                as bonito stale does
`, func(flags *flag.FlagSet) fileRun {
		fileID := readIDFlag(flags)
		by := flags.String("by", "", "")
		sessionID := flags.String("session", "", "")
		sinceText := flags.String("since", "", "")
		count := flags.Int("n", 20, "")
		long := flags.Bool("l", false, "")
		inputs := flags.Bool("inputs", false, "")
		stale := flags.Bool("stale", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			switch {
			case *fileID != "" && (len(args) > 0 || *inputs || *stale):
				return Usagef("use --file-id without a path, --inputs or --stale.")
			case len(args) > 1:
				return Usagef("give one path.")
			case *count < 1:
				return Usagef("-n needs a number above 0.")
			case *inputs && *stale:
				return Usagef("use --inputs or --stale, not both.")
			case *inputs && c.given("by"):
				return Usagef("use --inputs without --by.")
			case *inputs && len(args) == 0:
				return Usagef("give the file.")
			}
			since, err := parseSince(*sinceText)
			if err != nil {
				return err
			}
			p := ""
			if len(args) == 1 {
				if p, err = c.readPath(ctx, args[0]); err != nil {
					return err
				}
			}
			d, err := c.openRead(ctx, *fileID)
			if err != nil {
				return err
			}
			switch {
			case *inputs:
				return c.showInputs(ctx, d, p)
			case *stale:
				return c.listStale(ctx, d, p, staleView{})
			}
			opt := api.HistoryOptions{ID: string(*fileID), Session: *sessionID}
			label := ""
			if *by != "" {
				if opt.User, label, err = history.Person(ctx, d, *by, since); err != nil {
					return err
				}
			}
			if p != "" {
				e, err := d.Stat(ctx, p)
				switch {
				case err == nil && e.Kind == api.File:
					// By id, so that it goes on before a rename.
					opt.ID = e.ID
				case err == nil || api.CodeOf(err) == api.CodeNotFound:
					opt.Path = p
				default:
					return about(p, err)
				}
			}
			return c.showHistory(ctx, d, opt, label, since, *count, *long || p != "" || *fileID != "", !c.given("n"))
		}
	})
}

func (c *fileCall) showHistory(ctx context.Context, d api.Drive, opt api.HistoryOptions, label string, since *time.Time, count int, long, hint bool) error {
	out := c.buffered()
	defer out.Flush()
	var commit []api.Change
	shown, deleted, more := 0, false, false
	flush := func() error {
		if len(commit) == 0 {
			return nil
		}
		shown++
		if c.json {
			encoder := jsonLines(out)
			for _, change := range commit {
				if err := encoder.Encode(change); err != nil {
					return err
				}
			}
		} else {
			showCommit(out, commit, long)
		}
		commit = commit[:0]
		return nil
	}
pages:
	for {
		page, err := d.History(ctx, opt)
		if err != nil {
			return err
		}
		for _, change := range page.Changes {
			// Pages follow commit sequence. A clock correction can put
			// an earlier commit on the other side of the cutoff.
			if since != nil && change.Time.Before(*since) {
				continue
			}
			if label != "" && change.Entry.Actor.Label != label {
				continue
			}
			if len(commit) > 0 && commit[0].Seq != change.Seq {
				if err := flush(); err != nil {
					return err
				}
				if shown == count {
					more = true
					break pages
				}
			}
			deleted = deleted || change.Kind == api.OpDelete
			commit = append(commit, change)
		}
		if !page.More {
			break
		}
		opt.Before = page.Next
	}
	if err := flush(); err != nil {
		return err
	}
	if err := out.Flush(); err != nil {
		return err
	}
	switch {
	case shown == 0:
		fmt.Fprintln(c.env.Stderr, "Nothing changed there.")
		return Exit(ExitFailed, nil)
	case c.json:
		return nil
	}
	if more && hint {
		fmt.Fprintln(c.env.Stderr, "There are more commits. Use -n to see more, such as -n 100.")
	}
	if deleted && isOutTerminal(c.env.Stdout) {
		if drive := c.hintDrive(ctx, d); drive != "" {
			fmt.Fprintf(c.env.Stderr, "To bring something back: bonito restore%s PATH\n", drive)
		}
	}
	return nil
}

func showCommit(w io.Writer, changes []api.Change, long bool) {
	first := changes[0]
	head := []string{strconv.FormatInt(first.Seq, 10), historyMoment(first.Time), who(first.Entry.Actor)}
	if p := first.Past; p != nil {
		head = []string{head[0], p.Time.Format("2006-01-02 15:04"), oneLine(p.Author), "brought in by " + head[2]}
	}
	if first.Draft != "" {
		head = append(head, "draft "+oneLine(first.Draft))
	}
	if subject, _, _ := strings.Cut(strings.TrimSpace(first.Message), "\n"); subject != "" {
		head = append(head, oneLine(subject))
	}
	if s := first.Entry.Actor.Session; s != "" {
		head = append(head, "session "+oneLine(s))
	}
	fmt.Fprintln(w, strings.Join(head, "  "))
	const few = 5
	for i := range changes {
		if !long && i == few && len(changes) > few+1 {
			fmt.Fprintf(w, "    and %d more\n", len(changes)-few)
			break
		}
		// They come newest first.
		change := changes[len(changes)-1-i]
		mark := ""
		if change.Steers {
			mark = "  (agents or programs follow it)"
		}
		fmt.Fprintf(w, "    %-9s %s%s\n", verb(change), changedPath(change), mark)
	}
}

func verb(c api.Change) string {
	switch c.Kind {
	case api.OpPut:
		if c.PrevRev == 0 {
			return "new"
		}
		return "edited"
	case api.OpMkdir:
		return "folder"
	case api.OpMove:
		return "moved"
	case api.OpDelete:
		return "deleted"
	case api.OpRestore:
		return "restored"
	}
	return oneLine(string(c.Kind))
}

func changedPath(c api.Change) string {
	p := oneLine(c.Entry.Path)
	if c.Entry.Kind == api.Folder {
		p += "/"
	}
	if c.Kind == api.OpMove && c.From != "" {
		p = oneLine(c.From) + " -> " + p
	}
	return p
}

func (c *fileCall) showInputs(ctx context.Context, d api.Drive, p string) error {
	e, err := lookupFile(ctx, d, p)
	if err != nil {
		return err
	}
	o, err := history.Inputs(ctx, d, e.ID, 0)
	if err != nil {
		return about(p, err)
	}
	if c.json {
		return c.printJSON(o)
	}
	if o.Incomplete {
		o.Entry.Path = p
		fmt.Fprintln(c.env.Stdout, history.RestoreNotice(o.Entry))
		return nil
	}
	fmt.Fprintf(c.env.Stdout, "%s was last written in commit %d by %s, %s.\n", oneLine(p), o.Commit.Seq, who(o.Commit.Actor), age(o.Commit.Time))
	if len(o.Inputs) == 0 {
		fmt.Fprintln(c.env.Stdout, "Nobody recorded what it was made from.")
		return nil
	}
	fmt.Fprintln(c.env.Stdout, "Its writer had read:")
	for _, in := range o.Inputs {
		c.showInput(in)
	}
	return nil
}

func (c *fileCall) showInput(in history.Input) {
	note := map[history.InputState]string{history.Current: "same", history.Changed: "changed", history.Gone: "gone"}[in.State]
	path := oneLine(in.Path)
	if path == "" {
		path = "a file you cannot see"
	}
	if in.State == history.Changed && in.Now != nil {
		path += fmt.Sprintf("  by %s, was rev %d, is rev %d", who(in.Now.Actor), in.Rev, in.Now.Rev)
	}
	fmt.Fprintf(c.env.Stdout, "    %-9s %s\n", note, path)
}

func parseSince(text string) (*time.Time, error) {
	if text == "" {
		return nil, nil
	}
	when, err := parseWhen(text)
	return &when, err
}

// parseWhen reads a time back from now, or a date in the zone of this computer.
func parseWhen(text string) (time.Time, error) {
	if days, ok := strings.CutSuffix(text, "d"); ok {
		if n, err := strconv.ParseFloat(days, 64); err == nil && n >= 0 && n < 100000 {
			return time.Now().Add(-time.Duration(n * 24 * float64(time.Hour))), nil
		}
	}
	if back, err := time.ParseDuration(text); err == nil && back >= 0 {
		return time.Now().Add(-back), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if when, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return when, nil
		}
	}
	return time.Time{}, Usagef("%q is not a time. Use one such as 2h, 3d, 2026-12-24 or \"2026-12-24 15:04\".", oneLine(text))
}
