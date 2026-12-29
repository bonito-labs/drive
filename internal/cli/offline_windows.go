package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func checkOfflineVolume(folder string) error {
	volume := filepath.VolumeName(folder)
	if len(volume) > 2 || volume != "" && !filepath.IsAbs(folder) || windowsRenames(folder) || strings.Contains(folder[len(volume):], ":") {
		return errors.New("Use an ordinary local folder without streams, trailing dots or spaces.")
	}
	full, err := filepath.Abs(folder)
	if err != nil {
		return err
	}
	volume = filepath.VolumeName(full)
	if len(volume) != 2 || volume[1] != ':' {
		return errors.New("Choose a local drive for offline work.")
	}
	root, err := windows.UTF16PtrFromString(volume + "\\")
	if err != nil {
		return err
	}
	switch windows.GetDriveType(root) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK:
		return nil
	}
	return errors.New("Choose a local drive for offline work.")
}

func offlineParent(dir string) (string, error) {
	// Inspect ancestors from the volume down, before looking through any of them.
	var parents []string
	for p := dir; p != filepath.Dir(p); p = filepath.Dir(p) {
		parents = append(parents, p)
	}
	for i := len(parents) - 1; i >= 0; i-- {
		st, err := os.Lstat(parents[i])
		if err != nil {
			return "", err
		}
		if !st.IsDir() || !offlinePlain(st) {
			return "", fmt.Errorf("Expected a plain directory at %s.", oneLine(parents[i]))
		}
	}
	return dir, nil
}

func offlinePlain(st os.FileInfo) bool {
	// Some cloud placeholders report Mode().IsRegular(). Reject them before
	// opening the data stream, even if a provider could fetch their contents.
	const unsafe = windows.FILE_ATTRIBUTE_REPARSE_POINT | windows.FILE_ATTRIBUTE_OFFLINE |
		windows.FILE_ATTRIBUTE_RECALL_ON_OPEN | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS
	data, ok := st.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&unsafe == 0 && (st.IsDir() || st.Mode().IsRegular())
}
