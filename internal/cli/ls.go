package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

func init() {
	registerFiles("ls", "List what is in a folder", `Usage: bonito ls [-l] [-r] [--deleted] [--as-of SEQ] [PATH]

  bonito ls -l docs
  bonito ls -r --as-of 120

  -l            add size, local time, who and rev
  -r            list everything below, with full paths
  --deleted     list what was deleted, at any depth
  --as-of SEQ   list the drive as it was after commit SEQ; bonito history shows
                the numbers
`, func(flags *flag.FlagSet) fileRun {
		long := flags.Bool("l", false, "")
		recursive := flags.Bool("r", false, "")
		deleted := flags.Bool("deleted", false, "")
		asOf := flags.Int64("as-of", 0, "")
		return func(ctx context.Context, c *fileCall, args []string) (err error) {
			defer func() {
				if ctx.Err() != nil && errors.Is(err, context.Canceled) {
					err = errors.New("Stopped before the whole list was shown.")
				}
			}()
			if len(args) > 1 {
				return Usagef("give one path.")
			}
			if *asOf < 0 || *asOf == 0 && c.given("as-of") {
				return Usagef("--as-of needs a change number above 0.")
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
			if p == "" {
				info, err := d.Info(ctx)
				if err != nil {
					return err
				}
				p = info.Prefix
			}
			if *asOf != 0 {
				d = historicalListing{Drive: d, seq: *asOf}
			}
			out := c.buffered()
			defer out.Flush()
			encoder := jsonLines(out)
			show := func(e api.Entry, name string) error {
				if c.json {
					return encoder.Encode(e)
				}
				return lsLine(out, e, name, *long)
			}
			opt := api.ListOptions{Folder: p, Recursive: *recursive, Deleted: *deleted, AsOf: *asOf}
			list := func() error {
				return eachEntry(ctx, d, opt, func(entries []api.Entry) error {
					for _, e := range entries {
						name := e.Name
						if *recursive || *deleted {
							name = e.Path
						}
						if err := show(e, name); err != nil {
							return err
						}
					}
					return out.Flush()
				})
			}
			if p == "" || *deleted {
				return list()
			}
			if *asOf == 0 {
				e, err := lookup(ctx, d, p)
				if err != nil {
					return err
				}
				if e.Kind == api.File {
					if err := show(e, e.Path); err != nil {
						return err
					}
					return out.Flush()
				}
				return list()
			}
			// Only the old listing knows whether this was a file back then.
			err = list()
			if api.CodeOf(err) != api.CodeNotFound {
				return err
			}
			folder, _ := names.Split(p)
			found := errors.New("file found")
			opt = api.ListOptions{Folder: folder, AsOf: *asOf}
			ferr := eachEntry(ctx, d, opt, func(entries []api.Entry) error {
				for _, e := range entries {
					if e.Path == p && e.Kind == api.File {
						if err := show(e, p); err != nil {
							return err
						}
						return found // later pages cannot add to a single-file result
					}
				}
				return nil
			})
			if ferr == found {
				return out.Flush()
			}
			if ferr != nil && api.CodeOf(ferr) != api.CodeNotFound {
				return ferr
			}
			return err
		}
	})
}

// eachEntry checks spelling with Stat and List when a folder is missing.
// Keep both checks at the requested commit, including for parent folders.
type historicalListing struct {
	api.Drive
	seq int64
}

func (d historicalListing) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	if opt.AsOf == 0 {
		opt.AsOf = d.seq
	}
	return d.Drive.List(ctx, opt)
}

// Stat has no revision parameter, so find the entry in its parent's listing.
func (d historicalListing) Stat(ctx context.Context, path string) (api.Entry, error) {
	parent, _ := names.Split(path)
	opt := api.ListOptions{Folder: parent, AsOf: d.seq}
	for {
		page, err := d.Drive.List(ctx, opt)
		if err != nil {
			return api.Entry{}, err
		}
		for _, e := range page.Entries {
			if e.Path == path {
				return e, nil
			}
		}
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return api.Entry{}, api.Errorf(api.CodeNotFound, "There is nothing there.")
		}
	}
}

func lsLine(w io.Writer, e api.Entry, name string, long bool) error {
	name = oneLine(name)
	if e.Kind == api.Folder {
		name += "/"
	}
	if !long {
		_, err := fmt.Fprintln(w, name)
		return err
	}
	size := "-"
	if e.Kind == api.File {
		size = strconv.FormatInt(e.Size, 10)
	}
	_, err := fmt.Fprintf(w, "%10s  %s  %-24s %6d  %s\n", size, stamp(e.ModTime), who(e.Actor), e.Rev, name)
	return err
}
