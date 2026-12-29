package privatefile

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPrivateFromCreation(t *testing.T) {
	f, err := CreateTemp(filepath.Join(t.TempDir(), "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := CheckFile(f.Name()); err != nil {
		t.Fatal(err)
	}
}

func TestExistingDirectoryUnchanged(t *testing.T) {
	// The owner has access but children would not inherit it.
	path := filepath.Join(t.TempDir(), "acme")
	p, sa, err := attributes(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.CreateDirectory(p, sa); err != nil {
		t.Fatal(err)
	}
	permissions := func() string {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, securityInfo)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	before := permissions()
	if err := Mkdir(path); err == nil {
		t.Fatal("accepted a cache without inheritable permissions")
	}
	if before == "" || permissions() != before {
		t.Fatal("existing permissions changed")
	}
}

func TestRejectOtherGrants(t *testing.T) {
	if err := checkACL(nil, 0); err == nil {
		t.Error("accepted a missing security descriptor")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	// Exercise broader grants in memory only.
	for name, dacl := range map[string]string{
		"everyone":     "(A;;FA;;;WD)",
		"extra reader": "(A;;FA;;;" + sid + ")(A;;FR;;;WD)",
		"read only":    "(A;;FR;;;" + sid + ")",
		"null":         "NO_ACCESS_CONTROL",
	} {
		sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P" + dacl)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkACL(sd, 0); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
