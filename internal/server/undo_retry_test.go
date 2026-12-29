package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/history"
)

func TestUndoRepeatOverHTTP(t *testing.T) {
	r := setup(t, nil)
	file := r.upload("report.txt", []byte("first"))
	call := func(seq int64, more string, status int) history.Result {
		t.Helper()
		body := fmt.Sprintf(`{"seqs":[%d]%s}`, seq, more)
		resp, data := r.do("POST", "/v1/drives/test/undo", strings.NewReader(body))
		if resp.StatusCode != status {
			t.Fatalf("undo returned %d, want %d: %s", resp.StatusCode, status, data)
		}
		var result history.Result
		if status == http.StatusConflict {
			if !strings.Contains(data, "brought back") {
				t.Fatal(data)
			}
		} else if err := json.Unmarshal([]byte(data), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := call(file.Rev, "", http.StatusOK)
	call(first.Commits[0], "", http.StatusOK)
	call(file.Rev, "", http.StatusConflict)
	if current, err := r.drive.Stat(t.Context(), file.Path); err != nil || current.ID != file.ID {
		t.Fatal(current, err)
	}
	plan := call(file.Rev, `,"dry_run":true,"review":""`, http.StatusOK)
	call(file.Rev, fmt.Sprintf(`,"review":%q`, plan.Review), http.StatusOK)
	if _, err := r.drive.Stat(t.Context(), file.Path); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
}

func TestUndoWithoutReviewReportsPartialProgress(t *testing.T) {
	d := apitest.NewMem("test").Open(owner)
	for _, n := range []int{api.MaxOps, 1} {
		ops := make([]api.Op, n)
		for i := range ops {
			ops[i] = api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("folder-%d-%d", n, i)}
		}
		if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
			t.Fatal(err)
		}
	}
	stop := &stopUndo{Drive: d}
	req := httptest.NewRequest("POST", "/v1/drives/test/undo", strings.NewReader(`{"seqs":[1,2]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if err := postUndo(w, req, stop); err != nil {
		writeError(w, req, err)
	}
	var partial struct {
		Error     api.Error
		Completed int
		Commits   []int64
	}
	if err := json.Unmarshal(w.Body.Bytes(), &partial); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusServiceUnavailable || partial.Error.Code != api.CodeUnavailable ||
		partial.Completed != api.MaxOps || len(partial.Commits) != 1 || partial.Commits[0] != stop.committed ||
		strings.Contains(w.Body.String(), "folder-") || strings.Contains(partial.Error.Message, "reviewed") {
		t.Fatalf("unexpected partial response: status %d, completed %d, commits %v, error %v", w.Code, partial.Completed, partial.Commits, partial.Error)
	}
}
