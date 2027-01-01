package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

func init() {
	registerFiles("grep", "Search the text of files", `Usage: bonito grep [-i] [-F] [-C N] [-l] [-c] [-g GLOB] [--limit N] PATTERN [PATH]

  bonito grep -i "todo|fixme" src
  bonito grep -F -g "*.md" "v1.2 (beta)"

PATTERN is a regular expression (RE2). Lines print as path:line:text.
The exit status is 1 when nothing matches.

  -i            ignore case
  -F            PATTERN is plain text
  -C N          show N lines around each match
  -l            list only the files that match
  -c            count the matching lines of each file
  -g GLOB       search only files that match GLOB
  --limit N     stop after N matching lines
  --raw         print control characters as they are
`, func(flags *flag.FlagSet) fileRun {
		ignoreCase := flags.Bool("i", false, "")
		literal := flags.Bool("F", false, "")
		around := flags.Int("C", 0, "")
		list := flags.Bool("l", false, "")
		count := flags.Bool("c", false, "")
		glob := flags.String("g", "", "")
		limit := flags.Int("limit", 0, "")
		raw := flags.Bool("raw", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return Usagef("give a pattern and at most one path.")
			}
			if *limit < 0 || *limit == 0 && c.given("limit") {
				return Usagef("--limit needs a number above 0.")
			}
			if *around < 0 {
				return Usagef("-C needs a number of lines at or above 0.")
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
			opt := api.GrepOptions{
				Pattern: args[0], Literal: *literal, IgnoreCase: *ignoreCase,
				Folder: p, Glob: *glob, Context: *around,
			}
			if *list || *count {
				opt.Context = 0
			}
			only := ""
			if p != "" {
				e, err := lookup(ctx, d, p)
				if err != nil {
					return err
				}
				if e.Kind == api.File {
					only = e.Path
					opt.Folder, _ = names.Split(e.Path)
					opt.Glob = names.FileGlob(e.Path, opt.Glob)
					if *list {
						*limit, opt.Limit = 1, 1
					}
				}
			}

			out := c.buffered()
			defer out.Flush()
			printer := &grepPrinter{w: out, encoder: jsonLines(out), json: c.json, list: *list, count: *count,
				context: opt.Context > 0, clean: !*raw && isOutTerminal(c.env.Stdout)}
			found, skipped := 0, 0
			// The server counts by the text of a group, not by file, if the pattern has one.
			totals := (*list || *count) && *limit == 0 && !hasGroup(opt)
			// Lines name the first files sooner, as a page of counts takes in many files.
			opt.Count = totals && !*list
			for {
				if only == "" && *limit > 0 {
					opt.Limit = min(*limit-found, api.MaxPage)
				}
				page, err := d.Grep(ctx, opt)
				if err != nil {
					if !*literal && api.CodeOf(err) == api.CodeInvalid && strings.Contains(err.Error(), "pattern") {
						return api.Errorf(api.CodeInvalid, "%s. To search for the text as it is, add -F.", strings.TrimSuffix(message(err), "."))
					}
					return err
				}
				skipped += page.Skipped
				for _, m := range page.Matches {
					if only != "" && m.Path != only || *limit > 0 && found == *limit {
						continue
					}
					found++
					if err := printer.add(m); err != nil {
						return err
					}
				}
				for _, n := range page.Counts {
					if only != "" && n.Of != only {
						continue
					}
					found += n.Lines
					if err := printer.total(n); err != nil {
						return err
					}
				}
				if err := out.Flush(); err != nil {
					return err
				}
				if opt.Cursor = page.Cursor; opt.Cursor == "" || *limit > 0 && found == *limit {
					break
				}
				// The first page is small, to show something soon. Later ones are
				// large, as each costs a search, unless the lines around the
				// matches could make them huge.
				if opt.Context == 0 {
					opt.Limit = api.MaxPage
				}
				opt.Count = totals
			}
			if err := printer.end(); err != nil {
				return err
			}
			if err := out.Flush(); err != nil {
				return err
			}
			if skipped == 1 {
				fmt.Fprintln(c.env.Stderr, "1 file is not text or is too large and was not searched.")
			} else if skipped > 1 {
				fmt.Fprintf(c.env.Stderr, "%d files are not text or are too large and were not searched.\n", skipped)
			}
			if found == 0 {
				return Exit(ExitFailed, nil)
			}
			return nil
		}
	})
}

func hasGroup(opt api.GrepOptions) bool {
	if opt.Literal {
		return false
	}
	re, err := regexp.Compile(opt.Pattern)
	return err != nil || re.NumSubexp() > 0
}

type grepLine struct {
	n     int
	text  string
	match bool
}

// grepPrinter writes matches as they come. With context, the lines after a
// match are held until the next one shows whether any of them is a match.
type grepPrinter struct {
	w                                 io.Writer
	encoder                           *json.Encoder
	json, list, count, context, clean bool

	path    string
	matches int
	held    []grepLine
	last    int // the last line written for path
	written bool
}

func (g *grepPrinter) add(m api.Match) error {
	if m.Path != g.path {
		if err := g.end(); err != nil {
			return err
		}
		g.path, g.matches, g.last = m.Path, 0, 0
		if g.list {
			g.matches = 1
			if g.json {
				return g.encoder.Encode(map[string]string{"path": m.Path})
			}
			_, err := fmt.Fprintln(g.w, oneLine(m.Path))
			return err
		}
	}
	g.matches++
	switch {
	case g.list || g.count:
		return nil
	case g.json:
		return g.encoder.Encode(m)
	case !g.context:
		return g.write(grepLine{m.Line, m.Text, true})
	}
	// Nothing before this match can turn out to be a match any more.
	keep := 0
	for ; keep < len(g.held) && g.held[keep].n < m.Line; keep++ {
		if err := g.write(g.held[keep]); err != nil {
			return err
		}
	}
	// The rest of what is held is this match and lines that follow it anyway.
	g.held = nil
	next := max(g.last+1, m.Line-len(m.Before))
	if g.written && (g.last == 0 || next > g.last+1) {
		if _, err := fmt.Fprintln(g.w, "--"); err != nil {
			return err
		}
	}
	for n := next; n < m.Line; n++ {
		if err := g.write(grepLine{n, m.Before[n-(m.Line-len(m.Before))], false}); err != nil {
			return err
		}
	}
	if err := g.write(grepLine{m.Line, m.Text, true}); err != nil {
		return err
	}
	for i, text := range m.After {
		g.held = append(g.held, grepLine{n: m.Line + 1 + i, text: text})
	}
	return nil
}

// total adds the lines of a file that the server counted.
func (g *grepPrinter) total(n api.Count) error {
	err := g.add(api.Match{Path: n.Of})
	g.matches += n.Lines - 1
	return err
}

// end writes what is left of the current file.
func (g *grepPrinter) end() error {
	if g.matches == 0 {
		return nil
	}
	if g.count && !g.list {
		if g.json {
			return g.encoder.Encode(map[string]any{"path": g.path, "count": g.matches})
		}
		_, err := fmt.Fprintf(g.w, "%s:%d\n", oneLine(g.path), g.matches)
		return err
	}
	for _, line := range g.held {
		if err := g.write(line); err != nil {
			return err
		}
	}
	g.held = nil
	return nil
}

func (g *grepPrinter) write(l grepLine) error {
	text := l.text
	if g.clean {
		text = screenText(text)
	}
	mark := "-"
	if l.match {
		mark = ":"
	}
	g.last, g.written = l.n, true
	_, err := fmt.Fprintf(g.w, "%s%s%d%s%s\n", oneLine(g.path), mark, l.n, mark, text)
	return err
}
