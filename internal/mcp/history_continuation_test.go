package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type emptyHistoryPage struct{ api.Drive }

func (d emptyHistoryPage) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	// The store can reach its scan limit before a matching change.
	if opt.Path == "plan.md" && opt.Before == 0 {
		return api.ChangePage{Changes: []api.Change{}, Next: 2, More: true}, nil
	}
	return d.Drive.History(ctx, opt)
}

func TestHistoryEmptyPageWithMore(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	put(t, d, "plan.md", "start\n")
	put(t, d, "other.md", "other\n")
	a := connect(t, emptyHistoryPage{m.Open(bot)})
	got := a.ok("history", in{"path": "plan.md"}, "call again with before 2")
	want(t, strings.Contains(got, "Nothing is recorded"), false)
	a.ok("history", in{"path": "plan.md", "before": 2}, "seq 1", "wrote plan.md, rev 1")
	a.ok("history", in{"path": "plan.md", "before": 1}, "No earlier changes match.")
	a.ok("history", in{"path": "unknown.md"}, "Nothing is recorded for that.")
}
