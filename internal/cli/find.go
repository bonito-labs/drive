package cli

import (
	"context"
	"flag"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/rules"
)

func init() {
	registerFiles("find", "Find files by name", `Usage: bonito find [--folders] GLOB [PATH]
       bonito find --steering [PATH]

  bonito find "*.md"
  bonito find "docs/**/*.txt" docs
  bonito find --steering

GLOB without a slash matches names at any depth. With a slash it matches the
whole path: * stays inside one name and ** crosses folders.
The exit status is 1 when nothing matches.

  --folders     list matching folders too
  --steering    list the files that agents, editors, shells or git follow or run
                because of where they are, such as CLAUDE.md, .vscode/tasks.json
                and .envrc, with who wrote them last
`, func(flags *flag.FlagSet) fileRun {
		folders := flags.Bool("folders", false, "")
		steering := flags.Bool("steering", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if *steering {
				if len(args) > 1 || *folders {
					return Usagef("--steering takes no pattern and at most one folder.")
				}
				args = append([]string{""}, args...)
			} else if len(args) < 1 || len(args) > 2 || args[0] == "" {
				return Usagef("give a pattern and at most one folder.")
			}
			p := ""
			if len(args) == 2 {
				if err := c.paths(ctx, &args[1]); err != nil {
					return err
				}
				var err error
				if p, err = drivePath(args[1]); err != nil {
					return err
				}
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			var seen int64
			if s, ok := d.(api.Steering); ok && *steering && p == "" {
				if news, err := s.SteeringNews(ctx); err == nil {
					seen = news.Seq
				}
			}
			out := c.buffered()
			defer out.Flush()
			encoder := jsonLines(out)
			found := false
			err = eachEntry(ctx, d, api.ListOptions{Folder: p, Glob: args[0], Recursive: true}, func(entries []api.Entry) error {
				for _, e := range entries {
					if e.Kind != api.File && !*folders || *steering && !rules.Steers(e.Path) {
						continue
					}
					found = true
					var err error
					if c.json {
						err = encoder.Encode(e)
					} else {
						err = lsLine(out, e, e.Path, *steering)
					}
					if err != nil {
						return err
					}
				}
				return out.Flush()
			})
			if err == nil {
				sawSteering(ctx, d, seen)
			}
			if err == nil && !found {
				return Exit(ExitFailed, nil)
			}
			return err
		}
	})
}
