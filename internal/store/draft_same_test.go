package store

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

const areas = 5

// editArea changes something in one folder, or in one part of a file that all share.
func editArea(d api.Drive, rng *rand.Rand, area, step int) error {
	folder := fmt.Sprintf("area%d", area)
	page, err := d.List(bg, api.ListOptions{Folder: folder, Recursive: true})
	if err != nil {
		return err
	}
	slices.SortFunc(page.Entries, func(a, b api.Entry) int { return strings.Compare(a.Path, b.Path) })
	var files, folders []api.Entry
	folders = append(folders, api.Entry{Path: folder})
	for _, e := range page.Entries {
		if e.Kind == api.File {
			files = append(files, e)
		} else {
			folders = append(folders, e)
		}
	}
	info, err := d.Info(bg)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("written in step %d\n", step)
	put := func(path string, base int64, data string) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Base: base, Content: &api.Content{Size: int64(len(data)), Inline: []byte(data)}}
	}
	fresh := func() string {
		return fmt.Sprintf("%s/%c%d", folders[rng.IntN(len(folders))].Path, 'a'+rune(rng.IntN(3)), step)
	}
	var ops []api.Op
	switch x := rng.IntN(10); {
	case x < 2:
		ops = append(ops, put(fresh()+".txt", 0, text))
	case x < 4:
		shared, err := d.Stat(bg, "shared.md")
		if err != nil {
			return err
		}
		data, err := apitest.ReadAll(bg, d, shared.ID, 0)
		if err != nil {
			return err
		}
		head := fmt.Sprintf("## Part %d\n\n", area)
		ops = append(ops, put("shared.md", shared.Rev, strings.Replace(string(data), head, head+text, 1)))
	case x < 5:
		ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fresh()})
	case x < 7 && len(files) > 0:
		e := files[rng.IntN(len(files))]
		ops = append(ops, put(e.Path, e.Rev, text))
	case x < 8 && len(page.Entries) > 0:
		e := page.Entries[rng.IntN(len(page.Entries))]
		base := e.Rev
		if e.Kind == api.Folder {
			base = info.Seq
		}
		ops = append(ops, api.Op{Kind: api.OpDelete, ID: e.ID, Base: base})
	case len(page.Entries) > 0:
		e, to := page.Entries[rng.IntN(len(page.Entries))], fresh()
		if strings.HasPrefix(to, e.Path+"/") {
			return nil
		}
		ops = append(ops, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
	default:
		return nil
	}
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops, Deletes: api.GuardMeant})
	return err
}

func contents(d api.Drive) (map[string]string, error) {
	all := map[string]string{}
	page, err := d.List(bg, api.ListOptions{Recursive: true})
	for _, e := range page.Entries {
		all[e.Path] = string(e.Kind) + e.CID
	}
	return all, err
}

// Work in drafts that nobody else's work touches ends as if it had been done on
// the drive, however it is updated and accepted in between.
func TestDraftsMakeNoDifference(t *testing.T) {
	t.Parallel()
	accepts, steps := 0, 0
	fzSeeds(t, 1, func(seed uint64) bool {
		s, a, drive := owned(t, t.TempDir(), newClock().now)
		defer s.Close()
		info, err := a.CreateDrive(bg, "plain")
		if err != nil {
			t.Fatal(err)
		}
		plain, err := a.Open(bg, info.ID)
		if err != nil {
			t.Fatal(err)
		}
		text := "# Shared\n"
		for area := range areas {
			text += fmt.Sprintf("\n## Part %d\n\nThe end of part %d.\n", area, area)
		}
		for _, d := range []api.Drive{drive, plain} {
			ops := []api.Op{{Kind: api.OpPut, Path: "shared.md", Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}}
			for area := range areas {
				ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("area%d", area)})
			}
			if _, err := d.Commit(bg, api.CommitRequest{Key: "start", Ops: ops}); err != nil {
				t.Fatal(err)
			}
		}
		rng := rand.New(rand.NewPCG(seed, 11))
		where := make([]api.Drive, areas) // the last one stays the drive
		ids := make([]string, areas)
		for i := range areas {
			if where[i] = drive; i < areas-1 {
				draft, on := drafted(t, a, drive, fmt.Sprint("d", i))
				where[i], ids[i] = on, draft.ID
			}
		}
		accept := func(area int) error {
			r, err := a.UpdateDraft(bg, ids[area])
			if err != nil {
				return err
			}
			req := api.AcceptRequest{Key: api.NewKey(), Seq: r.Seq, Base: r.Base}
			done, err := a.AcceptDraft(bg, ids[area], req)
			if err == nil && len(done.Left) > 0 {
				return fmt.Errorf("left %+v", done.Left)
			}
			accepts++
			return err
		}
		for step := range 120 {
			area, of := rng.IntN(areas), rng.Uint64()
			for i, d := range []api.Drive{where[area], plain} {
				if err := editArea(d, rand.New(rand.NewPCG(of, 1)), area, step); err != nil {
					t.Errorf("seed %d, step %d, drive %d: %v", seed, step, i, err)
					return false
				}
			}
			steps++
			var err error
			switch x := rng.IntN(20); {
			case area == areas-1:
			case x < 3:
				_, err = a.UpdateDraft(bg, ids[area])
			case x < 5:
				err = accept(area)
			}
			if err != nil {
				t.Errorf("seed %d, step %d: %v", seed, step, err)
				return false
			}
		}
		for area := range areas - 1 {
			if err := accept(area); err != nil {
				t.Errorf("seed %d, area %d: %v", seed, area, err)
				return false
			}
		}
		got, err := contents(drive)
		if err != nil {
			t.Fatal(err)
		}
		want, err := contents(plain)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Errorf("seed %d: with drafts\n%v\nand without\n%v", seed, got, want)
			return false
		}
		return true
	})
	t.Logf("%d steps, %d accepts", steps, accepts)
}
