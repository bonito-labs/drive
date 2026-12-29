package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStatusNamesBothFilesAfterMove(t *testing.T) {
	m := statusMount{Mounted: true}
	if err := json.Unmarshal([]byte(`{"state":"connected","reused":[{"path":"order.txt","moved":"print-order.txt"}]}`), &m.Status); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	m.print(&out)
	if !strings.Contains(out.String(), "order.txt is a separate file. The previous file moved to print-order.txt.") || strings.Contains(out.String(), "delete") {
		t.Fatalf("expected both paths without deletion advice: %q", out.String())
	}
}
