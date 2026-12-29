package store

import (
	"flag"
	"os"
	"testing"
)

// The short tests do not wait for the disk, and neither do the programs they
// start. The long ones do.
func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		noSync = true
		os.Setenv("BONITO_TEST_NO_SYNC", "1")
	}
	os.Exit(m.Run())
}
