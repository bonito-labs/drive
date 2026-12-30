// Package privatefile creates owner-only files and directories for the server.
package privatefile

import (
	"crypto/rand"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// D:P blocks grants from the parent. Only the process user gets full access.
// OI and CI pass that grant to files and subdirectories of the ACME cache.
func attributes(path, inherit string) (*uint16, *windows.SecurityAttributes, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, nil, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, err
	}
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;" + inherit + ";FA;;;" + sid + ")")
	if err != nil {
		return nil, nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return p, sa, nil
}

const (
	securityInfo = windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION
	dirFlags     = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
)

// CreateTemp creates a private file beside path for an atomic rename.
func CreateTemp(path string) (*os.File, error) {
	name := path + "." + rand.Text()
	p, sa, err := attributes(name, "")
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: name, Err: err}
	}
	// Some filesystems ignore security descriptors. Check before writing.
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, securityInfo)
	if err == nil {
		err = checkACL(sd, 0)
	}
	if err != nil {
		windows.CloseHandle(h)
		os.Remove(name)
		return nil, &os.PathError{Op: "check permissions", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), nil
}

// Mkdir prepares the certificate cache. Refuse an unsuitable existing
// directory without changing its permissions or those of its contents.
func Mkdir(path string) error {
	p, sa, err := attributes(path, "OICI")
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	flags, err := windows.GetFileAttributes(p)
	if err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if flags&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != windows.FILE_ATTRIBUTE_DIRECTORY {
		return &os.PathError{Op: "mkdir", Path: path, Err: windows.ERROR_DIRECTORY}
	}
	return check(path, dirFlags)
}

// CheckFile checks a file created directly with CreateTemp.
func CheckFile(path string) error { return check(path, 0) }

// CheckCache checks the private cache directory or a file that inherits its ACL.
func CheckCache(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return check(path, dirFlags)
	}
	return check(path, windows.INHERITED_ACE)
}

func check(path string, flags byte) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, securityInfo)
	if err == nil {
		err = checkACL(sd, flags)
	}
	if err != nil {
		return &os.PathError{Op: "check permissions", Path: path, Err: err}
	}
	return nil
}

func checkACL(sd *windows.SECURITY_DESCRIPTOR, flags byte) error {
	// GetNamedSecurityInfo can succeed without returning a descriptor.
	if sd == nil {
		return errors.New("no security descriptor")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	// What an administrator creates without a descriptor can belong to the group.
	group := flags == windows.INHERITED_ACE && owner != nil && owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)
	if err != nil || owner == nil || !group && !owner.Equals(user.User.Sid) {
		return errors.New("the current user must own the file or directory")
	}
	control, _, err := sd.Control()
	if err != nil || flags != windows.INHERITED_ACE && control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("the ACL must be protected from parent permissions")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		return errors.New("expected exactly one owner-only access rule")
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		return err
	}
	want := windows.ACCESS_MASK(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE)
	if flags == dirFlags {
		want |= windows.FILE_TRAVERSE
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != flags || ace.Mask&want != want {
		return errors.New("expected read and write access with the correct inheritance")
	}
	// SidStart is the first word of the variable-length SID in the ACE.
	if !user.User.Sid.Equals((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
		return errors.New("only the owner may have access")
	}
	return nil
}
