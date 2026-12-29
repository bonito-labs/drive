package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// An older server names no folders. Zero files can still mean a folder goes.
func TestApproveNoFiles(t *testing.T) {
	shown := api.HeldDetail{Hold: api.Hold{Reason: api.HeldDeletes}}
	shown.Shows("mark", api.HoldResult{Applied: 1}, nil)
	var out, stdout strings.Builder
	if err := showHold(t.Context(), &out, nil, shown, "Drive", "bonito"); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, "0 files") || !strings.Contains(got, "may still delete folders") {
		t.Errorf("older server: %s", got)
	}
	shown.Shows("stale", api.HoldResult{Stale: 1}, nil)
	out.Reset()
	if err := showHold(t.Context(), &out, nil, shown, "Drive", "bonito"); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, "0 files") || !strings.Contains(got, "changes nothing") {
		t.Errorf("stale request: %s", got)
	}
	if err := sayDecided(Env{Stdout: &stdout}, shown, *shown.Would); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); got != "Closed. Nothing was changed.\n" {
		t.Errorf("refused as a whole: %s", got)
	}
}
