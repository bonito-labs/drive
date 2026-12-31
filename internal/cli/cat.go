package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

// maxCatJSON is the most content cat --json holds for one file.
const maxCatJSON = 16 << 20

func init() {
	registerFiles("cat", "Print files", `Usage: bonito cat [--rev N] [--lines A:B] [--bytes RANGE] PATH...
       bonito cat --file-id ID [--rev N] [--lines A:B] [--bytes RANGE]

  bonito cat --lines 10:20 notes.md
  bonito cat --bytes -4096 logs/build.log

Use the id from bonito cat --json or bonito get --json on the same drive.
Find earlier revisions with bonito history --file-id ID --json.
For a deleted file, give --rev with a revision from before deletion.

  --file-id ID   read one file by id, even if another file took its name
  --rev N        an earlier revision; bonito history PATH shows them
  --lines A:B    lines A to B, counted from 1; A: and :B also work
  --bytes RANGE  A-B (from 0, both included), A- or -N (the last N)
  --raw          write the bytes as they are, to a terminal too

On a terminal, characters that would drive it show as �.
`, func(flags *flag.FlagSet) fileRun {
		fileID := readIDFlag(flags)
		rev := flags.Int64("rev", 0, "")
		lines := flags.String("lines", "", "")
		byteRange := flags.String("bytes", "", "")
		raw := flags.Bool("raw", false, "")
		return func(ctx context.Context, c *fileCall, args []string) (err error) {
			defer func() {
				if ctx.Err() != nil && errors.Is(err, context.Canceled) {
					err = errors.New("Stopped before the requested output was complete.")
				}
			}()
			byID := *fileID != ""
			if byID && len(args) > 0 {
				return Usagef("do not give a path with --file-id.")
			}
			if !byID && len(args) == 0 {
				return Usagef("give a file.")
			}
			if c.given("rev") && *rev <= 0 {
				return Usagef("--rev needs a revision above 0.")
			}
			var first, last int64
			if c.given("lines") {
				if c.given("bytes") {
					return Usagef("use --lines or --bytes, not both.")
				}
				var err error
				if first, last, err = parseLines(*lines); err != nil {
					return err
				}
			}
			var cut func(size int64) (start, length int64)
			if c.given("bytes") {
				var err error
				if cut, err = parseBytes(*byteRange); err != nil {
					return err
				}
			}
			paths := []string{""} // One file with no path for --file-id.
			if !byID {
				if err := c.each(ctx, args); err != nil {
					return err
				}
				if paths, err = drivePaths(args); err != nil {
					return err
				}
			}
			d, err := c.openRead(ctx, *fileID)
			if err != nil {
				return err
			}
			for _, p := range paths {
				id, err := lookupReadID(ctx, d, p, *fileID)
				if err != nil {
					return err
				}
				r, err := api.OpenFile(ctx, d, id, *rev)
				if err != nil {
					return revisionError(p, id, *rev, err)
				}
				if byID {
					p = r.Entry.Path
				}
				c.saw(ctx, d, api.Read{ID: r.Entry.ID, Rev: r.Entry.Rev})
				start, length := int64(0), r.Entry.Size
				if cut != nil {
					start, length = cut(r.Entry.Size)
				}
				var lost error // a read that failed
				write := func(w io.Writer) error {
					out := &catOutput{Writer: w}
					var err error
					if first > 0 {
						err = copyLines(out, io.NewSectionReader(r, start, length), first, last)
					} else {
						err = copyBytes(ctx, out, r, start, length)
					}
					if out.err == nil {
						lost = err
					}
					return err
				}
				if c.json {
					err = c.catJSON(r.Entry, p, write)
				} else if !*raw && isOutTerminal(c.env.Stdout) {
					screen := &textOnly{w: c.env.Stdout}
					if err = write(screen); err == nil {
						err = screen.end()
					}
					if errors.Is(err, errBinary) {
						hint := "bonito get [--rev N] PATH LOCAL"
						if byID {
							hint = getByIDHint
						}
						err = fmt.Errorf("%s is not text. Save the whole file under a new name with %s.", oneLine(readLabel(p, id)), hint)
					}
				} else {
					err = write(c.env.Stdout)
				}
				if lost != nil {
					return c.cutShort(ctx, readLabel(p, id), lost)
				}
				if err != nil {
					return err
				}
			}
			return nil
		}
	})
}

// catOutput tells output that could not be written from a read that failed.
type catOutput struct {
	io.Writer
	err error
}

func (o *catOutput) Write(p []byte) (int, error) {
	n, err := o.Writer.Write(p)
	if err != nil {
		o.err = err
	}
	return n, err
}

// copyBytes reads ahead only once the first block is out: head often wants no
// more than that, and on a slow line the others would hold it up.
func copyBytes(ctx context.Context, w io.Writer, r *api.Reader, start, length int64) error {
	first := min(length, api.BlockSize-start%api.BlockSize)
	if err := client.Stream(ctx, r, start, first, w); err != nil {
		return err
	}
	return client.Stream(ctx, r, start+first, length-first, w)
}

func (c *fileCall) cutShort(ctx context.Context, p string, err error) error {
	text := message(err)
	switch {
	case ctx.Err() != nil:
		text = "Stopped before the end."
	case errors.Is(err, io.ErrUnexpectedEOF):
		text = "Part of the file did not arrive. Try again."
	}
	if !c.json {
		text += " The output is incomplete."
	}
	return api.Errorf(api.CodeOf(err), "%s: %s", p, text)
}

type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > maxCatJSON {
		return 0, fmt.Errorf("that is more than %d bytes. Ask for less with --lines or --bytes, or leave out --json.", maxCatJSON)
	}
	return l.Buffer.Write(p)
}

func (c *fileCall) catJSON(e api.Entry, p string, write func(io.Writer) error) error {
	var content limited
	if err := write(&content); err != nil {
		return err
	}
	out := struct {
		Path    string  `json:"path"`
		ID      string  `json:"id"`
		Rev     int64   `json:"rev"`
		Size    int64   `json:"size"`
		Content *string `json:"content,omitempty"`
		Base64  string  `json:"content_base64,omitempty"`
	}{Path: p, ID: e.ID, Rev: e.Rev, Size: e.Size}
	if utf8.Valid(content.Bytes()) {
		text := content.String()
		out.Content = &text
	} else {
		out.Base64 = base64.StdEncoding.EncodeToString(content.Bytes())
	}
	return c.printJSON(out)
}

var errBinary = errors.New("not text")

// textOnly is a terminal: it refuses binary data, and replaces what would drive
// the terminal.
type textOnly struct {
	w    io.Writer
	held []byte // the end of a piece, until the next one shows what it is
}

func (t *textOnly) Write(p []byte) (int, error) {
	data := append(t.held, p...)
	cut := len(data)
	for i := cut - 1; i >= 0 && i >= len(data)-utf8.UTFMax; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				cut = i
			}
			break
		}
	}
	// A carriage return is part of a line break only before a newline.
	if cut > 0 && data[cut-1] == '\r' {
		cut--
	}
	// A piece may also begin inside a character.
	whole := data[:cut]
	for i := 0; i < utf8.UTFMax-1 && len(whole) > 0 && !utf8.RuneStart(whole[0]); i++ {
		whole = whole[1:]
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(whole) {
		return 0, errBinary
	}
	t.held = append([]byte(nil), data[cut:]...)
	lines := strings.Split(string(data[:cut]), "\r\n")
	for i := range lines {
		lines[i] = screenText(lines[i])
	}
	if _, err := io.WriteString(t.w, strings.Join(lines, "\r\n")); err != nil {
		return 0, err
	}
	return len(p), nil
}

// end writes what was held back.
func (t *textOnly) end() error {
	_, err := io.WriteString(t.w, screenText(string(t.held)))
	t.held = nil
	return err
}

// copyLines writes lines first to last and reads no further than that.
func copyLines(w io.Writer, r io.ReaderAt, first, last int64) error {
	buf := make([]byte, api.BlockSize)
	line := int64(1)
	for off := int64(0); ; {
		n, err := r.ReadAt(buf, off)
		off += int64(n)
		for piece := buf[:n]; len(piece) > 0; {
			end := bytes.IndexByte(piece, '\n') + 1
			whole := end > 0
			if !whole {
				end = len(piece)
			}
			if line >= first {
				if _, err := w.Write(piece[:end]); err != nil {
					return err
				}
			}
			if whole {
				if line == last {
					return nil
				}
				line++
			}
			piece = piece[end:]
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func parseLines(s string) (first, last int64, err error) {
	a, b, ok := strings.Cut(s, ":")
	first, last = 1, math.MaxInt64
	if a != "" {
		first, err = strconv.ParseInt(a, 10, 64)
	}
	if b != "" && err == nil {
		last, err = strconv.ParseInt(b, 10, 64)
	}
	if !ok || err != nil || first < 1 || last < first || a == "" && b == "" {
		return 0, 0, Usagef("--lines needs A:B, A: or :B, counted from 1.")
	}
	return first, last, nil
}

func parseBytes(s string) (func(size int64) (start, length int64), error) {
	bad := Usagef("--bytes needs A-B, A- or -N.")
	a, b, ok := strings.Cut(s, "-")
	if !ok || a == "" && b == "" {
		return nil, bad
	}
	number := func(s string, or int64) (int64, bool) {
		if s == "" {
			return or, true
		}
		n, err := strconv.ParseUint(s, 10, 63)
		return int64(n), err == nil
	}
	from, okFrom := number(a, 0)
	to, okTo := number(b, math.MaxInt64)
	switch {
	case !okFrom || !okTo || a != "" && to < from:
		return nil, bad
	case a == "":
		return func(size int64) (int64, int64) { return max(0, size-to), min(size, to) }, nil
	}
	return func(size int64) (int64, int64) {
		start := min(from, size)
		end := size
		if to < size {
			end = to + 1
		}
		return start, end - start
	}, nil
}
