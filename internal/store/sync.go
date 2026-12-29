package store

import "os"

// noSync leaves everything to the operating system, for tests: a killed process
// still loses nothing, but a power cut could.
var noSync = os.Getenv("BONITO_TEST_NO_SYNC") == "1"

// flush returns once a file or folder would survive a power cut.
func flush(f *os.File) error {
	if noSync {
		return nil
	}
	return f.Sync()
}
