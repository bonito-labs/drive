package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type lostCommitAnswer struct {
	api.Drive
	reply    error
	attempts int
}

func (d *lostCommitAnswer) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.attempts++
	_, err := d.Drive.Commit(ctx, req)
	if err == nil {
		err = d.reply
	}
	return api.CommitResult{}, err
}

func TestChangeWithoutACommitAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply error
	}{
		{"lost connection", api.Errorf(api.CodeUnavailable, "The connection closed before the reply arrived.")},
		{"timeout", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := apitest.NewMem("test")
			d := m.Open(ada)
			link := &lostCommitAnswer{Drive: m.Open(bot), reply: tc.reply}
			a := connect(t, link)
			got := a.refused("change", in{"changes": []in{
				{"action": "write", "path": "version.txt", "content": "ready\n"},
				{"action": "write", "path": "release.txt", "content": "stable\n"},
			}})
			if strings.Contains(got, "Nothing was changed") || strings.Contains(got, "Change 1") ||
				!strings.Contains(got, "history") || !strings.Contains(got, `session "me"`) {
				t.Errorf("expected a check of this session's history, got %s", got)
			}
			a.ok("history", in{"session": "me"}, "version.txt", "release.txt", "seq 1")
			want(t, link.attempts, 1)
			want(t, content(t, d, "version.txt"), "ready\n")
			want(t, content(t, d, "release.txt"), "stable\n")
		})
	}
}
