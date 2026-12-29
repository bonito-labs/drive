// Package gitio writes git's fast-import stream from the history of a drive,
// and reads the history of a git repository.
package gitio

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Ident is an author or committer line.
type Ident struct {
	Name, Email string
	Time        time.Time
}

func (i Ident) line() string {
	clean := strings.NewReplacer("<", "", ">", "", "\n", "", "\x00", "").Replace
	name := strings.TrimSpace(clean(i.Name))
	if name != "" {
		name += " "
	}
	// Git calls a repository with an earlier date damaged.
	return fmt.Sprintf("%s<%s> @%d %s", name, clean(i.Email), max(0, i.Time.Unix()), i.Time.Format("-0700"))
}

// Writer writes a fast-import stream. The first error stays and Close returns it.
type Writer struct {
	w   *bufio.Writer
	err error
	buf []byte
}

// NewWriter starts a stream. It is only applied if Close is reached.
func NewWriter(w io.Writer) *Writer {
	s := &Writer{w: bufio.NewWriterSize(w, 1<<16)}
	// On Windows even raw-permissive reads only 32 bits of seconds. Git's
	// general date parser accepts @seconds and the offset at full precision.
	s.printf("feature done\nfeature date-format=rfc2822\n")
	return s
}

func (s *Writer) printf(format string, args ...any) {
	if s.err == nil {
		_, s.err = fmt.Fprintf(s.w, format, args...)
	}
}

// Blob copies exactly size bytes of content, to be named by the mark.
func (s *Writer) Blob(mark int, size int64, from io.Reader) error {
	s.printf("blob\nmark :%d\ndata %d\n", mark, size)
	if s.err != nil {
		return s.err
	}
	if s.buf == nil {
		s.buf = make([]byte, 4<<20)
	}
	// Whole buffers are asked for, so that a reader of blocks can check them.
	n, err := io.CopyBuffer(struct{ io.Writer }{s.w}, struct{ io.Reader }{from}, s.buf[:max(1, min(size, int64(len(s.buf))))])
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	s.printf("\n")
	if err != nil {
		s.err = err
	}
	return s.err
}

// Change is one line of a commit.
type Change struct {
	op       byte
	mode     string
	mark     int
	blob     string // instead of the mark, a blob that the repository has
	from, to string
}

// Modify puts the blob of a mark at a path.
func Modify(path string, mark int, exec bool) Change {
	mode := "100644"
	if exec {
		mode = "100755"
	}
	return Change{op: 'M', mode: mode, mark: mark, to: path}
}

// Delete removes a file or a folder.
func Delete(path string) Change { return Change{op: 'D', to: path} }

// Rename moves a file or a folder.
func Rename(from, to string) Change { return Change{op: 'R', from: from, to: to} }

// DeleteAll empties the tree.
func DeleteAll() Change { return Change{op: 'A'} }

// Commit adds a commit to ref. from names its parent, and is only needed for the
// first commit of a stream that goes on from an earlier one.
func (s *Writer) Commit(ref, from string, author, committer Ident, message string, changes []Change) error {
	s.printf("commit %s\nauthor %s\ncommitter %s\ndata %d\n%s\n", ref, author.line(), committer.line(), len(message), message)
	if from != "" {
		s.printf("from %s\n", from)
	}
	for _, c := range changes {
		switch c.op {
		case 'M':
			ref := c.blob
			if ref == "" {
				ref = ":" + strconv.Itoa(c.mark)
			}
			s.printf("M %s %s %s\n", c.mode, ref, quote(c.to))
		case 'D':
			s.printf("D %s\n", quote(c.to))
		case 'R':
			s.printf("R %s %s\n", quote(c.from), quote(c.to))
		case 'A':
			s.printf("deleteall\n")
		}
	}
	s.printf("\n")
	return s.err
}

// Close ends the stream.
func (s *Writer) Close() error {
	s.printf("done\n")
	if s.err == nil {
		s.err = s.w.Flush()
	}
	return s.err
}

func quote(p string) string {
	b := []byte{'"'}
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c < ' ' || c == 0x7f:
			b = fmt.Appendf(b, `\%03o`, c)
		default:
			b = append(b, c)
		}
	}
	return string(append(b, '"'))
}
