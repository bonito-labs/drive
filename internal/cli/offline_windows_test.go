package cli

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/bonito-labs/drive/internal/api"
)

type offlineAttributes struct {
	os.FileInfo
	flags uint32
}

func (a offlineAttributes) Sys() any {
	return &syscall.Win32FileAttributeData{FileAttributes: a.flags}
}

func TestOfflineWindowsPathsAndAttributes(t *testing.T) {
	for _, p := range []string{`C:\`, `C:relative`, `\\server\share\folder`, `\\?\C:\folder`,
		`C:\folder:stream`, `C:\name.`, `C:\name `, `C:\aux.txt`} {
		if _, err := offlineFolder(p); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
	dir := t.TempDir()
	st, err := os.Lstat(dir)
	if err != nil || !offlinePlain(st) {
		t.Fatalf("ordinary temporary directory: %v", err)
	}
	for _, flags := range []uint32{
		windows.FILE_ATTRIBUTE_REPARSE_POINT, windows.FILE_ATTRIBUTE_OFFLINE,
		windows.FILE_ATTRIBUTE_RECALL_ON_OPEN, windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS,
	} {
		if offlinePlain(offlineAttributes{st, flags}) {
			t.Errorf("allowed attributes %#x", flags)
		}
	}
}

func TestOfflineWindowsLockedFile(t *testing.T) {
	dir := folder(t, map[string]string{"draft.txt": "mine"})
	entries := []offlineEntry{{Kind: api.File, Local: "draft.txt", ID: "entry", Rev: 1, Size: 4, CID: api.HashBlock([]byte("mine"))}}
	name, err := windows.UTF16PtrFromString(filepath.Join(dir, "draft.txt"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer windows.CloseHandle(held)
		row := checkOfflineLocalRows(t, dir, entries, "draft.txt=unreadable")[0]
		if row.Problem == "" || row.LocalCID != "" || row.offlineEntry != entries[0] {
			t.Errorf("misreported locked file %+v", row)
		}
	}()
	checkOfflineLocalRows(t, dir, entries, "draft.txt=matched")
}
