package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestReviewedUndoRoute(t *testing.T) {
	r := setup(t, nil)
	file := r.upload("a.txt", []byte("first"))
	call := func(review string, status int) string {
		t.Helper()
		body := fmt.Sprintf(`{"seqs":[%d], %s}`, file.Rev, review)
		resp, data := r.do("POST", "/v1/drives/test/undo", strings.NewReader(body))
		if resp.StatusCode != status {
			t.Fatalf("undo returned %d, want %d: %s", resp.StatusCode, status, data)
		}
		return data
	}
	if data := call(`"dry_run":true`, http.StatusOK); strings.Contains(data, `"review"`) {
		t.Fatal("unrequested review", data)
	}
	var preview struct{ Review string }
	data := call(`"dry_run":true, "review":""`, http.StatusOK)
	if err := json.Unmarshal([]byte(data), &preview); err != nil || preview.Review == "" {
		t.Fatal("missing review", data, err)
	}
	call(`"review":""`, http.StatusBadRequest)
	call(`"review":"wrong"`, http.StatusConflict)
	if _, err := r.drive.Stat(t.Context(), "a.txt"); err != nil {
		t.Fatal("changed without review", err)
	}
	r.upload("other.txt", []byte("other"))
	call(fmt.Sprintf(`"review":%q`, preview.Review), http.StatusOK)
	if _, err := r.drive.Stat(t.Context(), "a.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("reviewed deletion failed", err)
	}
}

type stopUndo struct {
	api.Drive
	committed int64
}

func (d *stopUndo) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if d.committed != 0 {
		return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "Stopped before the next commit.")
	}
	result, err := d.Drive.Commit(ctx, req)
	d.committed = result.Seq
	return result, err
}

func TestReviewedUndoReportsPartialProgress(t *testing.T) {
	d := apitest.NewMem("test").Open(owner)
	var ops []api.Op
	for i := range api.MaxOps + 1 {
		ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("folder-%04d", i)})
	}
	var seqs []int64
	for _, batch := range [][]api.Op{ops[:api.MaxOps], ops[api.MaxOps:]} {
		result, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: batch})
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, result.Seq)
	}
	stop := &stopUndo{Drive: d}
	call := func(dry bool, review string, status int) string {
		t.Helper()
		body := fmt.Sprintf(`{"seqs":[%d,%d],"dry_run":%t,"review":%q}`, seqs[0], seqs[1], dry, review)
		req := httptest.NewRequest("POST", "/v1/drives/test/undo", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if err := postUndo(w, req, stop); err != nil {
			writeError(w, req, err)
		}
		if w.Code != status {
			t.Fatalf("undo returned %d, want %d", w.Code, status)
		}
		return w.Body.String()
	}
	var plan struct{ Review string }
	if err := json.Unmarshal([]byte(call(true, "", http.StatusOK)), &plan); err != nil || plan.Review == "" {
		t.Fatal("missing review", err)
	}
	var partial struct {
		Error     api.Error
		Completed int
		Commits   []int64
	}
	body := call(false, plan.Review, http.StatusServiceUnavailable)
	if err := json.Unmarshal([]byte(body), &partial); err != nil || partial.Error.Code != api.CodeUnavailable ||
		partial.Completed != api.MaxOps || len(partial.Commits) != 1 || partial.Commits[0] != stop.committed ||
		!strings.Contains(partial.Error.Message, fmt.Sprint(api.MaxOps)) || strings.Contains(body, "folder-") {
		t.Fatalf("partial progress was lost or exposed paths: %v (reply length %d)", err, len(body))
	}
}
