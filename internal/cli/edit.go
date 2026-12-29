package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/textedit"
	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"
)

// maxEdit is the longest file edit will rewrite.
const maxEdit = 32 << 20

// editPatience is how long an edit starts again while others keep changing
// the same files.
var editPatience = 20 * time.Second

type fileEdits struct {
	path  string
	id    string // supplied by the caller or learned on the first attempt
	edits []textedit.Edit
}

// Only omission leaves the first lookup unguarded. Repeated flags or
// JSON keys must agree.
type editFileID string

func (id *editFileID) set(value string) error {
	if value == "" || *id != "" && string(*id) != value {
		return errors.New("give one nonempty id from bonito get --json")
	}
	*id = editFileID(value)
	return nil
}

func (id *editFileID) UnmarshalJSON(data []byte) error {
	var value string
	err := json.Unmarshal(data, &value)
	if err == nil {
		err = id.set(value)
	}
	if err != nil {
		return fmt.Errorf("file_id: %w", err)
	}
	return nil
}

func init() {
	registerFiles("edit", "Replace text in files", `Usage: bonito edit PATH --old TEXT --new TEXT [--file-id ID] [--all] [-m MESSAGE]
       bonito edit --json-edits - [-m MESSAGE]

Use the id from bonito cat --json or bonito get --json to guard against
a different file taking this path. Replace ID below with the id you read.

  bonito edit notes.md --file-id ID --old "due Friday" --new "due Monday"

For a batch, pass file_id with the edit. In JSON, \n is a line break.
Match the whole line so 1400 cannot match 14000.
PowerShell
  '[{"path":"order.txt","file_id":"ID","old":"\nquantity: 1400\n","new":"\nquantity: 400\n"}]' | bonito edit --json-edits -
sh
  printf '%s\n' '[{"path":"order.txt","file_id":"ID","old":"\nquantity: 1400\n","new":"\nquantity: 400\n"}]' | bonito edit --json-edits -
cmd.exe
  echo [{"path":"a.txt","old":"x","new":"y","all":true}]| bonito edit --json-edits -

The old text must be there exactly once, unless --all is given.

  --old TEXT       the text to replace; --old-file FILE reads it from a file
  --new TEXT       what to put there; --new-file FILE reads it from a file
  --file-id ID     edit the current text only if PATH still names the file
                   with this id. If the file moved, Bonito stops and prints its new path
                   when you can still read it.
  --all            replace every occurrence
  --json-edits -   read many edits from stdin and save them as one change.
                   An optional "file_id" applies to all edits of that path.
  -m MESSAGE       say why
`, func(flags *flag.FlagSet) fileRun {
		var fileID editFileID
		flags.Func("file-id", "", fileID.set)
		old := flags.String("old", "", "")
		oldFile := flags.String("old-file", "", "")
		replacement := flags.String("new", "", "")
		newFile := flags.String("new-file", "", "")
		all := flags.Bool("all", false, "")
		batch := flags.String("json-edits", "", "")
		message := flags.String("m", "", "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			var files []fileEdits
			var err error
			if c.given("json-edits") {
				if c.given("file-id") {
					return Usagef(`with --json-edits, give "file_id" in the edits instead of --file-id.`)
				}
				if *batch != "-" || len(args) > 0 || c.given("old") || c.given("new") || c.given("old-file") || c.given("new-file") || *all {
					return Usagef("--json-edits - takes its paths and texts from stdin only.")
				}
				if files, err = readEdits(c.env.Stdin, func(typed ...*string) error { return c.paths(ctx, typed...) }); err != nil {
					return err
				}
			} else {
				if len(args) != 1 {
					return Usagef("give one file.")
				}
				if err := c.paths(ctx, &args[0]); err != nil {
					return err
				}
				p, err := drivePath(args[0])
				if err != nil {
					return err
				}
				e := textedit.Edit{All: *all}
				if e.Old, err = textFlag(c, "old", *old, *oldFile); err != nil {
					return err
				}
				if e.New, err = textFlag(c, "new", *replacement, *newFile); err != nil {
					return err
				}
				files = []fileEdits{{path: p, id: string(fileID), edits: []textedit.Edit{e}}}
			}
			// A file argument can contain arbitrary bytes. A partial UTF-8
			// match or a binary replacement would make the result uneditable.
			for _, f := range files {
				for _, e := range f.edits {
					if !utf8.ValidString(e.Old) || strings.IndexByte(e.Old, 0) >= 0 ||
						!utf8.ValidString(e.New) || strings.IndexByte(e.New, 0) >= 0 {
						return Usagef("%s needs UTF-8 search and replacement text without zero bytes. Use bonito put for binary files.", oneLine(f.path))
					}
				}
			}
			d, err := c.open(ctx)
			if err != nil {
				return err
			}
			for start, try := time.Now(), 0; ; try++ {
				ops, err := editOps(ctx, d, files)
				if err != nil {
					return err
				}
				done, err := c.commit(ctx, d, *message, ops)
				if api.CodeOf(err) == api.CodeStale {
					if moved := editMovedError(ops, err); moved != nil {
						return moved
					}
					if textedit.Wait(ctx, start, try, editPatience) {
						continue
					}
				}
				if err != nil {
					return err
				}
				if len(done.Results) != len(ops) {
					return errors.New("The drive did not report every edit. Check the files before trying again.")
				}
				for i, r := range done.Results {
					if ops[i].Kind != api.OpPut {
						continue
					}
					if err := c.report(r); err != nil {
						return err
					}
				}
				return nil
			}
		}
	})
}

func textFlag(c *fileCall, name, value, file string) (string, error) {
	switch inline, fromFile := c.given(name), c.given(name+"-file"); {
	case inline == fromFile:
		return "", Usagef("give one of --%s or --%s-file.", name, name)
	case fromFile:
		data, err := os.ReadFile(file)
		return string(data), err
	}
	return value, nil
}

// readEdits groups the edits by file, keeping their order.
func readEdits(from io.Reader, resolve func(...*string) error) ([]fileEdits, error) {
	var list []struct {
		Path, Old string
		FileID    editFileID `json:"file_id"`
		New       *string
		All       bool
	}
	input := bufio.NewReader(from)
	if prefix, _ := input.Peek(len(jsonBOM)); string(prefix) == jsonBOM {
		_, _ = input.Discard(len(jsonBOM))
	}
	decoder := json.NewDecoder(transform.NewReader(input, encoding.UTF8Validator))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&list); err != nil {
		return nil, Usagef(`stdin must be a list such as [{"path":"a.txt","old":"x","new":"y"}]: %v`, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, Usagef("stdin has more after the list of edits.")
	}
	var files []fileEdits
	at := map[string]int{}
	typed := make([]*string, len(list))
	for i := range list {
		typed[i] = &list[i].Path
	}
	if err := resolve(typed...); err != nil {
		return nil, err
	}
	for _, item := range list {
		p, err := drivePath(item.Path)
		if err != nil {
			return nil, err
		}
		if item.New == nil {
			return nil, Usagef(`the edit of %s has no "new". To take the old text out give "new":"".`, oneLine(p))
		}
		i, ok := at[p]
		if !ok {
			i, at[p] = len(files), len(files)
			files = append(files, fileEdits{path: p})
		}
		if id := string(item.FileID); id != "" {
			if files[i].id != "" && files[i].id != id {
				return nil, Usagef("the edits of %s give different file_id values.", oneLine(p))
			}
			files[i].id = id
		}
		files[i].edits = append(files[i].edits, textedit.Edit{Old: item.Old, New: *item.New, All: item.All})
	}
	if len(files) == 0 || len(files) > api.MaxOps {
		return nil, Usagef("give edits for 1 to %d files.", api.MaxOps)
	}
	return files, nil
}

// editOps reads the files as they are now and makes the changes to them.
func editOps(ctx context.Context, d api.Drive, files []fileEdits) ([]api.Op, error) {
	// Check known IDs before uploading blocks for any file in the batch.
	// A missing path is a conflict, so skip the extra spelling lookups.
	checked := make([]api.Entry, len(files))
	for i, f := range files {
		if f.id == "" {
			continue
		}
		e, err := d.Stat(ctx, f.path)
		if err != nil && api.CodeOf(err) != api.CodeNotFound {
			return nil, about(f.path, err)
		}
		if err != nil || e.ID != f.id || e.Kind != api.File {
			next := "Check the path and try again."
			if hint := lookupMovedFileHint(ctx, d, f.path, f.id); hint != "" {
				next = hint
			}
			return nil, api.Errorf(api.CodeStale, "The file you read is no longer at %s. Nothing was changed. %s", oneLine(f.path), next)
		}
		checked[i] = e
	}

	var ops []api.Op
	room := api.MaxOps - len(files)
	inline := 0
	for i, f := range files {
		e := checked[i]
		if f.id == "" {
			var err error
			e, err = lookupFile(ctx, d, f.path)
			if err != nil {
				return nil, err
			}
			files[i].id = e.ID
		}
		_, data, err := api.ReadFile(ctx, d, e.ID, e.Rev, maxEdit)
		if err != nil {
			return nil, about(f.path, err)
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return nil, fmt.Errorf("%s is not text, so it cannot be edited. Replace it with bonito put --replace.", f.path)
		}
		text, err := textedit.Apply(string(data), f.edits)
		if err != nil {
			return nil, editError(f, err)
		}
		content, err := api.Upload(ctx, d, strings.NewReader(text))
		if err != nil {
			return nil, about(f.path, err)
		}
		// Many small files would make one request too large.
		if inline += len(content.Inline); inline > maxInlinePerCommit {
			return nil, errors.New("these files are too large to change together. Edit fewer at a time.")
		}
		// Start again for --all since another edit can add matches.
		// Otherwise merge only if there is room to check that the file
		// still exists. Without the check a merge can bring it back.
		how := api.Refuse
		if room > 0 && !slices.ContainsFunc(f.edits, func(e textedit.Edit) bool { return e.All }) {
			ops = append(ops, api.Op{Kind: api.OpMove, ID: e.ID, Path: e.Path, To: e.Path, Base: e.Rev})
			room--
			how = api.Merge
		}
		ops = append(ops, api.Op{Kind: api.OpPut, ID: e.ID, Path: e.Path, Base: e.Rev, OnConflict: how, Exec: e.Exec, Content: content})
	}
	return ops, nil
}

func editMovedError(ops []api.Op, err error) error {
	var stale *api.Error
	if !errors.As(err, &stale) || stale.Code != api.CodeStale || stale.Op < 0 || stale.Op >= len(ops) {
		return nil
	}
	op := ops[stale.Op]
	if op.ID == "" {
		return nil
	}
	if hint := movedFileHint(op.Path, op.ID, stale.Current); hint != "" {
		return api.Errorf(api.CodeStale, "The file you read is no longer at %s. Nothing was changed. %s", oneLine(op.Path), hint)
	}
	return nil
}

func editError(f fileEdits, err error) error {
	index := 0
	var missing *textedit.NotFoundError
	var many *textedit.AmbiguousError
	switch {
	case errors.As(err, &missing):
		index = missing.Index
	case errors.As(err, &many):
		index = many.Index
	}
	which := ""
	if len(f.edits) > 1 {
		which = fmt.Sprintf(" (edit %d of this file)", index+1)
	}
	return fmt.Errorf("%s%s: %w", f.path, which, err)
}
