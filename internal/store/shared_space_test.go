package store

import (
	"bytes"
	"context"
	"crypto/md5"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/remote"
)

// hashing is a storage that lists the hash of what it got.
type hashing struct{ *hooked }

func (o hashing) List(ctx context.Context, prefix, after string, fn func(remote.Object) error) error {
	before := o.before
	o.always(&o.before, nil) // to look at the content here is no request
	defer o.always(&o.before, before)
	return o.hooked.List(ctx, prefix, after, func(one remote.Object) error {
		r, err := o.Memory.Get(bg, one.Name, 0, -1)
		if err != nil {
			return err
		}
		var data bytes.Buffer
		data.ReadFrom(r)
		one.MD5 = fmt.Sprintf("%x", md5.Sum(data.Bytes()))
		return fn(one)
	})
}

// earlier begins to share a folder that has one large file, and returns it.
func earlier(t *testing.T) (s *Store, d api.Drive, h *hooked, e api.Entry, data []byte) {
	t.Helper()
	dir := t.TempDir()
	s, a, d := owned(t, dir, nil)
	data = noise(200 << 10)
	e = save(t, d, "big.bin", 0, send(t, d, data))
	info, err := d.Info(bg)
	check(t, err)
	check(t, s.Close())
	b := newBucket()
	h = newHooked()
	b.objects = h.Memory
	s, err = openEnd(dir, b.line(), nil)
	check(t, err)
	t.Cleanup(func() { s.Close() })
	d, err = (&Account{s: s, token: a.token}).Open(bg, info.ID)
	check(t, err)
	return s, d, h, e, data
}

// Files from before the data was shared go only when the storage has the same
// content. Otherwise they stay and are sent again.
func TestSharedKeepsTheOnlyGoodCopy(t *testing.T) {
	t.Parallel()
	for name, hurt := range map[string]func(t *testing.T, s *Store, h *hooked, object string, data []byte){
		"damaged": func(t *testing.T, _ *Store, h *hooked, object string, data []byte) {
			damaged := bytes.Clone(data)
			damaged[0] ^= 1
			check(t, h.Put(bg, object, damaged))
		},
		"cut off": func(t *testing.T, _ *Store, h *hooked, object string, data []byte) {
			check(t, h.Put(bg, object, data[1:]))
		},
		"gone": func(t *testing.T, _ *Store, h *hooked, object string, _ []byte) {
			check(t, h.Memory.Delete(bg, object))
		},
		"lost": func(t *testing.T, s *Store, _ *hooked, _ string, data []byte) {
			check(t, s.write(bg, func(x *txn) error { return x.exec(`INSERT INTO lost (hash) VALUES (?)`, raw(api.HashBlock(data))) }))
		},
	} {
		for _, tells := range []bool{false, true} {
			t.Run(fmt.Sprint(name, " tells=", tells), func(t *testing.T) {
				t.Parallel()
				s, d, h, e, data := earlier(t)
				if tells {
					s.shared().objects = hashing{h}
				}
				hash := api.HashBlock(data)
				own := s.shared().own.file(hash)
				hurt(t, s, h, h.names(t)[0], data)
				check(t, s.KeepAtMost(bg, 1))
				if _, err := os.Stat(own); err != nil {
					t.Fatal("the only good copy went:", err)
				}
				reads(t, d, e.ID, 0, data)
				check(t, s.KeepAtMost(bg, 1))
				if _, err := os.Stat(own); err == nil {
					t.Fatal("it stays although the storage has it again")
				}
				s.shared().cache.remove(hash)
				reads(t, d, e.ID, 0, data)
			})
		}
	}
}

func TestSharedKeepsFilesWhileTheStorageIsAway(t *testing.T) {
	t.Parallel()
	s, d, h, e, data := earlier(t)
	h.always(&h.before, func(call, _ string) error {
		if call == "get" {
			return remote.ErrUnavailable
		}
		return nil
	})
	if err := s.KeepAtMost(bg, 1); api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal(err)
	}
	reads(t, d, e.ID, 0, data)
	// The hash in the listing makes it unnecessary to load anything.
	s.shared().objects = hashing{h}
	check(t, s.KeepAtMost(bg, 1))
	if _, err := os.Stat(s.shared().own.file(api.HashBlock(data))); err == nil {
		t.Fatal("it is still there")
	}
}

// What the storage lost comes back from a computer that still has it.
func TestSharedMendsTheStorage(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	e := mustPut(t, c.d[0], "a.bin", 0, data)
	c.meet(t)
	check(t, c.b.Memory.Delete(bg, c.b.names(t)[0]))
	if _, err := apitest.ReadAll(bg, c.d[1], e.ID, 0); err == nil {
		t.Fatal("it is there")
	}
	check(t, c.s[1].shared().mend(bg)) // has nothing
	check(t, c.s[0].shared().mend(bg))
	c.meet(t)
	reads(t, c.d[1], e.ID, 0, data)
	names := c.b.names(t)
	check(t, c.s[0].shared().mend(bg))
	c.add(time.Hour)
	if again := c.b.names(t); len(names) != 1 || len(again) != 1 || again[0] != names[0] {
		t.Fatal("it was sent more than once:", names, again)
	}
	c.sound(t)
}
