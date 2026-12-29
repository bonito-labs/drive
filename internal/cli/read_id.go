package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

// Keep IDs opaque. Reject an all-space value like an empty one, and use
// the same repeated-value check as edit and append.
func readIDFlag(flags *flag.FlagSet) *editFileID {
	var id editFileID
	flags.Func("file-id", "", func(value string) error {
		if strings.TrimSpace(value) == "" {
			value = ""
		}
		return id.set(value)
	})
	return &id
}

// An explicit ID can name a deleted file. Never look it up as a path or
// require a current entry before asking for a historical revision.
func lookupReadID(ctx context.Context, d api.Drive, path string, id editFileID) (string, error) {
	if id != "" {
		return string(id), nil
	}
	e, err := lookupFile(ctx, d, path)
	return e.ID, err
}

func readLabel(path, id string) string {
	if path != "" {
		return path
	}
	return "file id " + oneLine(id)
}

func revisionError(path, id string, rev int64, err error) error {
	if rev > 0 && api.CodeOf(err) == api.CodeNotFound {
		if path == "" {
			return api.Errorf(api.CodeNotFound, "file id %s has no readable rev %d. Check bonito history --file-id ID --json.", oneLine(id), rev)
		}
		return api.Errorf(api.CodeNotFound, "%s has no rev %d. bonito history shows its revs.", path, rev)
	}
	return about(readLabel(path, id), err)
}

func (c *fileCall) readPath(ctx context.Context, arg string) (string, error) {
	if err := c.paths(ctx, &arg); err != nil {
		return "", err
	}
	return drivePath(arg)
}

func (c *fileCall) openRead(ctx context.Context, id editFileID) (api.Drive, error) {
	d, err := c.open(ctx)
	if err != nil || id == "" {
		return d, err
	}
	return checkedReadDrive{d}, nil
}

// Check each reply before a command prints it or reads blocks. Diff uses
// both history and manifests, including a second lookup to read each side.
type checkedReadDrive struct{ api.Drive }

func wrongReadID(id string) error {
	return fmt.Errorf("The server returned a different file for id %s.", oneLine(id))
}

func (d checkedReadDrive) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	m, err := d.Drive.Manifest(ctx, id, rev)
	if err != nil {
		return m, err
	}
	switch {
	case m.Entry.ID != id:
		return api.Manifest{}, wrongReadID(id)
	case rev > 0 && m.Entry.Rev != rev:
		return api.Manifest{}, fmt.Errorf("The server returned rev %d instead of rev %d for id %s.", m.Entry.Rev, rev, oneLine(id))
	case m.Entry.Kind != api.File:
		return api.Manifest{}, fmt.Errorf("File id %s is not a file.", oneLine(id))
	case m.Entry.Size < 0 || int64(len(m.Blocks)) != api.BlockCount(m.Entry.Size):
		return api.Manifest{}, fmt.Errorf("The server listed the wrong number of blocks for id %s.", oneLine(id))
	}
	return m, nil
}

func (d checkedReadDrive) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	page, err := d.Drive.History(ctx, opt)
	if err != nil || opt.ID == "" {
		return page, err
	}
	for _, change := range page.Changes {
		if change.Entry.ID != opt.ID {
			return api.ChangePage{}, wrongReadID(opt.ID)
		}
	}
	return page, nil
}
