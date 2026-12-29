package vfs

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// newMixedRig has these files on the drive, and a rule for creating or changing those in where.
func newMixedRig(t *testing.T, files []string, where ...string) *splitRig {
	t.Helper()
	s := newSplitRig(t)
	s.together(files...)
	s.flush()
	_, err := s.owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate, api.ActEdit}, Where: where, Effect: api.RuleHold}}})
	s.do(err)
	s.wire.mu.Lock()
	s.wire.saves = nil
	s.wire.mu.Unlock()
	return s
}

// atOnce does several things here that go out in one commit.
func (s *splitRig) atOnce(do ...error) {
	s.t.Helper()
	for _, err := range do {
		s.do(err)
	}
	s.push()
}

func (s *splitRig) edited() {
	s.t.Helper()
	s.fs.order.Lock()
	defer s.fs.order.Unlock()
	s.atOnce(s.save("doc.txt", "changed"), s.save("new.txt", "new"))
}

// commits is what each save did, with a star if the mount asked to split it.
func (s *splitRig) commits() string {
	s.wire.mu.Lock()
	defer s.wire.mu.Unlock()
	var out []string
	for _, q := range s.wire.saves {
		var ops []string
		for _, op := range q.Ops {
			what := string(op.Kind)
			if op.Kind == api.OpPut && op.ID != "" {
				what = "edit"
			}
			ops = append(ops, what)
		}
		slices.Sort(ops)
		if q.SplitRuleHold {
			ops = append(ops, "*")
		}
		out = append(out, strings.Join(ops, "+"))
	}
	slices.Sort(out[min(1, len(out)):])
	return strings.Join(out, " ")
}

func (s *splitRig) drive() map[string]string {
	s.t.Helper()
	page, err := s.owner.List(bg, api.ListOptions{Recursive: true})
	s.do(err)
	out := map[string]string{}
	for _, e := range page.Entries {
		if e.Kind == api.Folder {
			out[e.Path+"/"] = ""
			continue
		}
		data, err := apitest.ReadAll(bg, s.owner, e.ID, e.Rev)
		s.do(err)
		out[e.Path] = string(data)
	}
	return out
}

func (s *splitRig) asked() string {
	s.t.Helper()
	return strings.Join(slices.Sorted(maps.Keys(s.holds())), " ")
}

func (s *splitRig) approveAll() {
	s.t.Helper()
	for _, id := range s.holds() {
		s.approve(id)
	}
	s.flush()
}

// Someone else waits for the same edit and new file in one hold. Saving or
// deleting one of the two here leaves that hold alone.
func TestMixedLeavesSharedHold(t *testing.T) {
	t.Parallel()
	for _, where := range []string{"new.txt", "doc.txt", "*.txt"} {
		for _, then := range []string{"nothing", "save doc.txt", "save new.txt", "delete doc.txt", "delete new.txt"} {
			t.Run(where+", "+then, func(t *testing.T) {
				t.Parallel()
				s := newMixedRig(t, []string{"doc.txt"}, where)
				var pair api.CommitRequest
				var id string
				waits := func(when string) {
					t.Helper()
					hash, err := pair.RequestHash()
					s.do(err)
					var held *api.Error
					_, err = s.agent.Commit(bg, api.CommitRequest{Key: pair.Key, AnswerFor: hash[:]})
					if !errors.As(err, &held) || held.Code != api.CodeHeld || held.Hold != id {
						t.Fatalf("the other save lost its hold %s, %s: %v", id, when, err)
					}
				}
				s.wire.first = func(q api.CommitRequest) {
					pair = api.CommitRequest{Key: api.NewKey(), Session: "other", Ops: q.Ops}
					var held *api.Error
					if _, err := s.agent.Commit(bg, pair); errors.As(err, &held) {
						id = held.Hold
					}
				}
				s.edited()
				s.settle()
				if len(pair.Ops) != 2 || id == "" {
					t.Fatalf("the other save has hold %q for %+v", id, pair.Ops)
				}
				waits("sent here")
				verb, file, _ := strings.Cut(then, " ")
				switch verb {
				case "save":
					s.do(s.save(file, "again"))
				case "delete":
					s.do(s.remove(file))
				}
				s.settle()
				waits(then)
			})
		}
	}
}

// Each file waits for itself, and what no rule holds is saved at once.
func TestMixedAsksSeparately(t *testing.T) {
	t.Parallel()
	was, both := map[string]string{"doc.txt": "doc.txt"}, map[string]string{"doc.txt": "changed", "new.txt": "new"}
	for _, c := range []struct {
		where, holds string
		drive        map[string]string
	}{
		{"new.txt", "new.txt", map[string]string{"doc.txt": "changed"}},
		{"doc.txt", "doc.txt", map[string]string{"doc.txt": "doc.txt", "new.txt": "new"}},
		{"*.txt", "doc.txt new.txt", was},
		{"none", "", both},
	} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, older drive %t", c.where, old), func(t *testing.T) {
				t.Parallel()
				s := newMixedRig(t, []string{"doc.txt"}, c.where)
				s.wire.old = old
				s.edited()
				s.settle()
				sent, withdrawn := "edit+put+*", 0
				if c.holds != "" {
					if sent += " edit put"; old {
						withdrawn = 1
					}
				}
				s.check("sent", s.commits(), sent)
				s.check("holds", s.asked(), c.holds)
				equal(t, "drive", s.drive(), c.drive)
				if s.wire.settled != 0 || s.wire.withdrawn != withdrawn {
					t.Fatalf("settled %d holds, withdrew %d, want %d withdrawals", s.wire.settled, s.wire.withdrawn, withdrawn)
				}
				s.approveAll()
				equal(t, "drive, approved", s.drive(), both)
				equal(t, "mount", s.tree(), both)
			})
		}
	}
}

// The first answer is lost, and the new file is deleted here before the next.
func TestMixedAnswerLost(t *testing.T) {
	t.Parallel()
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopened %t", reopen), func(t *testing.T) {
			t.Parallel()
			s := newMixedRig(t, []string{"doc.txt"}, "*.txt")
			s.wire.mu.Lock()
			s.wire.lose = true
			s.wire.mu.Unlock()
			s.edited()
			s.waitFor("save", func() bool { return s.commits() != "" })
			s.do(s.remove("new.txt"))
			if reopen {
				s.crash()
			}
			s.wire.mu.Lock()
			s.wire.lose = false
			s.wire.mu.Unlock()
			if reopen {
				s.open()
				s.waitFor("news", s.fs.current.Load)
			}
			s.settle()
			s.check("holds", s.asked(), "doc.txt")
			s.approveAll()
			equal(t, "drive", s.drive(), map[string]string{"doc.txt": "changed"})
			equal(t, "mount", s.tree(), map[string]string{"doc.txt": "changed"})
		})
	}
}

// Changes that need each other are not asked for one by one.
func TestMixedStaysTogether(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, sent string
		do         func(*splitRig) error
	}{
		{"a folder for the new file", "edit+mkdir+put", func(s *splitRig) error { return errors.Join(s.mkdir("box"), s.save("box/new.txt", "new")) }},
		{"a renamed file", "edit+move+put", func(s *splitRig) error {
			return errors.Join(s.move("other.txt", "moved.txt"), s.save("new.txt", "new"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newMixedRig(t, []string{"doc.txt", "other.txt"}, "none")
			s.fs.order.Lock()
			s.atOnce(s.save("doc.txt", "changed"), c.do(s))
			s.fs.order.Unlock()
			s.flush()
			s.check("sent", s.commits(), c.sent)
			equal(t, "drive", s.drive(), s.tree())
		})
	}
}
