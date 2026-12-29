package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestUndoSharedConfirmation(t *testing.T) {
	r := newPreviewRig(t)
	r.drive = r.seed
	r.ops(previewPut("single", "ok"))
	if status, _, msg := r.cli("", "undo", "2", "--yes"); status != 0 {
		t.Fatal(status, msg)
	}
	var files []api.Op
	for i := range 21 {
		files = append(files, previewPut(fmt.Sprintf("draft-%02d", i), "same"))
	}
	r.ops(files...)
	r.ops(files[20])
	if status, _, msg := r.cli("", "undo", "4", "--yes"); status != ExitConflict || !strings.Contains(msg, "Another save") {
		t.Fatal(status, msg)
	}
	person(t)
	if status, _, msg := r.cli("y\n", "undo", "4"); status != 0 || !strings.Contains(msg, "Another save") || !strings.Contains(msg, "and 1 more") {
		t.Fatal(status, msg)
	}
	if _, err := r.drive.Stat(t.Context(), "draft-20"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("still present", err)
	}
}
