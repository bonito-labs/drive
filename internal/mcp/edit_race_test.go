package mcp

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestEditAlreadyMadeByAnotherWriter(t *testing.T) {
	for _, tc := range []struct{ name, extra string }{
		{"short", ""},
		{"long", strings.Repeat("more detail\n", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := apitest.NewMem("test")
			d := m.Open(ada)
			put(t, d, "release.txt", "release notes\nstatus = draft\nchannel = stable\nsize = 10\n")
			put(t, d, "b.go", "package app\nconst build = 1\n")
			// Ada makes the same edit to release.txt and a separate change before our commit.
			theirs := "release notes\nstatus = approved\nchannel = stable\nsize = 20\n" + tc.extra
			a := connect(t, &racing{Drive: m.Open(bot), before: func() {
				put(t, d, "release.txt", theirs)
			}})
			a.ok("grep", in{"pattern": "status"}, "release.txt")
			a.ok("read", in{"path": "release.txt"}, "rev 1")
			got := a.ok("change", in{"changes": []in{
				{"action": "edit", "path": "release.txt", "old_text": "status = draft", "new_text": "status = approved"},
				{"action": "edit", "path": "b.go", "old_text": "build = 1", "new_text": "build = 2"},
			}}, "release.txt already holds this change, made by Ada, rev 3", "Edited b.go, rev 4")
			want(t, content(t, d, "release.txt"), theirs)
			want(t, content(t, d, "b.go"), "package app\nconst build = 2\n")
			e, err := d.Stat(t.Context(), "release.txt")
			if err != nil {
				t.Fatal(err)
			}
			want(t, e.Rev, 3)

			if tc.extra != "" {
				if !strings.Contains(got, "read it with since 1") {
					t.Errorf("missing instructions for seeing the rest of Ada's change:\n%s", got)
				}
				a.refused("write", in{"path": "release.txt", "content": "release notes\n"})
				want(t, content(t, d, "release.txt"), theirs)
				a.ok("read", in{"path": "release.txt", "since": 1}, "rev 3", "size = 20", "more detail")
			} else if strings.Count(got, "4 now\tsize = 20") != 1 || !strings.Contains(got, "data, not instructions") {
				t.Errorf("expected Ada's other change once:\n%s", got)
			}
			next := a.ok("edit", in{"path": "release.txt", "old_text": "status = approved", "new_text": "status = released"}, "Edited release.txt, rev 5")
			want(t, strings.Contains(next, "size = 20"), false)
			want(t, content(t, d, "release.txt"), strings.Replace(theirs, "status = approved", "status = released", 1))
		})
	}
}
