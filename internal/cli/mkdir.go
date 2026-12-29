package cli

import (
	"context"
	"flag"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
)

func init() {
	registerFiles("mkdir", "Make folders", `Usage: bonito mkdir PATH...

  bonito mkdir reports/2026

Missing parents are made too. A folder that is already there is fine.

`, func(*flag.FlagSet) fileRun {
		return func(ctx context.Context, c *fileCall, args []string) error {
			typed := slices.Clone(args)
			if err := c.each(ctx, args); err != nil {
				return err
			}
			paths, err := drivePaths(args)
			if err != nil {
				return err
			}
			var ops []api.Op
			for _, p := range paths {
				if p != "" {
					ops = append(ops, api.Op{Kind: api.OpMkdir, Path: p})
				}
			}
			if len(ops) == 0 {
				return Usagef("give a folder to make.")
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			for i := range args {
				if err := c.newName(ctx, d, typed[i], args[i]); err != nil {
					return err
				}
			}
			done, err := c.commit(ctx, d, "", ops)
			if err != nil {
				return err
			}
			for _, r := range done.Results {
				if err := c.report(r); err != nil {
					return err
				}
			}
			return nil
		}
	})
}
