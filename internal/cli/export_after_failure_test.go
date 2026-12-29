package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A run that was stopped goes on with its commit. A run that ended, with a file
// it could not write, must not keep the folder at that commit.
func TestExportMovesOnAfterAFileFailed(t *testing.T) {
	r := newRig(t)
	r.write("f", "v1")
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
	file := filepath.Join(out, "f")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	r.write("f", "v2")
	if status, s := export(); status != ExitFailed || len(s.Failed) != 1 {
		t.Fatalf("in the way: %d %+v", status, s)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	// A failed run finished its cleanup. A later retry must not sweep the
	// folder, even if a local file has the shape of a temporary name.
	local := filepath.Join(out, exportTemp+"ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err := os.WriteFile(local, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.write("f", "v3")
	status, s := export()
	if data, err := os.ReadFile(file); status != 0 || s.Seq != r.seq() || string(data) != "v3" {
		t.Fatalf("after: %d %+v %q %v", status, s, data, err)
	}
	if data, err := os.ReadFile(local); err != nil || string(data) != "mine" {
		t.Fatalf("lost local file: %q, %v", data, err)
	}
}
