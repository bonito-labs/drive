//go:build darwin || linux

package mount

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A program that reads a file while others change its length sees no bytes that
// nobody wrote.
func TestReadWhileOthersWrite(t *testing.T) {
	mem := apitest.NewMem("team")
	bob := mem.Open(apitest.Grant{Actor: api.Actor{User: "bob"}})
	dir := start(t, mem.Open(apitest.Grant{Actor: api.Actor{User: "ada"}}))
	const names = 4
	var versions sync.Map
	key, at := 0, map[string]api.Entry{}
	put := func(name string, data []byte) {
		versions.Store(name+string(data), true)
		key++
		op := api.Op{Kind: api.OpPut, ID: at[name].ID, Base: at[name].Rev, Content: &api.Content{Size: int64(len(data)), Inline: data}}
		if op.ID == "" {
			op.Path = name
		}
		result, err := bob.Commit(t.Context(), api.CommitRequest{Key: fmt.Sprint(key), Ops: []api.Op{op}})
		if err != nil {
			t.Fatal(err)
		}
		at[name] = result.Results[0].Entry
	}
	content := make([][]byte, names)
	for i := range names {
		content[i] = []byte("first line\n")
		put(fmt.Sprintf("f%d", i), content[i])
	}
	var stop atomic.Bool
	var reads, zeros, torn atomic.Int64
	var wg sync.WaitGroup
	for i := range names {
		wg.Go(func() {
			name := fmt.Sprintf("f%d", i)
			for !stop.Load() {
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					continue
				}
				reads.Add(1)
				if at := bytes.IndexByte(data, 0); at >= 0 {
					if zeros.Add(1) < 4 {
						t.Errorf("%s: zeros at %d of %d", name, at, len(data))
					}
				} else if _, ok := versions.Load(name + string(data)); !ok {
					if torn.Add(1) < 4 {
						t.Logf("%s: %d bytes that were never the whole file", name, len(data))
					}
				}
				time.Sleep(time.Duration(rand.IntN(4)) * time.Millisecond)
			}
		})
	}
	for begin := time.Now(); time.Since(begin) < 15*time.Second; time.Sleep(time.Duration(rand.IntN(30)) * time.Millisecond) {
		i := rand.IntN(names)
		if line := fmt.Appendf(nil, "line %d of someone else\n", key); i == 0 && len(content[i]) > 60 {
			content[i] = line // replaced by something shorter
		} else if i == 1 {
			content[i] = append(line, content[i]...)
		} else {
			content[i] = append(content[i], line...)
		}
		content[i] = bytes.Clone(content[i])
		put(fmt.Sprintf("f%d", i), content[i])
	}
	stop.Store(true)
	wg.Wait()
	t.Logf("%d reads, %d with zeros, %d torn", reads.Load(), zeros.Load(), torn.Load())
}

// A program that saves over what it read writes no zeros, however slowly the
// bytes came while others added to the file.
func TestSaveWhileOthersWrite(t *testing.T) {
	mem := apitest.NewMem("team")
	bob := mem.Open(apitest.Grant{Actor: api.Actor{User: "bob", Label: "bob"}})
	dir := start(t, mem.Open(apitest.Grant{Actor: api.Actor{User: "ada", Label: "ada"}}))
	put := func(op api.Op, text []byte) {
		op.Kind, op.Content = api.OpPut, &api.Content{Size: int64(len(text)), Inline: text}
		bob.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}}) // may come too late
	}
	add := func(name string) {
		list, err := bob.List(t.Context(), api.ListOptions{})
		if err != nil {
			return
		}
		for _, e := range list.Entries {
			if e.Path != name {
				continue
			}
			text, err := apitest.ReadAll(t.Context(), bob, e.ID, e.Rev)
			if text = append(text, "one more\n"...); err != nil || len(text) > 300 {
				text = []byte("first line\n")
			}
			put(api.Op{ID: e.ID, Base: e.Rev}, text)
		}
	}
	pause := func(ms int) { time.Sleep(time.Duration(rand.IntN(ms)) * time.Millisecond) }
	var saves atomic.Int64
	var all sync.WaitGroup
	end := time.Now().Add(12 * time.Second)
	for i := range 30 {
		all.Go(func() {
			name := fmt.Sprintf("f%d", i)
			put(api.Op{Path: name}, []byte("first line\n"))
			for time.Now().Before(end) {
				var others sync.WaitGroup
				for range 2 {
					others.Go(func() {
						for range 3 {
							pause(25)
							add(name)
						}
					})
				}
				for range 3 {
					pause(10)
					p := filepath.Join(dir, name)
					data, err := os.ReadFile(p)
					if err != nil {
						continue
					}
					pause(15)
					if os.WriteFile(p, append(data, "mine\n"...), 0o644) == nil {
						saves.Add(1)
					}
				}
				others.Wait()
			}
		})
	}
	all.Wait()
	zeros := 0
	for after := int64(0); ; {
		page, err := bob.Changes(t.Context(), after, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page.Changes {
			if c.Entry.Kind != api.File || c.Entry.Deleted {
				continue
			}
			data, err := apitest.ReadAll(t.Context(), bob, c.Entry.ID, c.Entry.Rev)
			if at := bytes.IndexByte(data, 0); err == nil && at >= 0 {
				if zeros++; zeros < 4 {
					t.Errorf("%s: zeros at %d of %d", c.Entry.Path, at, len(data))
				}
			}
		}
		if len(page.Changes) == 0 || page.Next == after {
			break
		}
		after = page.Next
	}
	t.Logf("%d saves, %d versions with zeros", saves.Load(), zeros)
}
