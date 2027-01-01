package gitio

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// LogArgs make git log print what ReadLog reads: the first-parent history,
// oldest first, with renames, without running anything the repository names.
var LogArgs = []string{"log", "--first-parent", "--reverse", "--root", "--diff-merges=first-parent",
	"-M", "-l0", "--raw", "-z", "--no-abbrev", "--no-relative", "--ignore-submodules=none",
	"--no-textconv", "--no-ext-diff", "--no-show-signature", "--no-notes", "--no-decorate", "--encoding=UTF-8",
	"--date=raw", "--format=%x01%H%x00%an%x00%ae%x00%ad%x00%B%x00"}

// File is one path that a commit of a git repository changed.
type File struct {
	Status byte   // A, M, D, R, C or T
	Mode   string // after the commit
	Blob   string
	Path   string
	From   string // earlier path, for R and C

	OldMode string // before the commit
	OldBlob string
}

// LogCommit is one commit of a git repository.
type LogCommit struct {
	ID      string
	Author  Ident
	Message string
	Files   []File
}

// ReadLog calls fn with each commit in the output of git log with LogArgs.
func ReadLog(r io.Reader, fn func(LogCommit) error) error {
	in := bufio.NewReaderSize(r, 1<<16)
	var bad error
	field := func() (string, bool) {
		s, err := in.ReadString(0)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				bad = err
			} else if s != "" {
				bad = io.ErrUnexpectedEOF
			}
			return "", false
		}
		return s[:len(s)-1], true
	}
	next, more := field()
	for more {
		id, ok := strings.CutPrefix(next, "\x01")
		if !ok {
			return fmt.Errorf("git log printed something unexpected")
		}
		c := LogCommit{ID: id}
		var head [5]string // name, email, date, message, and an empty field
		for i := range head {
			if head[i], ok = field(); !ok && i < 4 {
				return errors.Join(bad, io.ErrUnexpectedEOF)
			}
		}
		if head[4] != "" {
			return fmt.Errorf("git log printed something unexpected")
		}
		c.Author = Ident{Name: head[0], Email: head[1], Time: rawTime(head[2])}
		c.Message = head[3]
		for next, more = field(); more; next, more = field() {
			meta, ok := strings.CutPrefix(strings.TrimPrefix(next, "\n"), ":")
			if !ok {
				break
			}
			parts := strings.Fields(meta)
			if len(parts) != 5 {
				return fmt.Errorf("git log printed something unexpected")
			}
			f := File{Mode: parts[1], Blob: parts[3], Status: parts[4][0], OldMode: parts[0], OldBlob: parts[2]}
			if f.Path, ok = field(); ok && (f.Status == 'R' || f.Status == 'C') {
				f.From = f.Path
				f.Path, ok = field()
			}
			if !ok {
				return errors.Join(bad, io.ErrUnexpectedEOF)
			}
			c.Files = append(c.Files, f)
		}
		if bad != nil {
			return bad
		}
		if err := fn(c); err != nil {
			return err
		}
	}
	return bad
}

// rawTime reads "SECONDS +HHMM" and keeps the zone.
func rawTime(s string) time.Time {
	seconds, zone, _ := strings.Cut(s, " ")
	n, _ := strconv.ParseInt(seconds, 10, 64)
	z, _ := strconv.Atoi(zone)
	return time.Unix(n, 0).In(time.FixedZone("", z/100*3600+z%100*60))
}
