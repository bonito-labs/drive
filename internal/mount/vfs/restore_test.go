package vfs

import (
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

func TestServerPutBackFromABackup(t *testing.T) {
	first, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Close() })
	owner, err := first.Setup(bg, "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	drive := func(s *store.Store) api.Drive {
		a, err := s.Account(owner.Secret, "")
		if err != nil {
			t.Fatal(err)
		}
		d, err := a.Open(bg, "team")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	a, err := first.Account(owner.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateDrive(bg, "team"); err != nil {
		t.Fatal(err)
	}

	mounted := func(name string, d api.Drive) *rig {
		r := &rig{t: t, name: name, dir: filepath.Join(t.TempDir(), name), drive: &flaky{name: name, Drive: d}}
		r.open()
		t.Cleanup(func() {
			if r.fs != nil {
				r.fs.Close()
			}
		})
		return r
	}
	try := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r, away := mounted("ada", drive(first)), mounted("closed", drive(first))
	try(away.save("replaced.txt", "long ago"))
	try(away.save("removed.txt", "long ago"))
	away.flush()
	try(away.fs.Close())
	away.fs = nil
	r.waitRead("replaced.txt", "long ago")
	r.waitRead("removed.txt", "long ago")
	try(r.save("replaced.txt", "since then"))
	try(r.remove("removed.txt"))
	try(r.save("same.txt", "same"))
	try(r.save("edited.txt", "old"))
	try(r.save("deleted.txt", "back again"))
	r.flush()
	backup := filepath.Join(t.TempDir(), "backup")
	_, err = first.Backup(bg, backup, true)
	try(err)

	try(r.save("edited.txt", "new"))
	try(r.save("new.txt", "made after the backup"))
	try(r.save("empty.txt", ""))
	try(r.mkdir("bare"))
	try(r.mkdir("folder"))
	try(r.save("folder/deep.txt", "in a new folder"))
	try(r.save("folder/marker", ""))
	try(r.remove("deleted.txt"))
	r.flush()
	try(r.fs.Close())

	home := filepath.Join(t.TempDir(), "again")
	_, err = store.Restore(bg, backup, home, store.RestoreOptions{})
	try(err)
	second, err := store.Open(home, store.Options{})
	try(err)
	t.Cleanup(func() { second.Close() })
	d := drive(second)
	want := map[string]string{
		"same.txt": "same", "edited.txt": "new", "deleted.txt": "back again", "replaced.txt": "since then", "new.txt": "made after the backup",
		"empty.txt": "", "bare/": "", "folder/": "", "folder/deep.txt": "in a new folder", "folder/marker": "",
	}
	for _, r := range []*rig{r, away} {
		r.drive = &flaky{name: r.name, Drive: d}
		r.open()
		r.waitRead("deleted.txt", "back again")
		r.flush()
		equal(t, r.name, r.tree(), want)
	}
	page, err := d.List(bg, api.ListOptions{Recursive: true})
	try(err)
	if len(page.Entries) != len(want) {
		t.Errorf("the server has %v", page.Entries)
	}
}
