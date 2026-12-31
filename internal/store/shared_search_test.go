package store

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// The files are large enough to be in the bucket and not in the database.
func (c *computers) texts(t *testing.T, folder string, n int) {
	t.Helper()
	for i := range n {
		mustPut(t, c.d[0], fmt.Sprintf("%s/%02d.txt", folder, i), 0, fmt.Appendf(noiseText(80<<10), "\nneedle%d here\n", i))
	}
	c.meet(t)
}

func noiseText(n int) []byte {
	data := noise(n)
	for i, c := range data {
		data[i] = "abcdefghijklmnop \n"[int(c)%18]
	}
	return data
}

func TestSearchDownloadsSideBySideWithoutReaders(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	c.texts(t, "team", 20)
	var mu sync.Mutex
	gets := 0
	arrived, release := make(chan struct{}, 100), make(chan struct{})
	c.b.always(&c.b.before, func(call, _ string) error {
		if call == "get" {
			mu.Lock()
			gets++
			mu.Unlock()
			arrived <- struct{}{}
			<-release
		}
		return nil
	})
	done := make(chan error, 1)
	src := source{c.d[1].(*Drive)}
	go func() {
		_, err := c.s[1].index.Add(t.Context(), src, src.Files(t.Context(), "", ""))
		done <- err
	}()
	for i := range 8 {
		select {
		case <-arrived:
		case <-time.After(20 * time.Second):
			t.Errorf("only %d downloads at once", i)
		}
		if t.Failed() {
			break
		}
	}
	var free []*conn
	for range readerCount {
		select {
		case <-c.s[1].readers:
			free = append(free, c.s[1].takeReader(false))
		case <-time.After(time.Second):
		}
	}
	if len(free) != readerCount {
		t.Errorf("%d readers wait for downloads", readerCount-len(free))
	}
	for _, q := range free {
		c.s[1].putReader(q)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if gets != 20 {
		t.Errorf("%d downloads of 20 files", gets)
	}
}

func TestSharedSearchFindsWhatTheWriterDoes(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	c.texts(t, "team", 20)
	late := noiseText(5 << 20)
	copy(late[len(late)-20:], "\nneedle7 at the end\n")
	mustPut(t, c.d[0], "team/two blocks.log", 0, late)
	mustPut(t, c.d[0], "team/text.png", 0, append(noiseText(90<<10), "\nneedle7\n"...))
	mustPut(t, c.d[0], "team/picture.png", 0, noise(90<<10))
	mustPut(t, c.d[0], "team/broken.pdf", 0, noise(90<<10))
	mustPut(t, c.d[0], "team/é 日本.txt", 0, []byte("needle7 日本"))
	mustPut(t, c.d[0], "team/empty", 0, nil)
	mustPut(t, c.d[0], "private/needle7.txt", 0, append(noiseText(90<<10), "\nneedle7\n"...))
	c.meet(t)
	id := c.d[0].(*Drive).id
	scoped := func(i int) api.Drive {
		d, err := narrowed(t, c.s[i], c.s[i].signedIn(t, c.secret), id, "team", api.AgentToken).Open(bg, id)
		must(t, err)
		return d
	}
	limited := scoped(1)
	c.meet(t)
	for _, side := range [][2]api.Drive{{c.d[0], c.d[1]}, {scoped(0), limited}} {
		for _, query := range []string{"needle7", `"needle7 at"`, "日本", "png", "nowhere"} {
			var pages [2]api.SearchPage
			for i, d := range side {
				for {
					var err error
					pages[i], err = d.Search(bg, api.SearchOptions{Query: query})
					must(t, err)
					if pages[i].Complete {
						break
					}
				}
			}
			if !reflect.DeepEqual(pages[0], pages[1]) {
				t.Errorf("%s: %+v on the computer that wrote, %+v on the other", query, pages[0], pages[1])
			}
			if query == "needle7" && len(pages[1].Hits) < 4 {
				t.Errorf("%d hits", len(pages[1].Hits))
			}
		}
	}

	// The connection is gone, and the answer must say so.
	c.texts(t, "more", 10)
	c.b.always(&c.b.before, offline)
	if _, err := c.d[1].Search(bg, api.SearchOptions{Query: "needle7"}); api.CodeOf(err) != api.CodeUnavailable {
		t.Error("offline:", err)
	}
	c.b.always(&c.b.before, nil)
	if page, err := c.d[1].Search(bg, api.SearchOptions{Query: "needle7", Folder: "more"}); err != nil || len(page.Hits) != 1 {
		t.Error("online again:", page, err)
	}
}
