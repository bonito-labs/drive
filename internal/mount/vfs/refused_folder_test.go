package vfs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// quiet gives everything that could go out the time to do so.
func (s *splitRig) quiet() {
	ctx, cancel := context.WithTimeout(bg, 500*time.Millisecond)
	defer cancel()
	s.fs.Flush(ctx)
}

func (s *splitRig) one(path string) string {
	s.t.Helper()
	s.waitFor("approval for "+path, func() bool {
		st := s.fs.Status()
		return len(st.Problems) == 1 && st.Problems[0].Path == path && st.Problems[0].Message != saidNoWords
	})
	s.quiet()
	holds := s.holds()
	if len(holds) != 1 || holds[path] == "" {
		s.t.Fatalf("holds %v, want one for %s", holds, path)
	}
	return holds[path]
}

func (s *splitRig) refuse(id string) {
	s.t.Helper()
	_, err := apitest.Settle(bg, s.owner, id, false)
	s.do(err)
}

func (s *splitRig) requests() int {
	s.wire.mu.Lock()
	defer s.wire.mu.Unlock()
	return len(s.wire.saves)
}

func newFolderRig(t *testing.T, where ...string) (*splitRig, map[string]string) {
	t.Helper()
	s := newSplitRig(t, where...)
	s.fs.order.Lock()
	s.do(s.mkdir("box"))
	s.do(s.save("box/a.txt", "A"))
	s.do(s.mkdir("box/sub"))
	s.do(s.save("box/sub/b.txt", "B"))
	s.push()
	s.fs.order.Unlock()
	return s, map[string]string{"box/": "", "box/a.txt": "A", "box/sub/": "", "box/sub/b.txt": "B"}
}

func TestRefusedFolderAsksOnlyAfterSave(t *testing.T) {
	t.Parallel()
	for _, away := range []bool{false, true} {
		t.Run(map[bool]string{false: "mounted", true: "refused while closed"}[away], func(t *testing.T) {
			t.Parallel()
			s, want := newFolderRig(t, "box")
			id := s.one("box")
			if away {
				s.do(s.fs.Close())
			}
			s.refuse(id)
			if away {
				s.open()
			}
			s.fs.checkHeld(bg)
			sent := s.requests()
			still := func(when string) {
				t.Helper()
				s.waitFor("refusal "+when, func() bool {
					st := s.fs.Status()
					return s.fs.current.Load() && len(st.Problems) == 1 && st.Problems[0] == Problem{"box", saidNoWords}
				})
				s.quiet()
				if holds := s.holds(); len(holds) != 0 || s.requests() != sent {
					t.Fatalf("%s: asked again: holds %v, %d saves, want %d", when, holds, s.requests(), sent)
				}
				equal(t, when, s.tree(), want)
			}
			still("at once")

			s.do(s.save("other.txt", "other"))
			want["other.txt"] = "other"
			s.waitFor("unrelated save", func() bool { return s.drive()["other.txt"] == "other" })
			sent = s.requests()
			equal(t, "drive", s.drive(), map[string]string{"other.txt": "other"})

			s.do(s.fs.Close())
			s.open()
			still("after a close")
			s.crash()
			s.open()
			still("after a crash")

			box, err := s.walk("box")
			s.do(err)
			mtime := time.Date(2025, 6, 5, 4, 3, 2, 0, time.UTC)
			_, err = s.fs.Setattr(bg, box, fsys.SetAttr{ModTime: &mtime})
			s.do(err)
			_, err = s.read("box/a.txt")
			s.do(err)
			still("after a look and a new folder time")

			s.do(s.save("box/sub/.DS_Store", "local"))
			want["box/sub/.DS_Store"] = "local"
			still("after a local-only save")
			s.do(s.remove("box/sub/.DS_Store"))
			delete(want, "box/sub/.DS_Store")

			for _, path := range []string{"box/a.txt", "box/sub/b.txt", "box/new.txt", "box/sub/d/"} {
				if dir, ok := strings.CutSuffix(path, "/"); ok {
					s.do(s.mkdir(dir))
					want[path] = ""
				} else {
					s.do(s.save(path, "again"))
					want[path] = "again"
				}
				s.refuse(s.one("box"))
				s.fs.checkHeld(bg)
				sent = s.requests()
				still("after another save, " + path)
			}

			s.do(s.save("box/a.txt", "yes"))
			want["box/a.txt"] = "yes"
			s.approve(s.one("box"))
			s.flush()
			equal(t, "drive after approval", s.drive(), want)
			equal(t, "mount after approval", s.tree(), want)
		})
	}
}

func TestApprovedFolderGoesOut(t *testing.T) {
	t.Parallel()
	s, want := newFolderRig(t, "box")
	s.approve(s.one("box"))
	s.flush()
	equal(t, "drive", s.drive(), want)
	equal(t, "mount", s.tree(), want)
	s.do(s.fs.Close())
	s.open()
	s.flush()
	if holds := s.holds(); len(holds) != 0 {
		t.Fatalf("asked again: %v", holds)
	}
	equal(t, "drive after a restart", s.drive(), want)
}

// A new name is a new question, and so is moving something into the folder.
func TestRefusedFolderAsksAfterMove(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ from, to, asks string }{{"box", "case", "case"}, {"other.txt", "box/other.txt", "box"}} {
		t.Run(c.from, func(t *testing.T) {
			t.Parallel()
			s, want := newFolderRig(t, "box", "case")
			s.do(s.save("other.txt", "other"))
			s.waitFor("unrelated save", func() bool { return s.drive()["other.txt"] == "other" })
			s.refuse(s.one("box"))
			s.fs.checkHeld(bg)
			s.do(s.move(c.from, c.to))
			s.approve(s.one(c.asks))
			s.flush()
			if want = map[string]string{"box/": "", "box/a.txt": "A", "box/sub/": "", "box/sub/b.txt": "B", "box/other.txt": "other"}; c.from == "box" {
				want = map[string]string{"case/": "", "case/a.txt": "A", "case/sub/": "", "case/sub/b.txt": "B", "other.txt": "other"}
			}
			equal(t, "drive", s.drive(), want)
			equal(t, "mount", s.tree(), want)
		})
	}
}
