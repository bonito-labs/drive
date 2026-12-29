package cli

import (
	"context"
	"flag"
	"fmt"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
)

func init() {
	registerFiles("trash", "List what was deleted", `Usage: bonito trash [-n COUNT] [FOLDER]

  bonito trash
  bonito trash docs

The newest come first. bonito restore PATH brings one back. A deleted folder is
one line and comes back with everything that was in it.

  -n COUNT      show this many (default 50)
`, func(flags *flag.FlagSet) fileRun {
		count := flags.Int("n", 50, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) > 1 || *count < 1 {
				return Usagef("give at most one folder, and -n a number above 0.")
			}
			p := ""
			if len(args) == 1 {
				if err := c.paths(ctx, &args[0]); err != nil {
					return err
				}
				var err error
				if p, err = drivePath(args[0]); err != nil {
					return err
				}
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			var all []api.Entry
			if err := eachEntry(ctx, d, api.ListOptions{Folder: p, Deleted: true}, func(page []api.Entry) error {
				all = append(all, page...)
				return nil
			}); err != nil {
				return err
			}
			slices.SortStableFunc(all, func(a, b api.Entry) int { return int(b.Rev - a.Rev) })
			more := len(all) - *count
			if more > 0 {
				all = all[:*count]
			}
			// A deleted entry says who deleted it, but not when.
			commits := map[int64]api.Commit{}
			for _, e := range all {
				if c.json {
					if err := c.printJSON(e); err != nil {
						return err
					}
					continue
				}
				commit, ok := commits[e.Rev]
				if !ok {
					if commit, err = d.CommitAt(ctx, e.Rev); err != nil {
						return err
					}
					commits[e.Rev] = commit
				}
				path := oneLine(e.Path)
				if e.Kind == api.Folder {
					path += "/"
				}
				fmt.Fprintf(c.env.Stdout, "%s  %-24s %6d  %s\n", stamp(commit.Time), who(commit.Actor), e.Rev, path)
			}
			switch {
			case len(all) == 0 && !c.json:
				fmt.Fprintln(c.env.Stderr, "The trash is empty.")
			case more > 0:
				fmt.Fprintf(c.env.Stderr, "%d more. Use -n to see them.\n", more)
			}
			return nil
		}
	})
}
