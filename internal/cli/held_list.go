package cli

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

// A held delete of more files than maxListed is shown as counts of at most maxFolders folders.
const maxListed, maxFolders = 50, 12

func listDeletes(ctx context.Context, env Env, server, id string) error {
	d, hold, _, err := findHold(ctx, env, server, id)
	if err != nil {
		return err
	}
	shown, err := d.Held(ctx, hold.ID)
	if err != nil {
		return err
	}
	out := bufio.NewWriter(env.Stdout)
	if shown.Would == nil { // this access cannot decide
		if hold.Reason == api.HeldByRule {
			fmt.Fprintln(env.Stderr, "This access is not shown what a yes would delete. Ask a person who may change this drive, as only they can decide this.")
			return nil
		}
		for _, p := range shown.Hold.Paths {
			fmt.Fprintln(out, clean(p))
		}
		if n := len(shown.Hold.Paths); n < shown.Hold.Files {
			fmt.Fprintf(env.Stderr, "These are %d of the %d files it asked to delete, and this access is not shown the rest. ", n, shown.Hold.Files)
		}
		fmt.Fprintln(env.Stderr, "Ask a person who may change this drive, as only they can decide this.")
		return out.Flush()
	}
	for _, p := range shown.Goes {
		fmt.Fprintln(out, clean(p))
	}
	total := shown.Would.Files
	if total == 0 {
		showDeletedFolders(env.Stderr, shown)
		fmt.Fprintf(env.Stderr, "This change deletes no files. To see it: bonito approve %s\n", clean(id))
	}
	if more := total - len(shown.Goes); more > 0 {
		fmt.Fprintf(env.Stderr, "These are the first %d. There are %d more.\n", len(shown.Goes), more)
	}
	return out.Flush()
}

type folderCount struct {
	path  string // "" for the top
	files int    // at any depth
	own   int    // right in it
	below map[string]*folderCount
	split bool // the folders below are counted by themselves
}

func (f *folderCount) String() string {
	switch {
	case f.path == "" && f.split:
		return countFiles(f.files) + " in no folder"
	case f.path == "":
		return countFiles(f.files) + " in all of the drive"
	case f.split:
		return countFiles(f.files) + " directly in " + clean(f.path)
	}
	return countFiles(f.files) + " in " + clean(f.path)
}

// byFolder says in which folders the files are, as deep as most groups allow.
func byFolder(files []string, most int) []*folderCount {
	top := &folderCount{below: map[string]*folderCount{}}
	for _, p := range files {
		at := top
		parts := strings.Split(p, "/")
		for _, name := range parts[:len(parts)-1] {
			at.files++
			next := at.below[name]
			if next == nil {
				next = &folderCount{path: strings.TrimPrefix(at.path+"/"+name, "/"), below: map[string]*folderCount{}}
				at.below[name] = next
			}
			at = next
		}
		at.files++
		at.own++
	}
	groups := []*folderCount{top}
	for {
		slices.SortFunc(groups, func(a, b *folderCount) int {
			return cmp.Or(cmp.Compare(b.files, a.files), strings.Compare(a.path, b.path))
		})
		i := slices.IndexFunc(groups, func(f *folderCount) bool {
			return len(f.below) > 0 && len(groups)-1+len(f.below)+min(f.own, 1) <= most
		})
		if i < 0 {
			return groups
		}
		f := groups[i]
		groups = slices.Delete(groups, i, i+1)
		for _, b := range f.below {
			groups = append(groups, b)
		}
		if f.own > 0 {
			groups = append(groups, &folderCount{path: f.path, files: f.own, split: true})
		}
	}
}
