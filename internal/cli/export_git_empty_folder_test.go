package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/gitio"
)

func TestExportGitEmptyFolderReport(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, ""},
		{1, "Left out: 1 empty folder, which git cannot keep.\n"},
		{2, "Left out: 2 empty folders, which git cannot keep.\n"},
		{1000, "Left out: 1,000 empty folders, which git cannot keep.\n"},
	} {
		var out strings.Builder
		writeGitLeftOut(&out, gitio.Stats{EmptyFolders: tc.n})
		if got := out.String(); got != tc.want {
			t.Errorf("%d empty folders: got %q, want %q", tc.n, got, tc.want)
		}
	}
}
