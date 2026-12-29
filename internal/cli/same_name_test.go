package cli

import (
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

func TestDriveNameSharedByTwoDrivesIsRefused(t *testing.T) {
	for name, second := range map[string]func(*desk) (string, string, string){
		"two owners": func(d *desk) (string, string, string) {
			bo, err := d.store.AddUser(t.Context(), api.User{Name: "Bo", Admin: true})
			if err != nil {
				t.Fatal(err)
			}
			token, err := d.store.Issue(t.Context(), bo.ID, api.TokenRequest{Kind: api.DeviceToken, Label: "bo"})
			if err != nil {
				t.Fatal(err)
			}
			theirs, err := d.store.Account(token.Secret, "")
			if err != nil {
				t.Fatal(err)
			}
			mine := newDrive(t, d.owner, "docs4")
			info, err := theirs.CreateDrive(t.Context(), "docs4")
			if err != nil {
				t.Fatal(err)
			}
			me, err := d.owner.Me(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := theirs.SetMember(t.Context(), info.ID, me.User.ID, api.Editor); err != nil {
				t.Fatal(err)
			}
			return mine, info.ID, "Bo"
		},
		"one owner": func(d *desk) (string, string, string) {
			gone := newDrive(t, d.owner, "docs4")
			if err := d.owner.DeleteDrive(t.Context(), gone); err != nil {
				t.Fatal(err)
			}
			mine := newDrive(t, d.owner, "docs4")
			if err := d.store.Undelete(t.Context(), gone); err != nil {
				t.Fatal(err)
			}
			return mine, gone, "Ada"
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := twoDrives(t)
			mine, other, owner := second(d)
			d.at(mine, "plan.txt", "mine")
			d.at(other, "plan.txt", "theirs")
			d.at("Drive", "s", "new")
			root := folder(t, map[string]string{"f": "new"})

			for _, args := range [][]string{
				{"import", root, "docs4/p"}, {"import", root, "docs4:p"}, {"import", root, "docs4/draft:p"},
				{"export", filepath.Join(t.TempDir(), "out"), "docs4:"},
				{"put", "--replace", filepath.Join(root, "f"), "docs4:plan.txt"},
				{"mv", "docs4:plan.txt", "docs4:moved"},
				{"rm", "--drive", "docs4", "plan.txt"},
				{"drive", "delete", "--yes", "docs4"},
			} {
				r := d.exits(ExitFailed, "2 drives are called docs4", args...)
				d.exits(ExitFailed, mine+" (owner Ada)", args...)
				d.exits(ExitFailed, other+" (owner "+owner+")", args...)
				if r.out != "" {
					t.Fatalf("%v: %+v", args, r)
				}
			}
			for _, saved := range []func(){
				func() { d.vars["BONITO_DRIVE"] = "docs4" },
				func() {
					delete(d.vars, "BONITO_DRIVE")
					if err := config.Update(d.getenv, func(c *config.Config) error { c.Default = "local/docs4"; return nil }); err != nil {
						t.Fatal(err)
					}
				},
			} {
				saved()
				d.exits(ExitFailed, mine+" (owner Ada)", "cat", "plan.txt")
				d.exits(ExitFailed, "2 drives are called docs4", "rm", "plan.txt")
			}
			d.reads(mine, "plan.txt", "mine")
			d.reads(other, "plan.txt", "theirs")
			d.exits(0, "mine", "cat", mine+":plan.txt")
			d.exits(0, "to "+mine+":p in", "import", root, mine+":p")
		})
	}
}

func TestDriveColonNameThatIsAlsoAFolder(t *testing.T) {
	d := twoDrives(t)
	for _, name := range []string{"beta", "beta:notes"} {
		if _, err := d.owner.CreateDrive(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	d.at("beta", "notes/keep", "beta's")
	d.at("beta:notes", "keep", "the other's")
	root := folder(t, map[string]string{"f": "new"})

	for _, args := range [][]string{
		{"rm", "-r", "beta:notes"}, {"export", filepath.Join(t.TempDir(), "out"), "beta:notes"},
		{"import", root, "beta:notes"}, {"ls", "beta:notes"}, {"rm", "beta:notes/keep"},
	} {
		d.exits(ExitUsage, "can mean two things", args...)
	}
	d.reads("beta", "notes/keep", "beta's")
	d.exits(ExitUsage, "For the drive type beta:notes:", "ls", "beta:notes")
	d.exits(0, "keep", "ls", "beta:notes:")
	d.exits(0, "keep", "ls", "--drive", "beta", "notes")
	d.exits(0, "beta's", "cat", "--drive", "beta", "notes/keep")
}

func TestJoiningADriveWithATakenNameSavesItsID(t *testing.T) {
	drives := []api.DriveInfo{{ID: "drv_a", Name: "docs4"}, {ID: "drv_b", Name: "docs4"}, {ID: "drv_c", Name: "solo"}}
	if got := kept(drives, drives[1]); got != "drv_b" {
		t.Fatal(got)
	}
	if got := kept(drives, drives[2]); got != "solo" {
		t.Fatal(got)
	}
}

func newDrive(t *testing.T, a api.Account, name string) string {
	t.Helper()
	info, err := a.CreateDrive(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return info.ID
}
