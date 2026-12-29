package vfs

import (
	"slices"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestTruncateDuringPush(t *testing.T) {
	for _, finish := range []string{"sync", "close"} {
		for _, stage := range []string{"waiting", "empty", "partial", "in flight"} {
			t.Run(finish+"/"+stage, func(t *testing.T) {
				t.Parallel()
				m := apitest.NewMem("team")
				a := newRig(t, m, "ada")
				a.do(a.save("doc.txt", "good1"))
				a.flush()
				ino, err := a.walk("doc.txt")
				a.do(err)
				f := a.fs
				start := func() {
					if finish == "close" {
						a.do(f.Open(bg, ino, true))
					}
					zero := int64(0)
					_, err := f.Setattr(bg, ino, fsys.SetAttr{Size: &zero})
					a.do(err)
				}
				end := func() {
					if finish == "close" {
						f.Release(bg, ino, true)
					} else {
						a.do(f.Sync(bg, ino))
					}
				}
				// Pause the sender at the boundary between planning and reading
				// the file, or after it has already read the finished save.
				func() {
					f.order.Lock()
					defer f.order.Unlock()
					start()
					a.do(f.Write(bg, ino, []byte("good2"), 0))
					end()
					var items []item
					if stage != "waiting" {
						a.waitFor("second save due", func() bool {
							f.mu.Lock()
							defer f.mu.Unlock()
							n := f.nodes[ino]
							if time.Now().Before(f.due(n)) {
								return false
							}
							items = f.plan([]*node{n})
							return len(items) == 1
						})
					}
					if stage == "in flight" {
						items, err = f.fill(bg, items)
						a.do(err)
					}
					start()
					var off int64
					if stage == "partial" {
						a.do(f.Write(bg, ino, []byte("go"), 0))
						off = 2
					}
					if stage == "empty" || stage == "partial" {
						items, err = f.fill(bg, items)
						a.do(err)
					}
					if len(items) > 0 {
						a.do(f.commit(bg, items))
					}
					a.do(f.Write(bg, ino, []byte("good3"[off:]), off))
					end()
				}()
				a.waitFor("finished save", func() bool { return server(t, m)["doc.txt"] == "good3" })
				var got []string
				for _, c := range history(t, m, "doc.txt") {
					data, err := apitest.ReadAll(bg, a.drive, c.Entry.ID, c.Entry.Rev)
					a.do(err)
					got = append(got, string(data))
				}
				want := []string{"good1", "good3"}
				if stage == "in flight" {
					want = []string{"good1", "good2", "good3"}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("history %q, want %q", got, want)
				}
			})
		}
	}
}
