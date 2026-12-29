package store

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

func commitAll(t *testing.T, d api.Drive, ops []api.Op) {
	t.Helper()
	for len(ops) > 0 {
		n := min(len(ops), api.MaxOps)
		must(t, commitOps(d, ops[:n]...))
		ops = ops[n:]
	}
}

func smallFile(p string) api.Op { return put(p, &api.Content{Size: 1, Inline: []byte("v")}) }

func seqOf(t *testing.T, d api.Drive) int64 {
	t.Helper()
	info, err := d.Info(bg)
	must(t, err)
	return info.Seq
}

// Whichever of the walk and the search ends first, the longest path below every
// folder has to come out to the byte.
func TestPathCheckIsExact(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 1))
			_, d := person(t, fresh(t))
			name := func(i int) string {
				letter := []string{"x", "é", "é", "日", "😀"}[r.IntN(5)]
				return fmt.Sprint(i) + strings.Repeat(letter, r.IntN(240/len(letter)))
			}
			folders := []string{"wide", "gone", "gone/in"}
			ops := []api.Op{{Kind: api.OpMkdir, Path: "wide"}, smallFile("gone/in/" + strings.Repeat("g", 250))}
			for i := range 60 {
				p := folders[r.IntN(len(folders))] + "/" + name(i)
				if len(p) > 3000 {
					continue
				}
				folders = append(folders, p)
				ops = append(ops, api.Op{Kind: api.OpMkdir, Path: p})
			}
			for i := range 500 {
				in := "wide"
				if i%2 == 0 {
					in = folders[r.IntN(len(folders))]
				}
				ops = append(ops, smallFile(in+"/"+name(1000+i)))
			}
			commitAll(t, d, ops)
			gone, err := d.Stat(bg, "gone/in")
			must(t, err)
			must(t, commitOps(d, api.Op{Kind: api.OpDelete, ID: gone.ID, Base: seqOf(t, d)}))
			move(t, d, "wide", "wider")

			must(t, d.(*Drive).view(bg, func(a access) error {
				type place struct{ id, path string }
				var all []place
				if _, err := a.tree.walk(node{Entry: api.Entry{ID: api.RootID}}, "", true, func(n node) (bool, error) {
					all = append(all, place{n.ID, n.Path})
					return true, nil
				}); err != nil {
					return err
				}
				searched := pathCheck{tree: a.tree}
				if err := searched.search(math.MaxInt); err != nil {
					return err
				}
				shared, ended := pathCheck{tree: a.tree}, 0
				for _, f := range all {
					longest := 0
					for _, e := range all {
						if strings.HasPrefix(e.path, f.path+"/") {
							longest = max(longest, len(e.path)-len(f.path))
						}
					}
					if longest == 0 {
						continue
					}
					for _, way := range []struct {
						name  string
						check pathCheck
					}{
						{"in turns", pathCheck{tree: a.tree}},
						{"walk", pathCheck{tree: a.tree, rows: math.MinInt}},
						{"search", searched},
						{"later", shared},
					} {
						for over, want := range []bool{false, true} {
							long, err := way.check.longBelow(f.id, names.MaxPath-longest+over)
							if err != nil {
								return err
							}
							if long != want {
								t.Errorf("%s, %d over: %v for %d bytes below %.40q", way.name, over, long, longest, f.path)
							}
						}
						if way.name == "in turns" && way.check.indexed {
							ended++
						}
						if way.name == "later" {
							shared = way.check
						}
					}
				}
				if ended == 0 {
					t.Error("the search never ended first")
				}
				return nil
			}))
		})
	}
}

// A drive with many folders may not lose the search, and a small folder in it
// may not pay for all of them.
func TestPathCheckTakesTheShorterWay(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	_, d := person(t, fresh(t))
	ops := []api.Op{smallFile("small/in/a.txt")}
	for i := range 1200 {
		for j := range 5 {
			ops = append(ops, smallFile(fmt.Sprintf("big/%04d/%d.txt", i, j)))
		}
	}
	commitAll(t, d, ops)
	must(t, d.(*Drive).view(bg, func(a access) error {
		for folder, want := range map[string]bool{"big": true, "small": false} {
			n, ok, err := a.tree.find(folder)
			if err != nil || !ok {
				t.Fatal(folder, ok, err)
			}
			check := pathCheck{tree: a.tree}
			long, err := check.longBelow(n.ID, 10)
			if err != nil {
				return err
			}
			if long || check.indexed != want {
				t.Errorf("%s: too long %v, search ended %v", folder, long, check.indexed)
			}
		}
		return nil
	}))
}

func TestWideFoldersKeepPathsShort(t *testing.T) {
	a, d := person(t, fresh(t))
	branch := strings.Repeat("/"+strings.Repeat("é", 127)+"x", 15) // 3840 bytes
	var ops []api.Op
	for _, top := range []string{"one", "two"} {
		for i := range 300 {
			ops = append(ops, smallFile(fmt.Sprintf("%s/%d.txt", top, i)))
		}
	}
	ops = append(ops, smallFile("two"+branch+"/"+strings.Repeat("z", 252))) // 4096
	commitAll(t, d, ops)
	at := func(p string) api.Entry {
		t.Helper()
		e, err := d.Stat(bg, p)
		must(t, err)
		return e
	}
	to := func(e api.Entry, p string) api.Op { return api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: p} }
	refused := func(err error, op int) {
		t.Helper()
		var refusal *api.Error
		if !errors.As(err, &refusal) || refusal.Code != api.CodeBadName || refusal.Op != op {
			t.Fatalf("want bad_name for op %d, got %v", op, err)
		}
	}

	// The search that the first folder ended also has to serve the second.
	one, two := at("one"), at("two")
	refused(commitOps(d, smallFile("new.txt"), to(one, "longer"), to(two, "twos")), 2)
	must(t, commitOps(d, to(one, "longer"), to(two, "twos"), to(two, "owt")))
	two = at("owt")

	two = apply(t, d, api.Op{Kind: api.OpDelete, ID: two.ID, Base: seqOf(t, d)})
	back := api.Op{Kind: api.OpRestore, ID: two.ID, Base: two.Rev, To: "back"}
	refused(commitOps(d, back), 0)
	back.To = "two"
	must(t, commitOps(d, back))

	// The draft and the drive each fit, but not together.
	end := at("two" + branch + "/" + strings.Repeat("z", 252))
	must(t, commitOps(d, to(end, "two"+branch+"/z")))
	draft, on := drafted(t, a, d, "x")
	inDraft, err := on.Stat(bg, "two")
	must(t, err)
	refused(commitOps(on, to(inDraft, strings.Repeat("w", 255))), 0)
	must(t, commitOps(on, to(inDraft, "three")))
	end = at("two" + branch + "/z")
	must(t, commitOps(d, to(end, "two"+branch+"/"+strings.Repeat("z", 252))))
	review, err := a.UpdateDraft(bg, draft.ID)
	must(t, err)
	before := seqOf(t, d)
	_, err = a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Key: api.NewKey(), Seq: review.Seq, Base: review.Base})
	refused(err, 0)
	if seqOf(t, d) != before {
		t.Fatal("a refused accept changed the drive")
	}
}

// One byte decides whether the names of files can be left unread.
func TestPathCheckReadsNamesWhenTheyMatter(t *testing.T) {
	_, d := person(t, fresh(t))
	must(t, commitOps(d, smallFile("edge/"+strings.Repeat("é", 127)+"x")))
	edge, err := d.Stat(bg, "edge")
	must(t, err)
	must(t, d.(*Drive).view(bg, func(a access) error {
		for room, want := range map[int]bool{names.MaxName: false, names.MaxName - 1: true} {
			check := pathCheck{tree: a.tree}
			long, err := check.longBelow(edge.ID, names.MaxPath-1-room)
			if err != nil {
				return err
			}
			if long != want {
				t.Errorf("room for %d bytes: too long %v", room, long)
			}
		}
		return nil
	}))
}
