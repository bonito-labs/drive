//go:build !windows

package cli

import (
	"os"
	"path/filepath"
)

func checkOfflineVolume(string) error { return nil }

// On macOS /tmp and /var are links. Resolve only the existing parent,
// leaving the export directory and receipt themselves subject to Lstat.
func offlineParent(dir string) (string, error) { return filepath.EvalSymlinks(dir) }

func offlinePlain(st os.FileInfo) bool { return st.IsDir() || st.Mode().IsRegular() }
