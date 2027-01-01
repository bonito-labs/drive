package cli

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/names"
)

func init() {
	registerFiles("restore", "Bring back a deleted file or an earlier version", `Usage: bonito restore [--rev REV] [--id ID] [--to PATH] PATH
       bonito restore --at WHEN [--exact] [--to PATH] PATH

  bonito restore draft.md
  bonito restore --rev 12 docs/plan.md
  bonito restore --at "2026-12-24 15:04" docs

Without --rev or --at it brings back what was deleted. What it replaces stays in
the history. Restoring in place with --at asks first. Your answer covers
the plan shown. If it changes, run the command again to review it.

  --rev REV     this version of a file. bonito history PATH shows them
  --id ID       which one, when several were deleted at PATH
  --at WHEN     as it was then: 2h, 3d, a date, or a commit number. A date
                or a time without seconds means the end of it. A time that
                comes twice when clocks go back needs its offset, as in
                2026-11-01T01:30:59-07:00. PATH / is the whole drive
  --exact       with --at, also delete what was added since
  --to PATH     put it there and leave what is there now
  -m MESSAGE    say why
`+planUsage, func(flags *flag.FlagSet) fileRun {
		rev := flags.Int64("rev", 0, "")
		id := flags.String("id", "", "")
		at := flags.String("at", "", "")
		to := flags.String("to", "", "")
		exact := flags.Bool("exact", false, "")
		plan := planFlags(flags)
		return func(ctx context.Context, c *fileCall, args []string) error {
			switch {
			case len(args) != 1:
				return Usagef("give one path.")
			case *rev < 0 || *rev == 0 && c.given("rev"):
				return Usagef("--rev needs a version number above 0.")
			case *rev != 0 && *at != "":
				return Usagef("use --rev or --at, not both.")
			case *id != "" && *at != "":
				return Usagef("use --id or --at, not both.")
			case *exact && (*at == "" || *to != ""):
				return Usagef("--exact goes with --at, and without --to.")
			}
			typed := []*string{&args[0]}
			if *to != "" {
				typed = append(typed, to)
			}
			typedTo := *to
			c.trashed = &args[0]
			if err := c.paths(ctx, typed...); err != nil {
				return err
			}
			m := history.Moment{Rev: *rev, ID: *id, Exact: *exact}
			var err error
			if m.Path, err = drivePath(args[0]); err != nil {
				return err
			}
			if m.To, err = drivePath(*to); err != nil {
				return err
			}
			if m.To == "" && c.given("to") {
				return Usagef("--to needs a file or folder name below the drive root.")
			}
			if m.Path == "" && *at == "" {
				return Usagef("say what to restore, or add --at for the whole drive.")
			}
			seq, notSeq := strconv.ParseInt(*at, 10, 64)
			d, err := plan.open(ctx, c)
			if err != nil {
				return err
			}
			if m.To != "" {
				if err := c.newName(ctx, d, typedTo, *to); err != nil {
					return err
				}
			}
			var when time.Time
			if *at != "" {
				if notSeq != nil {
					when, err = parseMoment(*at)
					if err != nil {
						return err
					}
					if seq, err = history.At(ctx, d, when); err != nil {
						return err
					}
				}
				if m.AsOf = seq; seq < 1 {
					return earlier(ctx, d, "", when, api.Errorf(api.CodeNotFound, "The drive was empty then."))
				}
			}
			ask := *at != "" && m.To == ""
			var review string
			return plan.run(ctx, c, ask, func(o history.Options) (history.Result, error) {
				if ask && !*plan.dryRun && !*plan.yes {
					o.Review = &review
				}
				result, err := history.Restore(ctx, d, m, o)
				if err == nil && o.DryRun && m.AsOf > 0 {
					show := !c.json && isOutTerminal(c.env.Stderr)
					if o.Review != nil {
						review, result.Review = result.Review, ""
						show = isTerminal(c.env.Stdin)
					}
					if show {
						fmt.Fprintf(c.env.Stderr, "As of commit %d.\n", m.AsOf)
					}
				}
				if m.Path != "" && api.CodeOf(err) == api.CodeNotFound {
					err = earlier(ctx, d, m.Path, when, err)
				}
				return result, err
			})
		}
	})
}

// parseMoment includes a named minute or day in full. An exact time with
// an offset already says which instant the caller means.
func parseMoment(text string) (time.Time, error) {
	for _, form := range []struct {
		layout string
		span   time.Duration
	}{
		{time.DateOnly, 24*time.Hour - 1},
		{"2006-01-02 15:04", time.Minute - 1},
		{"2006-01-02T15:04", time.Minute - 1},
		{time.DateTime, 0},
	} {
		clock, err := time.Parse(form.layout, text)
		if err != nil {
			continue
		}
		shown := timesShown(clock, form.span)
		if len(shown) == 0 {
			return time.Time{}, Usagef("the clock here skips %q. Use a time before or after that.", text)
		}
		if len(shown) > 1 && form.layout != time.DateOnly {
			return time.Time{}, Usagef("the clock here shows %q twice. Use %s for the first time or %s for the second.",
				text, exactMoment(shown[0]), exactMoment(shown[1]))
		}
		return shown[len(shown)-1], nil
	}
	return parseWhen(text)
}

// timesShown gives the last instant of each occurrence of a local clock
// reading, earliest first. The fields in clock are in UTC so a gap or a
// repeated hour has not already been resolved by the time parser.
func timesShown(clock time.Time, span time.Duration) []time.Time {
	last := clock.Add(span)
	var shown []time.Time
	// Sample each side of the reading, far enough to cover every UTC offset.
	for _, near := range []time.Time{clock.Add(-24 * time.Hour), last.Add(24 * time.Hour)} {
		_, offset := near.In(time.Local).Zone()
		shift := -time.Duration(offset) * time.Second
		end := last.Add(shift).In(time.Local)
		if _, actual := end.Zone(); actual != offset {
			// A clock change can cut short a day or even a minute.
			start := clock.Add(shift).In(time.Local)
			if _, actual := start.Zone(); actual != offset {
				continue
			}
			_, until := start.ZoneBounds()
			if !until.After(start) || until.After(end) {
				continue
			}
			end = until.Add(-1)
		}
		if len(shown) == 0 || !end.Equal(shown[0]) {
			shown = append(shown, end)
		}
	}
	return shown
}

// exactMoment prints a time restore can read back, even for an old zone
// whose offset includes seconds that RFC 3339 cannot represent.
func exactMoment(t time.Time) string {
	if _, offset := t.Zone(); offset%60 != 0 {
		t = t.UTC()
	}
	return t.Format(time.RFC3339Nano)
}

// historyMoment gives a minute unless two different minutes would look alike.
func historyMoment(t time.Time) string {
	t = t.Local()
	_, offset := t.Zone()
	clock := t.UTC().Add(time.Duration(offset) * time.Second).Truncate(time.Minute)
	if len(timesShown(clock, time.Minute-1)) > 1 {
		return exactMoment(t)
	}
	return t.Format("2006-01-02 15:04")
}

// earlier adds to missing the first time that would work, if when was before
// there was anything at path. It returns missing as it is otherwise.
func earlier(ctx context.Context, d api.Drive, path string, when time.Time, missing error) error {
	if when.IsZero() {
		return missing
	}
	var first time.Time
	for opt := (api.HistoryOptions{Path: path}); ; {
		page, err := d.History(ctx, opt)
		if err != nil {
			return missing
		}
		for _, c := range page.Changes {
			if !c.Entry.Deleted && (path == "" || names.Within(c.Entry.Path, path)) && (first.IsZero() || c.Time.Before(first)) {
				first = c.Time
			}
		}
		if !page.More {
			break
		}
		opt.Before = page.Next
	}
	if first.IsZero() || !first.After(when) {
		return missing
	}
	return api.Errorf(api.CodeNotFound, "%s The earliest time that works is %s.", message(missing), historyMoment(first))
}
