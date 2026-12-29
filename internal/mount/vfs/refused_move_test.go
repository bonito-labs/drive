package vfs

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// newMoveRig has a file and a folder on the drive, and moves one of them to a
// name that needs approval.
func newMoveRig(t *testing.T, from string) (s *splitRig, here, there map[string]string) {
	t.Helper()
	s = newSplitRig(t)
	s.do(s.save("a.txt", "A"))
	s.do(s.mkdir("box"))
	s.do(s.save("box/b.txt", "B"))
	s.flush()
	_, err := s.owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", Who: []api.TokenKind{api.AgentToken}, What: []api.Act{api.ActCreate}, Where: []string{"new"}, Effect: api.RuleHold}}})
	s.do(err)
	there = map[string]string{"a.txt": "A", "box/": "", "box/b.txt": "B"}
	here = map[string]string{"new": "A", "box/": "", "box/b.txt": "B"}
	if from == "box" {
		here = map[string]string{"a.txt": "A", "new/": "", "new/b.txt": "B"}
	}
	s.do(s.move(from, "new"))
	return s, here, there
}

func (s *splitRig) edit(path, text string) {
	s.t.Helper()
	e, err := s.owner.Stat(bg, path)
	s.do(err)
	_, err = s.owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}}})
	s.do(err)
}

func (s *splitRig) reopen() {
	s.t.Helper()
	s.do(s.fs.Close())
	s.open()
	s.waitFor("news", s.fs.current.Load)
}

func TestRefusedMoveAsksOnlyAfterSave(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"a.txt", "box"} {
		for _, away := range []bool{false, true} {
			t.Run(from+map[bool]string{false: " mounted", true: " refused while closed"}[away], func(t *testing.T) {
				t.Parallel()
				s, here, there := newMoveRig(t, from)
				before := s.requests()
				id := s.one("new")
				s.quiet()
				if n := s.requests() - before; n > 1 {
					t.Fatalf("%d more requests while one waits", n)
				}
				inside, text := "a.txt", "new"
				if from == "box" {
					inside, text = "box/b.txt", "new/b.txt"
				}
				if away {
					s.do(s.fs.Close())
					s.refuse(id)
					s.edit(inside, "theirs") // news comes before the answer
					here[text], there[inside] = "theirs", "theirs"
					s.open()
				} else {
					s.refuse(id)
				}
				s.fs.checkHeld(bg)
				sent := s.requests()
				still := func(when string) {
					t.Helper()
					s.waitFor("refusal "+when, func() bool {
						st := s.fs.Status()
						return s.fs.current.Load() && len(st.Problems) == 1 && st.Problems[0] == Problem{"new", saidNoWords}
					})
					s.quiet()
					s.fs.checkHeld(bg)
					s.quiet()
					if holds := s.holds(); len(holds) != 0 || s.requests() != sent {
						t.Fatalf("%s: asked again: holds %v, %d saves, want %d", when, holds, s.requests(), sent)
					}
					equal(t, "mount "+when, s.tree(), here)
					equal(t, "drive "+when, s.drive(), there)
				}
				still("at once")

				s.do(s.save("other.txt", "other"))
				here["other.txt"], there["other.txt"] = "other", "other"
				s.waitFor("unrelated save", func() bool { return s.drive()["other.txt"] == "other" })
				sent = s.requests()
				still("after an unrelated save")

				s.reopen()
				still("after a close")
				s.crash()
				s.open()
				still("after a crash")

				ino, err := s.walk("new")
				s.do(err)
				mtime := time.Date(2025, 6, 5, 4, 3, 2, 0, time.UTC)
				_, err = s.fs.Setattr(bg, ino, fsys.SetAttr{ModTime: &mtime})
				s.do(err)
				still("after a new time")

				s.edit(inside, "more")
				here[text], there[inside] = "more", "more"
				s.waitFor("edit from elsewhere", func() bool { got, _ := s.read(text); return got == "more" })
				still("after an edit from elsewhere")

				if from == "box" {
					s.do(s.save("new/b.txt", "mine"))
					s.waitFor("edit in the folder", func() bool { return s.drive()["box/b.txt"] == "mine" })
					s.do(s.save("new/b.txt.tmp", "swapped"))
					s.do(s.move("new/b.txt.tmp", "new/b.txt"))
					s.waitFor("replaced file in the folder", func() bool { return s.drive()["box/b.txt"] == "swapped" })
					here["new/b.txt"], there["box/b.txt"] = "swapped", "swapped"
					sent = s.requests()
					still("after edits in the folder")
					text = "new/c.txt" // this one has no place on the drive without the folder
				}
				s.do(s.save(text, "again"))
				here[text] = "again"
				s.refuse(s.one("new"))
				s.fs.checkHeld(bg)
				sent = s.requests()
				still("after another save")

				s.do(s.save(text, "yes"))
				here[text] = "yes"
				s.approve(s.one("new"))
				s.flush()
				equal(t, "drive after approval", s.drive(), here)
				equal(t, "mount after approval", s.tree(), here)
			})
		}
	}
}

// Another name is another question, and the old name is none.
func TestRefusedMoveMovesOn(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"a.txt", "box"} {
		for _, to := range []string{from, "free"} {
			for _, when := range []string{"waiting", "refused"} {
				t.Run(from+" to "+to+" "+when, func(t *testing.T) {
					t.Parallel()
					s, _, _ := newMoveRig(t, from)
					id := s.one("new")
					if when == "refused" {
						s.refuse(id)
						s.fs.checkHeld(bg)
						s.reopen()
					}
					s.do(s.move("new", to))
					s.flush()
					want := map[string]string{"a.txt": "A", "box/": "", "box/b.txt": "B"}
					if to != from {
						want = map[string]string{"free": "A", "box/": "", "box/b.txt": "B"}
						if from == "box" {
							want = map[string]string{"a.txt": "A", "free/": "", "free/b.txt": "B"}
						}
					}
					equal(t, "drive", s.drive(), want)
					equal(t, "mount", s.tree(), want)
					if st := s.fs.Status(); len(st.Problems) != 0 {
						t.Fatalf("problems left: %+v", st.Problems)
					}
				})
			}
		}
	}
}

func TestApprovedMove(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"a.txt", "box"} {
		for _, away := range []bool{false, true} {
			for _, changed := range []bool{false, true} {
				t.Run(from+map[bool]string{true: " while closed"}[away]+map[bool]string{true: " after an edit"}[changed], func(t *testing.T) {
					t.Parallel()
					s, here, _ := newMoveRig(t, from)
					id := s.one("new")
					if away {
						s.do(s.fs.Close())
					} else {
						s.fs.order.Lock() // the mount hears of all this at once
					}
					if changed {
						if from == "box" {
							s.edit("box/b.txt", "theirs")
							here["new/b.txt"] = "theirs"
						} else {
							s.edit("a.txt", "theirs")
							here["new"] = "theirs"
						}
					}
					done, err := apitest.Settle(bg, s.owner, id, true)
					s.do(err)
					if away {
						s.open()
					} else {
						s.fs.order.Unlock()
					}
					s.waitFor("news", s.fs.current.Load)
					s.fs.checkHeld(bg)
					if changed {
						// The drive did not carry it out, and nobody said no.
						if done.Stale != 1 {
							t.Fatalf("approved %+v", done)
						}
						s.approve(s.one("new"))
					}
					s.flush()
					equal(t, "drive", s.drive(), here)
					equal(t, "mount", s.tree(), here)
					sent := s.requests()
					s.reopen()
					s.quiet()
					if holds := s.holds(); len(holds) != 0 || s.requests() != sent {
						t.Fatalf("asked again: %v", holds)
					}
				})
			}
		}
	}
}

// The drive would not carry out a request from before the edit.
func TestWaitingMoveFollowsEdit(t *testing.T) {
	t.Parallel()
	s, here, _ := newMoveRig(t, "a.txt")
	old := s.one("new")
	s.edit("a.txt", "theirs")
	here["new"] = "theirs"
	s.waitFor("new request", func() bool {
		list, err := s.owner.Holds(bg)
		s.do(err)
		return len(list) == 1 && list[0].ID != old
	})
	s.approve(s.one("new"))
	s.flush()
	equal(t, "drive", s.drive(), here)
	equal(t, "mount", s.tree(), here)
}

func TestMoveDecisionSurvivesDelete(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a.txt", "box"} {
		for _, when := range []string{"refused first", "refused later", "approved later"} {
			t.Run(name+" "+when, func(t *testing.T) {
				t.Parallel()
				s, _, drive := newMoveRig(t, name)
				id := s.one("new")
				if when == "refused first" {
					s.refuse(id)
					s.fs.checkHeld(bg)
				}
				s.do(s.fs.Close())
				e, err := s.owner.Stat(bg, name)
				s.do(err)
				base := e.Rev
				if name == "box" {
					info, err := s.owner.Info(bg)
					s.do(err)
					base = info.Seq
				}
				_, err = s.owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: base}}})
				s.do(err)
				delete(drive, name)
				if name == "box" {
					delete(drive, "box/")
					delete(drive, "box/b.txt")
				}
				s.open()
				s.waitFor("news", s.fs.current.Load)
				s.quiet()
				switch when {
				case "refused later":
					s.refuse(id)
					s.fs.checkHeld(bg)
				case "approved later":
					s.approve(id)
				}
				s.quiet()
				s.reopen()
				s.quiet()
				equal(t, "drive after delete", s.drive(), drive)
				if got := s.holds(); len(got) != 0 {
					t.Fatalf("asked again after deletion: %v", got)
				}
				if name == "a.txt" && s.tree()["new"] != "A" {
					t.Fatalf("missing local copy: %v", s.tree())
				}
				if name == "box" && when == "approved later" {
					if problems := s.fs.Status().Problems; len(problems) != 1 || problems[0].Message == saidNoWords {
						t.Fatalf("approval reported as a refusal: %v", problems)
					}
					s.do(s.save("new/y", "Y"))
					s.approve(s.one("new"))
					s.flush()
					drive["new/"], drive["new/y"] = "", "Y"
					equal(t, "drive after a new save", s.drive(), drive)
				}
			})
		}
	}
}

// Saving by replacement must not add a second key for the pending move.
func TestWaitingMoveAndLocalSave(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"write", "replace"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			s, _, drive := newMoveRig(t, "a.txt")
			id := s.one("new")
			s.reopen()
			before := s.requests()
			if how == "write" {
				s.do(s.save("new", "edited"))
			} else {
				s.do(s.save("save.tmp", "edited"))
				s.do(s.move("save.tmp", "new"))
			}
			s.quiet()
			equal(t, "waiting", s.holds(), map[string]string{"new": id})
			if n := s.requests(); n != before {
				t.Errorf("sent %d more requests", n-before)
			}
			s.do(s.move("new", "a.txt"))
			s.flush()
			if h := s.holds(); len(h) != 0 {
				t.Errorf("still pending: %v", h)
			}
			drive["a.txt"] = "edited"
			equal(t, "drive", s.drive(), drive)
			equal(t, "local", s.tree(), drive)
		})
	}
}
