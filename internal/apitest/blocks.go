package apitest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// RunReadBlocks checks api.ReadBlocks on a drive like those of Run.
func RunReadBlocks(t *testing.T, fresh func(t *testing.T) Open) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	open := fresh(t)
	h := &harness{T: t, ctx: ctx, open: open}
	h.Drive = open(t, Grant{Actor: ada})
	read := func(h *harness, hashes ...string) []string {
		t.Helper()
		got, err := api.ReadBlocks(ctx, h.Drive, hashes)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, data := range got {
			if data == nil {
				out = append(out, "none")
			} else {
				out = append(out, string(data))
			}
		}
		return out
	}

	h.write("private/a.txt", "a")
	h.write("shared/b.txt", "b")
	h.write("shared/empty.txt", "")
	large := strings.Repeat("x", api.MaxInline+1)
	if err := h.PutBlock(ctx, api.HashBlock([]byte(large)), []byte(large)); err != nil {
		t.Fatal(err)
	}
	hash := func(s string) string { return api.HashBlock([]byte(s)) }
	h.want(read(h, hash("b"), hash("nothing"), hash(large), hash("a"), hash("b")), []string{"b", "none", "none", "a", "b"})
	h.want(read(h.as(Grant{Actor: bob, Prefix: "shared", ReadOnly: true}), hash("a"), hash("b")), []string{"none", "b"})
	if _, err := api.ReadBlocks(ctx, h.Drive, []string{hash("a"), "../x"}); api.CodeOf(err) != api.CodeInvalid {
		t.Errorf("a bad hash: %v", err)
	}

	var all, texts []string
	for i := range api.MaxReadBytes/api.MaxInline + 2 {
		text := fmt.Sprintf("%04d", i) + strings.Repeat("y", api.MaxInline-4)
		if err := h.PutBlock(ctx, hash(text), []byte(text)); err != nil {
			t.Fatal(err)
		}
		all, texts = append(all, hash(text)), append(texts, text)
	}
	for len(all) > 0 {
		got := read(h, all...)
		if len(got) == 0 || len(got) > api.MaxReadBytes/api.MaxInline {
			t.Fatalf("%d blocks in one answer", len(got))
		}
		h.want(got, texts[:len(got)])
		all, texts = all[len(got):], texts[len(got):]
	}
}
