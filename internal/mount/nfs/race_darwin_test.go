package nfs

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

// late lets something happen after a program found no doc.txt and before it makes one.
type late struct {
	fsys.FS
	land func()
	once sync.Once
}

func (l *late) Create(ctx context.Context, dir fsys.Ino, name string, mode uint32, exclusive bool) (fsys.Attr, error) {
	if name == "doc.txt" {
		l.once.Do(l.land)
	}
	return l.FS.Create(ctx, dir, name, mode, exclusive)
}

// Two people make the same file almost together, and the second one never saw
// what the first wrote. Nobody loses a text, whatever way the second one writes.
func TestTwoMakeTheSameFile(t *testing.T) {
	const theirs = "their text, which is not short\n"
	big := string(bytes.Repeat([]byte("0123456789abcdef"), 75000))
	// over is what a program has after it wrote text to an open file with theirs in it.
	over := func(text string) string { return text + theirs[min(len(text), len(theirs)):] }
	for _, c := range []struct {
		name, text string
		flags      int
		at         []int // the parts between these are written in this order
		look       bool
	}{
		{"cut", "hi\n", os.O_WRONLY | os.O_TRUNC, []int{0, 3}, false},
		{"short", "hi\n", os.O_WRONLY, []int{0, 3}, false},
		{"letters of two bytes", "é", os.O_WRONLY, []int{0, 2}, false},
		{"last part first", "my own text\n", os.O_RDWR, []int{12, 6, 0}, false},
		{"after a look", "my own text\n", os.O_RDWR, []int{0, 12}, true},
		{"large", big, os.O_WRONLY, []int{0, len(big)}, false},
		{"large, last part first", big, os.O_WRONLY, []int{len(big), 600000, 0}, false},
		{"append", "a line\n", os.O_WRONLY | os.O_APPEND, nil, false},
	} {
		for _, when := range []string{"during open", "moved during open", "before open", "moved before open"} {
			if strings.HasSuffix(when, "before open") && strings.HasSuffix(c.name, "last part first") {
				continue // macOS first reads the start of the file itself, and that looks like a program that knows it
			}
			t.Run(c.name+"/"+when, func(t *testing.T) {
				mem := apitest.NewMem("team")
				bob := mem.Open(apitest.Grant{Actor: api.Actor{User: "bob", Label: "bob"}})
				vol, err := vfs.Open(t.Context(), vfs.Options{Dir: t.TempDir(), Cache: 64 << 20,
					Drive: mem.Open(apitest.Grant{Actor: api.Actor{User: "ada", Label: "ada"}})})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { vol.Close() })
				commit := func(op api.Op) (e api.Entry) {
					done, err := bob.Commit(context.Background(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
					if err != nil {
						t.Error(err)
						return e
					}
					for end := time.Now().Add(5 * time.Second); vol.Status().Seq < done.Seq; time.Sleep(time.Millisecond) {
						if time.Now().After(end) {
							t.Error("the change did not come")
							break
						}
					}
					return done.Results[0].Entry
				}
				first := api.Op{Kind: api.OpPut, Path: "doc.txt", Content: &api.Content{Size: int64(len(theirs)), Inline: []byte(theirs)}}
				land := func() { commit(first) }
				if strings.HasPrefix(when, "moved") {
					first.Path = "draft.txt"
					old := commit(first)
					land = func() { commit(api.Op{Kind: api.OpMove, ID: old.ID, Base: old.Rev, To: "doc.txt"}) }
				}
				served := &late{FS: vol, land: land}
				m := newMountOf(t, func(fsys.FS) fsys.FS { return served })
				path := filepath.Join(m.dir, "doc.txt")
				if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				during := strings.HasSuffix(when, "during open")
				if !during {
					served.once.Do(land)
				}
				f, err := os.OpenFile(path, os.O_CREATE|c.flags, 0o644)
				if err != nil {
					t.Fatal(err)
				}
				if c.look {
					f.ReadAt(make([]byte, 1), 0)
				}
				for i := range max(len(c.at)-1, 0) {
					from, to := min(c.at[i], c.at[i+1]), max(c.at[i], c.at[i+1])
					if _, err := f.WriteAt([]byte(c.text[from:to]), int64(from)); err != nil {
						t.Fatal(err)
					}
				}
				if c.at == nil {
					if _, err := f.WriteString(c.text); err != nil {
						t.Fatal(err)
					}
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				doc, mine := theirs, c.text
				switch {
				case during || c.flags&os.O_TRUNC != 0:
				case c.at == nil:
					doc, mine = theirs+c.text, ""
				case c.look:
					doc, mine = over(c.text), ""
				default:
					mine = over(c.text)
				}

				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				if left := vol.Flush(ctx); left != 0 {
					t.Fatalf("%d changes left", left)
				}
				page, err := bob.List(ctx, api.ListOptions{Recursive: true})
				if err != nil {
					t.Fatal(err)
				}
				files := map[string]string{}
				for _, e := range page.Entries {
					data, err := apitest.ReadAll(ctx, bob, e.ID, e.Rev)
					if err != nil {
						t.Fatal(err)
					}
					here, err := os.ReadFile(filepath.Join(m.dir, e.Path))
					if !bytes.Equal(here, data) {
						t.Errorf("the folder has %.60q in %s, and the drive %.60q: %v", here, e.Path, data, err)
					}
					if strings.Contains(e.Path, "(conflict ") {
						files["copy"] = string(data)
					} else {
						files[e.Path] = string(data)
					}
				}
				if files["doc.txt"] != doc || files["copy"] != mine {
					t.Errorf("doc.txt is %d bytes, want %d: %.60q. The copy is %d bytes, want %d: %.60q",
						len(files["doc.txt"]), len(doc), files["doc.txt"], len(files["copy"]), len(mine), files["copy"])
				}
			})
		}
	}
}
