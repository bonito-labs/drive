package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/server"
)

func fileIDServer(t *testing.T, dir string) (*server.Server, func(string) agent) {
	t.Helper()
	s, err := server.New(server.Config{Data: dir, Name: "test", MCP: Handler})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	web := httptest.NewServer(s)
	t.Cleanup(web.Close)
	return s, func(token string) agent {
		t.Helper()
		client := sdk.NewClient(&sdk.Implementation{Name: "writer", Version: "1"}, nil)
		c, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{
			Endpoint: web.URL + "/mcp", MaxRetries: -1,
			HTTPClient: &http.Client{Transport: withToken{"Bearer " + token}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return agent{t, c}
	}
}

func TestReadByFileIDAfterRestart(t *testing.T) {
	dir := t.TempDir()
	var key access
	var first, second api.Entry
	t.Run("before", func(t *testing.T) {
		s, open := fileIDServer(t, dir)
		d, token := owned(t, s)
		key = token("writer")
		// Same bytes, same revision. Only the ID distinguishes these orders.
		made := commit(t, d, putOp("live/order.txt", firstText), putOp("next/order.txt", firstText))
		first, second = made[0].Entry, made[1].Entry
		want(t, first.Rev, second.Rev)
		open(key.token).ok("read", in{"path": first.Path}, "File ID "+first.ID+".", fmt.Sprintf("rev %d,", first.Rev))
		commit(t, d, moveOp("live", "old"), moveOp("next", "live"))
		commit(t, d, moveOp("old/order.txt", "old/print-order.txt"))
		put(t, d, "old/print-order.txt", secondText)
	})
	if t.Failed() {
		return
	}
	// Reopen the on-disk drive with the same token but no MCP session state.
	s, open := fileIDServer(t, dir)
	account, err := s.Account(key.token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, err := account.Open(ctx, key.drive)
	if err != nil {
		t.Fatal(err)
	}
	a := open(key.token)
	historical := a.ok("read", in{"file_id": first.ID, "rev": first.Rev},
		fmt.Sprintf("old/print-order.txt, rev %d,", first.Rev), "File ID "+first.ID+".", "earlier version", "quantity: 400")
	want(t, strings.Contains(historical, second.ID), false)
	a.ok("write", in{"path": "report", "content": "400"})
	report, err := d.Stat(ctx, "report")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := d.CommitAt(ctx, report.Rev)
	if err != nil {
		t.Fatal(err)
	}
	want(t, saved.Reads, []api.Read{{ID: first.ID, Rev: first.Rev}})
	want(t, readID(t, a, in{"path": first.Path, "rev": first.Rev}), second.ID)
	now, err := d.Stat(ctx, "old/print-order.txt")
	if err != nil {
		t.Fatal(err)
	}
	a.refused("write", in{"path": first.Path, "file_id": first.ID, "rev": first.Rev, "content": savedText}, now.Path)
	a.refused("write", in{"path": now.Path, "file_id": first.ID, "rev": first.Rev, "content": savedText}, "Not saved")
	a.ok("read", in{"file_id": first.ID}, fmt.Sprintf("%s, rev %d,", now.Path, now.Rev), "File ID "+first.ID+".", "quantity: 75")
	const updated = "finish: foil\n\nquantity: 75\n"
	a.ok("write", in{"path": now.Path, "file_id": first.ID, "rev": now.Rev, "content": updated}, "Saved "+now.Path)
	want(t, content(t, d, first.Path), firstText)
	want(t, content(t, d, now.Path), updated)
}

func TestReadByFileIDScopedHistory(t *testing.T) {
	s, open := fileIDServer(t, t.TempDir())
	d, token := owned(t, s)
	key := token("writer")
	ctx := t.Context()
	account, err := s.Account(key.token)
	if err != nil {
		t.Fatal(err)
	}
	gone := put(t, d, "team/log", "before\n")
	moved := put(t, d, "team/other", "moved text")
	outside := put(t, d, "private/secret", "private text")
	scope, err := account.CreateToken(ctx, api.TokenRequest{
		Label: "team", Kind: api.SandboxToken, Grants: []api.Grant{{Drive: key.drive, Folder: "team", Write: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := open(scope.Secret)
	a.ok("read", in{"file_id": moved.ID}, "team/other", "moved text")
	after := put(t, d, gone.Path, "after\n")
	commit(t, d, moveOp(moved.Path, "private/moved"), api.Op{Kind: api.OpDelete, Path: gone.Path})
	next := put(t, d, gone.Path, "new occupant\n")
	for _, e := range []api.Entry{outside, moved} {
		for _, args := range []in{{"file_id": e.ID}, {"file_id": e.ID, "rev": e.Rev}, {"file_id": e.ID, "since": e.Rev}} {
			msg := a.refused("read", args, e.ID)
			if strings.Contains(msg, "private") || strings.Contains(msg, "moved text") {
				t.Fatalf("out-of-scope read exposed a path or content: %q", msg)
			}
		}
	}
	want(t, readID(t, a, in{"path": gone.Path}), next.ID)
	a.refused("read", in{"file_id": gone.ID}, gone.ID, "no visible current file")
	a.refused("read", in{"file_id": gone.ID, "since": gone.Rev}, gone.ID, "no visible current file")
	a.ok("read", in{"file_id": gone.ID, "rev": gone.Rev}, "last at team/log", "no longer current", "1\tbefore", "File ID "+gone.ID+".")
	a.ok("read", in{"file_id": gone.ID, "since": gone.Rev, "rev": after.Rev}, "last at team/log", "1 was\tbefore", "1 now\tafter", "File ID "+gone.ID+".")
	a.refused("read", in{"file_id": gone.ID, "since": 99, "rev": after.Rev}, "no version 99")
	// Neither historical read may overwrite the path guard for the new file.
	a.ok("edit", in{"path": gone.Path, "old_text": "new", "new_text": "updated"})
	want(t, content(t, d, gone.Path), "updated occupant\n")
}

func TestReadByFileIDModes(t *testing.T) {
	d, agents := eachOwnProcess(t, 1)
	a := agents[0]
	old := put(t, d, "log", "one\ntwo\nthree\n")
	now := put(t, d, "log", "one\nsecond\nthree\n")
	a.ok("read", in{"file_id": old.ID, "start_line": 2, "lines": 1}, "Lines 2-2 of 3", "2\tsecond", "start_line 3")
	a.refused("write", in{"path": "log", "content": "partial"}, "only a part")
	a.ok("read", in{"file_id": old.ID, "rev": old.Rev, "offset": 4, "length": 3}, "Bytes 4-6", "\ntwo\n", "offset 7")
	a.ok("read", in{"file_id": now.ID, "offset": -6}, "\nthree\n")
	a.ok("read", in{"file_id": now.ID, "since": old.Rev}, "2 was\ttwo", "2 now\tsecond")
	a.ok("read", in{"file_id": now.ID, "since": now.Rev}, "content is as in rev")
	a.refused("read", in{"file_id": now.ID, "since": 99}, "no version 99")

	empty := put(t, d, "empty", "")
	a.ok("read", in{"file_id": empty.ID}, "The file is empty", empty.ID)
	png := put(t, d, "dot.png", "\x89PNG\r\n\x1a\n")
	a.ok("read", in{"file_id": png.ID}, "[image/png 8 bytes]", png.ID)
	pdf := put(t, d, "report.pdf", "%PDF-1.4\n2 0 obj << /Type /Page /Contents 3 0 R >> endobj\n3 0 obj << >>\nstream\nBT (first words) Tj ET\nendstream endobj\n")
	a.ok("read", in{"file_id": pdf.ID}, "-- page 1 --\n1\tfirst words", pdf.ID)
}

func TestReadByFileIDArguments(t *testing.T) {
	d, a := pair(t)
	e := put(t, d, "team/file", "body")
	for _, tc := range []struct {
		args in
		says string
	}{
		{in{}, "path or file_id"},
		{in{"path": ""}, "list"},
		{in{"path": e.Path, "file_id": e.ID}, "not both"},
		{in{"path": "", "file_id": e.ID}, "not both"},
		{in{"path": nil, "file_id": e.ID}, "do not fit read"},
		{in{"PATH": "", "file_id": e.ID}, "do not fit read"},
		{in{"file_id": ""}, "nonempty file_id"},
		{in{"file_id": nil}, "do not fit read"},
		{in{"file_id": 123}, "do not fit read"},
		{in{"file_id": "ent_missing"}, "ent_missing"},
		{in{"file_id": "ent_missing", "rev": e.Rev}, "no visible file"},
		{in{"file_id": e.Parent}, "is a folder"},
		{in{"file_id": api.RootID}, api.RootID},
		{in{"file_id": e.ID, "lines": -1}, "cannot be negative"},
		{in{"file_id": e.ID, "rev": 99}, "no rev 99"},
	} {
		a.refused("read", tc.args, tc.says)
	}
	msg := a.refused("read", in{"file_id": strings.Repeat("x", maxText)}, "no visible current file")
	if len(msg) > 512 {
		t.Fatalf("echoed %d bytes for an unknown ID", len(msg))
	}
}

func TestReadByFileIDDuringMove(t *testing.T) {
	for _, since := range []int64{0, 1} {
		d, w := fileWriters()
		made := commit(t, d, putOp("live/log", firstText), putOp("next/log", secondText))
		first := made[0].Entry
		a := connect(t, &swapping{Drive: w, before: func() {
			commit(t, d, moveOp("live", "old"), moveOp("next", "live"))
		}})
		a.ok("read", in{"file_id": first.ID, "since": since}, "old/log", "File ID "+first.ID+".")
		// The returned path, and only that path, acquired a read guard.
		a.ok("edit", in{"path": "live/log", "old_text": "gloss", "new_text": "satin"})
		commit(t, d, moveOp("old/log", "moved.log"))
		put(t, d, "old/log", firstText)
		a.refused("edit", in{"path": "old/log", "old_text": "matte", "new_text": "foil"}, "moved.log")
	}
}

func TestReadByFileIDHistoricalPathIsNotCurrent(t *testing.T) {
	d, a := pair(t)
	old := put(t, d, "order", firstText)
	put(t, d, "order", savedText)
	a.ok("read", in{"file_id": old.ID, "rev": old.Rev}, "earlier version", "matte")
	commit(t, d, api.Op{Kind: api.OpDelete, Path: "order"})
	put(t, d, "order", secondText)
	// The historical read did not claim a live path in this session.
	a.ok("edit", in{"path": "order", "old_text": "gloss", "new_text": "foil"})
	want(t, content(t, d, "order"), "finish: foil\n\nquantity: 75\n")
}
