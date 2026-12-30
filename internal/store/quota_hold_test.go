package store

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/bulk"
)

type approvalRetryFile struct{ io.ReaderAt }

func (approvalRetryFile) Close() error { return nil }

func approvalRetryFiles(extra bool) iter.Seq2[bulk.File, error] {
	data := bytes.Repeat([]byte("x"), api.MaxInline)
	return func(yield func(bulk.File, error) bool) {
		for i := range 5 {
			if !yield(bulk.File{Path: fmt.Sprintf("copy-%d", i), Size: int64(len(data)), Open: func() (bulk.Source, error) {
				return approvalRetryFile{bytes.NewReader(data)}, nil
			}}, nil) {
				return
			}
		}
		if extra {
			yield(bulk.File{Path: "valid.txt", Size: 1, Open: func() (bulk.Source, error) {
				return approvalRetryFile{bytes.NewReader([]byte("!"))}, nil
			}}, nil)
		}
	}
}

type delayedProbe struct{ api.Drive }

func (delayedProbe) MissingBlocks(context.Context, []string) ([]string, error) {
	return nil, api.Errorf(api.CodeRateLimited, "probe throttled")
}

func TestBulkRetrySharesApproval(t *testing.T) {
	s, a, owner := owned(t, t.TempDir(), nil)
	defer s.Close()
	setRules(t, owner, api.Rule{ID: "ask-first"})
	_, bot := agent(t, a, owner, "", 0)
	for _, d := range []api.Drive{delayedProbe{bot}, bot} {
		_, err := bulk.Send(t.Context(), d, approvalRetryFiles(false), bulk.Options{Commits: 1})
		if api.CodeOf(err) != api.CodeHeld {
			t.Fatal(err)
		}
	}
	holds, err := owner.Holds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i, h := range holds {
		detail, err := owner.Held(t.Context(), h.ID)
		if err != nil {
			t.Fatal(err)
		}
		c := detail.Commits[0].Ops[0].Content
		t.Logf("approval %d, files=%d, first file inline=%d bytes, blocks=%d", i, h.Files, len(c.Inline), len(c.Blocks))
	}
	if len(holds) != 1 {
		t.Fatalf("same files prompted %d approvals", len(holds))
	}
}

func TestBulkRefusalsPreserveBudget(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	for i := range 5 {
		save(t, d, fmt.Sprintf("copy-%d", i), 0, text("existing"))
	}
	if err := s.SetUploadLimit(t.Context(), api.MaxInline); err != nil {
		t.Fatal(err)
	}
	result, err := bulk.Send(t.Context(), d, approvalRetryFiles(true), bulk.Options{Commits: 1})
	var charge int64
	if e := s.read(t.Context(), func(q *conn) error {
		_, e := q.get("SELECT COALESCE(SUM(bytes),0) FROM added", nil, &charge)
		return e
	}); e != nil {
		t.Fatal(e)
	}
	t.Logf("files=%d refused=%d charge=%d, error=%v", result.Files, len(result.Refused), charge, err)
	if err != nil || result.Files != 1 || len(result.Refused) != 5 || charge != 1 {
		t.Fatal("refused copies spent the quota for valid.txt")
	}
	if _, e := d.Stat(t.Context(), "valid.txt"); e != nil {
		t.Fatal(e)
	}
}
