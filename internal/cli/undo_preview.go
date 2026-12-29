package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func (c *fileCall) showUndoPreview(ctx context.Context, out io.Writer, d api.Drive, s history.Selection, r history.Result, preview *history.UndoPreview) {
	if len(r.Done)+len(r.Left) == 0 {
		return
	}
	total := len(preview.Actors)
	if total < len(r.Seqs) {
		fmt.Fprintf(out, "Showing %d of %d selected commits for files in this plan (--in %s), as recorded:\n", total, len(r.Seqs), oneLine(s.Folder))
	} else {
		fmt.Fprintf(out, "Selected %s (as recorded):\n", counted(total, "commit"))
	}
	drive := ""
	if total > 10 || total > 1 && s.Folder == "" {
		drive = c.hintDrive(ctx, d)
	}
	ids, shared := map[string]string{}, map[string]bool{}
	for _, a := range preview.Actors {
		if id, ok := ids[a.Name]; ok && id != a.User {
			shared[a.Name] = true
		}
		ids[a.Name] = a.User
	}
	listed := 0
	for _, seq := range r.Seqs {
		a, ok := preview.Actors[seq]
		if !ok {
			continue
		}
		if listed == 10 {
			fmt.Fprintf(out, "  and %d more. Check bonito history%s before continuing.\n", total-listed, drive)
			break
		}
		listed++
		name := who(a)
		if shared[a.Name] && a.User != "" {
			name += " [" + oneLine(a.User) + "]"
		}
		if preview.Imported[seq] {
			name = "imported by " + name
		}
		fmt.Fprintf(out, "  %d  %s", seq, name)
		if a.Session != "" {
			fmt.Fprintf(out, "  session %s", oneLine(a.Session))
		}
		fmt.Fprintln(out)
	}
	shown := 0
	for _, step := range r.Done {
		if step.Action != history.Reverted && step.Action != history.Merged {
			continue
		}
		if shown == 3 {
			fmt.Fprintln(out, "More edits not shown. Review the commits before continuing.")
			break
		}
		shown++
		diff, ok := preview.Diff(ctx, d, step)
		var text bytes.Buffer
		w := bufio.NewWriter(&text)
		for _, h := range diff.Hunks {
			showHunk(w, h, false)
		}
		w.Flush()
		if !ok || text.Len() == 0 || text.Len() > 3000 || bytes.Count(text.Bytes(), []byte("\n")) > 24 {
			fmt.Fprintf(out, "%s: edits not shown. Review the original change first.\n", oneLine(step.Path))
			continue
		}
		fmt.Fprintf(out, "%s (- now, + after undo)\n%s", oneLine(step.Path), &text)
	}
	if n := len(preview.Imported); n > 0 {
		fmt.Fprintf(out, "This includes %s. The importer may not be the original author.\n", counted(n, "imported commit"))
		fmt.Fprintln(out, "Undo can move imported files to the trash. To keep the imports, stop here and select later edits by number.")
	}
	if total > 1 {
		if s.Folder != "" {
			fmt.Fprintln(out, "For one commit, keep --in and replace the selection with its number.")
		} else {
			fmt.Fprintf(out, "To undo just one, check bonito diff --commit N%s, then preview it with bonito undo N%s.\n", drive, drive)
		}
	}
}
