package api_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestUploadOfACutReader(t *testing.T) {
	d := apitest.NewMem("d").Open(apitest.Grant{Actor: api.Actor{User: "u"}})
	for _, size := range []int{0, 10, api.MaxInline, api.MaxInline + 1, api.BlockSize, api.BlockSize + 1} {
		data := bytes.Repeat([]byte("x"), size)
		content, err := api.Upload(context.Background(), d, bytes.NewReader(data))
		if err != nil || content.Size != int64(size) {
			t.Fatalf("%d bytes: %+v %v", size, content, err)
		}
		cut := io.MultiReader(bytes.NewReader(data), broken{})
		if content, err := api.Upload(context.Background(), d, cut); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("cut after %d bytes: %+v %v", size, content, err)
		}
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestUploadEOFAtInlineLimit(t *testing.T) {
	d := apitest.NewMem("d").Open(apitest.Grant{Actor: api.Actor{User: "u"}})
	for _, size := range []int{api.MaxInline, api.MaxInline + 1} {
		data := bytes.Repeat([]byte("x"), size)
		content, err := api.Upload(t.Context(), d, eofWithData{bytes.NewReader(data)})
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		if content.Size != int64(size) {
			t.Fatalf("size = %d, want %d", content.Size, size)
		}
		if size == api.MaxInline {
			if !bytes.Equal(content.Inline, data) || len(content.Blocks) != 0 {
				t.Error("expected inline content at the limit")
			}
		} else if len(content.Inline) != 0 || len(content.Blocks) != 1 || content.Blocks[0] != api.HashBlock(data) {
			t.Error("expected one block just above the inline limit")
		}
	}
}

type eofWithData struct{ *bytes.Reader }

func (r eofWithData) Read(p []byte) (int, error) {
	if r.Len() == 0 {
		return 0, errors.New("read after EOF")
	}
	n, err := r.Reader.Read(p)
	if r.Len() == 0 {
		return n, io.EOF
	}
	return n, err
}
