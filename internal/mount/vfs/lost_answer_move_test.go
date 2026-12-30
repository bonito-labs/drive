package vfs

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// The mount closes before it hears that a rename went through. The news of it
// must not undo what was done here after the rename.
func TestChangePlaceAfterLostMoveAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		sent, then []string
		want       map[string]string
	}{
		"move back":      {[]string{"mv a b"}, []string{"mv b a"}, map[string]string{"a": "A", "d/": "", "d/f": "F"}},
		"save as backup": {[]string{"mv a a~"}, []string{"save a"}, map[string]string{"a": "new", "a~": "A", "d/": "", "d/f": "F"}},
		"back and gone":  {[]string{"mv a b"}, []string{"mv b a", "rm a"}, map[string]string{"d/": "", "d/f": "F"}},
		"folder":         {[]string{"mv d e"}, []string{"mv e d"}, map[string]string{"a": "A", "d/": "", "d/f": "F"}},
		"swap": {[]string{"mv a t", "mv d/f a", "mv t d/f"}, []string{"mv a t", "mv d/f a", "mv t d/f"},
			map[string]string{"a": "A", "d/": "", "d/f": "F"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := apitest.NewMem("team")
			a := newRig(t, m, "ada")
			do := func(steps []string) {
				t.Helper()
				for _, s := range steps {
					switch p := strings.Fields(s); p[0] {
					case "mv":
						a.do(a.move(p[1], p[2]))
					case "save":
						a.do(a.save(p[1], "new"))
					case "rm":
						a.do(a.remove(p[1]))
					}
				}
			}
			a.do(a.save("a", "A"))
			a.do(a.mkdir("d"))
			a.do(a.save("d/f", "F"))
			a.flush()

			a.drive.partition(true)
			do(c.sent)
			a.drive.ops = func(req api.CommitRequest) {
				if _, err := a.drive.Drive.Commit(bg, req); err != nil {
					t.Error(err)
				}
				a.drive.down.Store(true)
			}
			a.drive.down.Store(false)
			a.waitFor("the move to reach the server", a.drive.down.Load)
			do(c.then)
			a.crash()
			a.drive.ops = nil
			a.open()
			a.drive.partition(false)
			a.waitFor("news of the move", func() bool { return a.fs.Status().Seq >= a.seq(m) })
			a.flush()
			equal(t, "server", server(t, m), c.want)
			equal(t, "mount", a.tree(), c.want)
		})
	}
}
