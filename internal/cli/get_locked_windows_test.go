package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/bonito-labs/drive/internal/api"
)

// holdFile opens a file as another program would, until it is closed.
func holdFile(path string, share uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// A file that another program holds alone is there, however its name was given.
func TestGetSaysAHeldFileIsThere(t *testing.T) {
	r := newRig(t)
	r.write("notes", "theirs")
	real := r.drive
	for _, late := range []bool{false, true} {
		t.Chdir(t.TempDir())
		var held *os.File
		hold := func() error {
			err := os.WriteFile("notes", []byte("mine"), 0o600)
			if err == nil {
				held, err = holdFile("notes", 0)
			}
			return err
		}
		if late {
			r.drive = getBlock{real, func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("theirs")), hold()
			}}
		} else if err := hold(); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"notes"}, {"notes", "."}, {"notes", "NOTES"}} {
			r.expect(ExitConflict, "", "already there", append([]string{"get", "--json"}, args...)...)
		}
		held.Close()
		getFiles(t, map[string]string{"notes": "mine"})
	}
}

// Another program can keep the temporary file from being deleted. It is then
// named, and deleting it later leaves the saved file whole.
func TestGetNamesAHeldTemporaryFile(t *testing.T) {
	r := newRig(t)
	r.write("notes", "theirs")
	real := r.drive
	for _, lost := range []bool{false, true} {
		t.Chdir(t.TempDir())
		if err := os.Mkdir("to", 0o700); err != nil {
			t.Fatal(err)
		}
		var tmp string
		var held *os.File
		r.drive = getBlock{real, func() (io.ReadCloser, error) {
			found, err := filepath.Glob(filepath.Join("to", exportTemp+"*"))
			if err != nil || len(found) != 1 {
				return nil, fmt.Errorf("temporary files: %v, %v", found, err)
			}
			tmp = found[0]
			held, err = holdFile(tmp, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
			if err == nil && lost {
				err = api.Errorf(api.CodeUnavailable, "No connection.")
			}
			return io.NopCloser(strings.NewReader("theirs")), err
		}}
		status, out, errOut := r.cli("", "get", "--json", "notes", "to")
		held.Close()
		if tmp == "" || !strings.Contains(errOut, tmp+" is still there") {
			t.Errorf("lost %v: %q is not named in %q", lost, tmp, errOut)
		}
		if err := os.Remove(tmp); err != nil {
			t.Fatal(err)
		}
		t.Chdir("to")
		if lost {
			if status != ExitFailed || out != "" || !strings.Contains(errOut, "was not saved") {
				t.Errorf("lost: %d %q %q", status, out, errOut)
			}
			getFiles(t, nil)
			continue
		}
		if status != 0 || !json.Valid([]byte(out)) {
			t.Errorf("saved: %d %q %q", status, out, errOut)
		}
		getFiles(t, map[string]string{"notes": "theirs"})
	}
}
