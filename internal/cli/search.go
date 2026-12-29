package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

func init() {
	registerFiles("search", "Find files by words, the best first", `Usage: bonito search [--in FOLDER] [-g GLOB] [--limit N] WORD...

  bonito search billing review

To keep "billing review" together and exclude draft, use the line for your shell.
sh and PowerShell with standard argument passing
  bonito search --in notes 'launch "billing review" -draft'
Windows PowerShell 5.1
  bonito search --in notes 'launch \"billing review\" -draft'
cmd.exe
  bonito search --in notes "launch \"billing review\" -draft"

Files with all of the words come first, though small ones such as "of" and "the"
do not count when there are others. Words in "double quotes" must follow
one another, and files with a -WORD are left out. Case, accents and word
endings do not matter. Word, Excel, PowerPoint and PDF files are read too.
To find exact text, use bonito grep. The exit status is 1 when nothing is found.

  --in FOLDER   search only in FOLDER
  -g GLOB       search only files that match GLOB
  --limit N     show N files (default 10, at most 100)
  --raw         print control characters as they are
`, func(flags *flag.FlagSet) fileRun {
		folder := flags.String("in", "", "")
		glob := flags.String("g", "", "")
		limit := flags.Int("limit", 10, "")
		raw := flags.Bool("raw", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if *limit < 1 || *limit > api.MaxHits {
				return Usagef("--limit needs a number from 1 to %d.", api.MaxHits)
			}
			if len(args) == 0 {
				return Usagef("give a word to search for.")
			}
			opt := api.SearchOptions{Query: strings.Join(args, " "), Glob: *glob, Limit: *limit}
			var err error
			if err := c.paths(ctx, folder); err != nil {
				return err
			}
			if opt.Folder, err = drivePath(*folder); err != nil {
				return err
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			if opt.Folder != "" {
				e, err := lookup(ctx, d, opt.Folder)
				if err != nil {
					return err
				}
				if e.Kind == api.File {
					return Usagef("%s is a file. Use bonito grep to look inside it.", oneLine(e.Path))
				}
			}
			page, err := d.Search(ctx, opt)
			if err != nil {
				return err
			}
			out := c.buffered()
			defer out.Flush()
			clean := !*raw && isOutTerminal(c.env.Stdout)
			encoder := jsonLines(out)
			for i, h := range page.Hits {
				if c.json {
					if err := encoder.Encode(h); err != nil {
						return err
					}
					continue
				}
				if i > 0 {
					fmt.Fprintln(out)
				}
				fmt.Fprintln(out, oneLine(h.Path))
				for _, l := range h.Lines {
					text := strings.TrimSpace(l.Text)
					if clean {
						text = screenText(text)
					}
					where := fmt.Sprint(l.Line)
					if l.Place != "" {
						where = oneLine(l.Place)
					}
					fmt.Fprintf(out, "  %s: %s\n", where, text)
				}
			}
			if err := out.Flush(); err != nil {
				return err
			}
			note := func(format string, args ...any) { fmt.Fprintf(c.env.Stderr, format+"\n", args...) }
			if n := page.Total - len(page.Hits); n > 0 || page.More {
				switch {
				case n == 0:
					note("There may be others that match. --limit shows more.")
				case page.More:
					note("At least %d more match. --limit shows more.", n)
				default:
					note("%d more match. --limit shows more.", n)
				}
			}
			if !page.Complete {
				note("Not every file was looked at, as that took too long. Search one folder with --in, or try again soon.")
			}
			if page.Unread > 0 {
				note("%s could not be read: damaged, locked, scanned or too large.", counted(page.Unread, "file"))
			}
			if len(page.Hits) == 0 {
				return Exit(ExitFailed, nil)
			}
			return nil
		}
	})
}
