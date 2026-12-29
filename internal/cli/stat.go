package cli

import (
	"context"
	"flag"
	"fmt"
)

func init() {
	registerFiles("stat", "Show everything about a file or folder", `Usage: bonito stat PATH

  bonito stat docs/plan.md
  bonito stat --json docs

`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) != 1 {
				return Usagef("give one path.")
			}
			if err := c.paths(ctx, &args[0]); err != nil {
				return err
			}
			p, err := drivePath(args[0])
			if err != nil {
				return err
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			e, err := lookup(ctx, d, p)
			if err != nil {
				return err
			}
			if c.json {
				return c.printJSON(e)
			}
			field := func(name string, value any) {
				if value == "" {
					return
				}
				fmt.Fprintf(c.env.Stdout, "%-9s %v\n", name+":", value)
			}
			field("path", oneLine(orTop(e.Path)))
			field("name", oneLine(e.Name))
			field("kind", e.Kind)
			if p == "" {
				return nil
			}
			field("id", oneLine(e.ID))
			field("parent", oneLine(e.Parent))
			field("rev", e.Rev)
			field("size", e.Size)
			field("cid", oneLine(e.CID))
			field("exec", e.Exec)
			field("modified", stamp(e.ModTime))
			field("user", oneLine(e.Actor.User))
			field("by", who(e.Actor))
			field("session", oneLine(e.Actor.Session))
			field("deleted", e.Deleted)
			field("copy of", oneLine(e.CopyOf))
			return nil
		}
	})
}
