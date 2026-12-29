package vfs

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRenamedPartialFileFreesItsName(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("report", "first"))
	a.do(a.save("draft", "second"))
	a.flush()
	ino, err := a.walk("report")
	a.do(err)
	a.do(a.fs.Write(bg, ino, []byte("F"), 0))
	a.disk(1 << 20)
	if err := a.fs.Write(bg, ino, []byte(" and more"), 5); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("write to a full disk: %v", err)
	}
	a.disk(1 << 30)
	a.do(a.move("report", "report-broken"))
	a.do(a.move("draft", "report"))

	ctx, cancel := context.WithTimeout(bg, 5*time.Second)
	defer cancel()
	if left := a.fs.Flush(ctx); left != 1 {
		t.Errorf("%d changes left, want only the partial file: %+v", left, a.fs.Status())
	}
	got := server(t, m)
	if got["report"] != "second" {
		t.Errorf("server has %q as report", got["report"])
	}
	if _, ok := got["draft"]; ok {
		t.Error("draft is still on the server")
	}
	if text := got["report-broken"]; text != "first" && text != "First" {
		t.Errorf("server has %q as report-broken", text)
	}
	if got := a.fs.Status().Problems; len(got) != 1 || got[0] != (Problem{"report-broken", tornWords}) {
		t.Fatalf("missing failed-write diagnostic after rename: %v", got)
	}
	a.do(a.fs.Write(bg, ino, []byte(" and more"), 5))
	a.flush()
	equal(t, "after repair", server(t, m), map[string]string{"report": "second", "report-broken": "First and more"})
}

// The plan can predate a failed write. Keep the completed operations before it.
func TestPartialWriteAfterPlanning(t *testing.T) {
	t.Parallel()
	a := newRig(t, apitest.NewMem("team"), "ada")
	f := a.fs
	f.order.Lock()
	defer f.order.Unlock()
	a.do(a.save("ready", "whole"))
	a.do(a.save("notes", "first"))
	f.mu.Lock()
	notes := f.root.children["notes"]
	items := f.plan([]*node{f.root.children["ready"], notes})
	f.mu.Unlock()
	if len(items) != 2 {
		t.Fatalf("planned %d changes, want 2", len(items))
	}
	a.disk(1 << 20)
	if err := f.Write(bg, notes.Ino, []byte(" more"), 5); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("write to a full disk: %v", err)
	}
	got, err := f.fill(bg, items)
	a.do(err)
	if len(got) != 1 || got[0].op.Path != "ready" {
		t.Fatalf("expected only the completed file, got %d operations", len(got))
	}
}
