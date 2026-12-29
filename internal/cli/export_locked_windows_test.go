package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/bonito-labs/drive/internal/api"
)

// A file that another program holds cannot even be looked at. When the drive no
// longer has it, the export must say that it is still there.
func TestExportSaysWhatItCouldNotRemove(t *testing.T) {
	r := newRig(t)
	r.write("gone", "g")
	out := filepath.Join(t.TempDir(), "out")
	export := func() (int, exportSummary) {
		t.Helper()
		status, got, errOut := r.cli("", "export", "--json", out)
		var s exportSummary
		if err := json.Unmarshal([]byte(got), &s); err != nil {
			t.Fatalf("%d %q %q", status, got, errOut)
		}
		return status, s
	}
	export()
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "d", Ops: []api.Op{{Kind: api.OpDelete, Path: "gone", Base: r.seq()}}}); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(filepath.Join(out, "gone"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	status, s := export()
	if err := windows.CloseHandle(held); err != nil {
		t.Fatal(err)
	}
	if status != ExitFailed || len(s.Failed) != 1 || s.Removed != 0 {
		t.Fatalf("held: %d %+v", status, s)
	}
	status, s = export()
	if _, err := os.Lstat(filepath.Join(out, "gone")); status != 0 || s.Removed != 1 || !os.IsNotExist(err) {
		t.Fatalf("let go: %d %+v %v", status, s, err)
	}
}
