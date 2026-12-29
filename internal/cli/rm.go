package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/bonito-labs/drive/internal/api"
)

// deletedText says what a delete took, with the files that the server counted
// in folders. An older server counts none.
func deletedText(results []api.OpResult) string {
	var last api.Entry
	things, folders, files, counted := 0, 0, 0, true
	for _, r := range results {
		if r.Outcome == api.Unchanged {
			continue
		}
		things, last = things+1, r.Entry
		switch {
		case r.Entry.Kind != api.Folder:
			files++
		case r.Files == nil:
			folders, counted = folders+1, false
		default:
			folders, files = folders+1, files+*r.Files
		}
	}
	switch {
	case things == 0:
		return "Deleted nothing."
	case things == 1 && folders == 0:
		return "Deleted " + oneLine(last.Path) + "."
	case things == 1 && !counted:
		return "Deleted the folder " + oneLine(last.Path) + "."
	case things == 1 && files == 0:
		return "Deleted the empty folder " + oneLine(last.Path) + "."
	case things == 1:
		return "Deleted the folder " + oneLine(last.Path) + " with " + countFiles(files) + "."
	case folders == 0:
		return "Deleted " + countFiles(files) + "."
	case !counted:
		return fmt.Sprintf("Deleted %d items.", things)
	}
	return fmt.Sprintf("Deleted %d items with %s in all.", things, countFiles(files))
}

func init() {
	registerFiles("rm", "Delete files and folders", `Usage: bonito rm [-r] [-m MESSAGE] PATH...
       bonito rm [-m MESSAGE] --file-id ID PATH

  bonito rm draft.md
  bonito rm -r old-reports

bonito trash lists what was deleted; bonito restore PATH brings it back.

With --file-id, give one file without -r. Keep the original ID on retry.
If PATH no longer names that file, rm exits 4 without deleting it.

  -r            delete folders and everything in them
  --file-id ID  delete one file's current version only if PATH still names
                that file. Use the id from bonito cat --json or bonito get --json.
  -m MESSAGE    say why
`, func(flags *flag.FlagSet) fileRun {
		sourceID := readIDFlag(flags)
		recursive := flags.Bool("r", false, "")
		message := flags.String("m", "", "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			fileID := *sourceID
			if fileID != "" && (len(args) != 1 || *recursive) {
				return Usagef("--file-id is for one file without -r.")
			}
			if len(args) == 0 {
				return Usagef("give what to delete.")
			}
			if err := c.each(ctx, args); err != nil {
				return err
			}
			paths, err := drivePaths(args)
			if err != nil {
				return err
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			// Read first: a folder delete is refused if anything in it changes after this.
			info, err := d.Info(ctx)
			if err != nil {
				return err
			}
			again := c.takeBackDrive(info.ID)
			var ops []api.Op
			for _, p := range paths {
				if p == "" {
					return Usagef("the top of the drive cannot be deleted.")
				}
				e, err := lookupSource(ctx, d, p, fileID)
				if err != nil {
					return err
				}
				op := api.Op{Kind: api.OpDelete, ID: e.ID, Path: e.Path, Base: e.Rev}
				if e.Kind == api.Folder {
					if !*recursive {
						return Usagef("%s is a folder. Use -r to delete it and everything in it.", p)
					}
					op.Base = info.Seq
				}
				ops = append(ops, op)
			}
			done, err := c.commit(ctx, d, *message, ops)
			if err != nil {
				return sourceError(fileID, ops, err)
			}
			for _, r := range done.Results {
				// Deleting an already deleted ID succeeds as a no-op on the wire.
				if fileID != "" && r.Outcome == api.Unchanged {
					return deletedSource(ops[0].Path)
				}
				if c.json {
					if err := c.printJSON(r); err != nil {
						return err
					}
				}
			}
			trash, restore := "trash", "restore PATH"
			if again != "" {
				trash, restore = "trash --drive "+again, "restore --drive "+again+" PATH"
			} else if c.drive != "" {
				trash, restore = "trash "+quote(c.drive+":"), "restore "+quote(c.drive+":PATH")
			}
			fmt.Fprintf(c.env.Stderr, "%s bonito %s lists what was deleted, and bonito %s brings one back.\n",
				deletedText(done.Results), trash, restore)
			return nil
		}
	})
}
