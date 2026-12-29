package vfs

import (
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A rule can hold any change for a person, not only a delete. The save waits
// here, and nothing else does.
func TestSaveWaitsForApproval(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	who := actor("ada")
	who.Kind = api.SandboxToken
	a := &rig{t: t, name: "ada", dir: filepath.Join(t.TempDir(), "ada")}
	a.drive = &flaky{name: "ada", Drive: m.Open(apitest.Grant{Actor: who}), rng: rand.New(rand.NewPCG(1, 2))}
	a.open()
	t.Cleanup(func() { a.fs.Close() })
	owner := m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})

	problem := func() string {
		if s := a.fs.Status(); len(s.Problems) == 1 && s.Problems[0].Path == "CLAUDE.md" && len(s.Held) == 0 {
			return s.Problems[0].Message
		}
		return ""
	}
	one := func() string {
		t.Helper()
		list, err := owner.Holds(bg)
		if err != nil || len(list) != 1 || len(list[0].Paths) != 1 {
			t.Fatalf("holds %+v, %v", list, err)
		}
		return list[0].ID
	}
	save := func(text string) {
		t.Helper()
		a.do(a.save("CLAUDE.md", text))
		a.do(a.save("other.md", text))
		time.Sleep(20 * time.Millisecond) // a flush also sends a file that is being saved
		begin := time.Now()
		if left := a.fs.Flush(bg); left != 1 || time.Since(begin) > 5*time.Second {
			t.Fatalf("%d changes left after %s", left, time.Since(begin))
		}
		if got := problem(); !strings.Contains(got, "approve") {
			t.Fatalf("status says %q: %+v", got, a.fs.Status())
		}
		if got := server(t, m)["other.md"]; got != text {
			t.Fatalf("the other file waits too: %q", got)
		}
	}

	save("one")
	save("two") // asks for the new content, not for both
	if _, err := apitest.Settle(bg, owner, one(), true); err != nil {
		t.Fatal(err)
	}
	a.fs.checkHeld(bg)
	a.flush()
	equal(t, "after approval", server(t, m), map[string]string{"CLAUDE.md": "two", "other.md": "two"})

	save("three")
	if _, err := apitest.Settle(bg, owner, one(), false); err != nil {
		t.Fatal(err)
	}
	a.fs.checkHeld(bg)
	for _, when := range []string{"at once", "after a restart"} {
		a.waitFor("the refusal, "+when, func() bool { return problem() == saidNoWords })
		if left := a.fs.Flush(bg); left != 1 {
			t.Fatalf("%s: %d left", when, left)
		}
		if got, _ := a.read("CLAUDE.md"); got != "three" {
			t.Fatalf("%s: here it is %q now", when, got)
		}
		if list, _ := owner.Holds(bg); len(list) > 0 {
			t.Fatalf("%s: asked again: %+v", when, list)
		}
		a.crash()
		a.open()
	}
	save("four")
	one()
}
