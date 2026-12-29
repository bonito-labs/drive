package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

func init() {
	registerFiles("mv", "Move or rename files and folders", `Usage: bonito mv [-m MESSAGE] FROM... TO
       bonito mv [-m MESSAGE] --file-id ID FROM TO

  bonito mv draft.md final.md
  bonito mv a.md b.md archive/

If TO is a folder or ends in "/", what is moved goes into it.
With --file-id, the source must be one file. Keep the original ID on
retry. If FROM no longer names that file, mv exits 4 without moving it.

  --file-id ID  move one file's current version only if FROM still names
                that file. Use the id from bonito cat --json or bonito get --json.
  -m MESSAGE    say why
`, func(flags *flag.FlagSet) fileRun {
		sourceID := readIDFlag(flags)
		message := flags.String("m", "", "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			fileID := *sourceID
			if fileID != "" && len(args) != 2 {
				return Usagef("with --file-id, give one source file and one destination.")
			}
			if len(args) < 2 {
				return Usagef("give what to move and where to.")
			}
			typed := args[len(args)-1]
			if err := c.each(ctx, args); err != nil {
				return err
			}
			paths, err := drivePaths(args)
			if err != nil {
				return err
			}
			from, to := paths[:len(paths)-1], paths[len(paths)-1]
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			if err := c.newName(ctx, d, typed, args[len(args)-1]); err != nil {
				return err
			}
			var folder string
			into := to == "" || strings.HasSuffix(args[len(args)-1], "/")
			if !into {
				e, err := d.Stat(ctx, to)
				if err != nil && api.CodeOf(err) != api.CodeNotFound {
					return about(to, err)
				}
				into = err == nil && e.Kind == api.Folder
				if fileID != "" && into {
					folder = e.ID
				}
			}
			if !into && len(from) > 1 {
				return Usagef("to move several things, TO must be a folder. End it in \"/\" to make one.")
			}
			var ops []api.Op
			if fileID != "" && folder == "" {
				parent := to
				if !into {
					parent, _ = names.Split(to)
				}
				above, err := moveFolder(ctx, d, parent)
				if err != nil {
					return err
				}
				if above.Path == parent {
					folder = above.ID
				} else if above.ID != "" {
					// Missing folders will be made under this ancestor.
					ops = append(ops, api.Op{Kind: api.OpExpect, ID: above.ID, Path: above.Path})
				}
			}
			for _, p := range from {
				if p == "" {
					return Usagef("the top of the drive cannot be moved.")
				}
				e, err := lookupSource(ctx, d, p, fileID)
				if err != nil {
					return err
				}
				target := to
				if into {
					_, name := names.Split(e.Path)
					target = join(to, name)
				}
				ops = append(ops, api.Op{Kind: api.OpMove, ID: e.ID, Path: e.Path, Base: e.Rev, To: target, Folder: folder})
			}
			done, err := c.commit(ctx, d, *message, ops)
			if err != nil {
				return sourceError(fileID, ops, err)
			}
			for i, r := range done.Results {
				if ops[i].Kind == api.OpExpect {
					continue
				}
				if c.json {
					err = c.printJSON(r)
				} else {
					_, err = fmt.Fprintf(c.env.Stdout, "%s -> %s\n", oneLine(ops[i].Path), oneLine(r.Entry.Path))
				}
				if err != nil {
					return err
				}
			}
			return nil
		}
	})
}

// moveFolder finds the nearest existing folder to pin during a guarded
// move. The top of the drive cannot move and needs no check.
func moveFolder(ctx context.Context, d api.Drive, path string) (api.Entry, error) {
	for ; path != ""; path, _ = names.Split(path) {
		e, err := d.Stat(ctx, path)
		if api.CodeOf(err) == api.CodeNotFound {
			continue
		}
		if err != nil {
			return api.Entry{}, about(path, err)
		}
		if e.Kind != api.Folder {
			return api.Entry{}, api.Errorf(api.CodeExists, "%s is already there.", oneLine(path))
		}
		return e, nil
	}
	return api.Entry{}, nil
}

// For mv and rm, check the caller's ID before sending even a request for
// approval. The operation carries the ID, path and current revision together.
func lookupSource(ctx context.Context, d api.Drive, path string, id editFileID) (api.Entry, error) {
	if id == "" {
		return lookup(ctx, d, path)
	}
	e, err := d.Stat(ctx, path)
	if err != nil && api.CodeOf(err) != api.CodeNotFound {
		return api.Entry{}, about(path, err)
	}
	if err != nil || e.ID != string(id) || e.Path != path || e.Deleted {
		next := lookupMovedFileHint(ctx, d, path, string(id))
		if next == "" {
			next = "Check the path and try again."
		}
		return api.Entry{}, api.Errorf(api.CodeStale, "The file you read is no longer at %s. Nothing was changed. %s", oneLine(path), next)
	}
	if e.Kind != api.File {
		return api.Entry{}, Usagef("--file-id is for one file. %s is a folder.", oneLine(path))
	}
	return e, nil
}

func sourceError(id editFileID, ops []api.Op, err error) error {
	var stale *api.Error
	if id == "" || !errors.As(err, &stale) || stale.Op < 0 || stale.Op >= len(ops) {
		return err
	}
	op := ops[stale.Op]
	// A move outside this caller's folder hides the new path.
	if stale.Code == api.CodeNotFound {
		return api.Errorf(api.CodeStale, "%s is no longer available. Nothing was changed. Check the path and try again.", oneLine(op.Path))
	}
	if stale.Code != api.CodeStale {
		return err
	}
	if op.Kind == api.OpExpect {
		return api.Errorf(api.CodeStale, "The folder %s changed. Nothing was moved. Check the destination.", oneLine(op.Path))
	}
	if now := stale.Current; now != nil && now.ID == string(id) && now.Deleted {
		return deletedSource(op.Path)
	}
	if moved := editMovedError(ops, err); moved != nil {
		return moved
	}
	return err
}

func deletedSource(path string) error {
	return api.Errorf(api.CodeStale, "The file you read is no longer at %s. It was deleted. Check the drive's trash.", oneLine(path))
}

func join(folder, name string) string {
	if folder == "" {
		return name
	}
	return folder + "/" + name
}
