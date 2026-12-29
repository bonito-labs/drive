package vfs

import (
	"maps"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

// The folder on the drive keeps its name when a computer that made the
// same folder offline reconnects. Files from both sides belong in it.
func TestOfflineFolderKeepsTheDrivesSpelling(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{"box", "Box"}, {"e\u0301tudes", "Études"}, {"STRASSE", "Straße"}} {
		local, remote := pair[0], pair[1]
		t.Run(remote, func(t *testing.T) {
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.drive.partition(true)
			a.do(a.mkdir(local))
			a.do(a.save(local+"/a", "from Ada"))
			b.do(b.mkdir(remote))
			b.do(b.save(remote+"/b", "from Bob"))
			b.flush()
			drive := m.Open(apitest.Grant{Actor: actor("reader")})
			before, err := drive.Stat(bg, remote)
			a.do(err)
			a.drive.partition(false)
			a.flush()
			after, err := drive.Stat(bg, remote)
			a.do(err)
			if before.ID != after.ID || before.Rev != after.Rev || after.Name != remote {
				t.Errorf("folder %s at %d became %s at %d", before.Name, before.Rev, after.Name, after.Rev)
			}
			want := map[string]string{remote + "/": "", remote + "/a": "from Ada", remote + "/b": "from Bob"}
			equal(t, "drive", server(t, m), want)
			if !t.Failed() {
				a.waitFor("both files in the folder", func() bool { return maps.Equal(a.tree(), want) })
			}
		})
	}
}
