package vfs

import (
	"context"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// planted is a drive from before repositories were refused: it gives the folder
// that was saved as dotgit the name .git.
type planted struct{ api.Drive }

func (d planted) List(ctx context.Context, o api.ListOptions) (api.EntryPage, error) {
	page, err := d.Drive.List(ctx, o)
	for i := range page.Entries {
		plant(&page.Entries[i])
	}
	return page, err
}

func (d planted) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	page, err := d.Drive.Changes(ctx, after, limit)
	for i := range page.Changes {
		plant(&page.Changes[i].Entry)
	}
	return page, err
}

func plant(e *api.Entry) {
	if e.Name == "dotgit" {
		e.Name = ".git"
	}
}

func TestStoredRepositoryIsNotShown(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	ada := newRig(t, m, "ada")
	ada.do(ada.mkdir("app"))
	ada.do(ada.mkdir("app/dotgit"))
	ada.do(ada.save("app/dotgit/config", "[core]"))
	ada.flush()

	bob := &rig{t: t, name: "bob", dir: filepath.Join(t.TempDir(), "bob")}
	bob.drive = &flaky{name: "bob", Drive: planted{m.Open(apitest.Grant{Actor: actor("bob")})}, rng: rand.New(rand.NewPCG(1, 2))}
	bob.open()
	t.Cleanup(func() { bob.fs.Close() })
	equal(t, "first listing", bob.tree(), map[string]string{"app/": ""})

	// What arrives later is hidden too, and the rest of the folder is not.
	ada.do(ada.save("app/dotgit/hook", "run"))
	ada.do(ada.save("app/main.go", "package main"))
	ada.flush()
	bob.waitRead("app/main.go", "package main")
	equal(t, "after a change", bob.tree(), map[string]string{"app/": "", "app/main.go": "package main"})
}

// aged makes the files saved so far old ones, whose delete a person has to decide.
func aged(m *apitest.Mem) {
	m.SetClock(func() time.Time { return time.Now().Add(2 * time.Hour) })
}
