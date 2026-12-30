package bulk_test

import (
	"context"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/bulk"
)

type firstUploadLost struct {
	api.Drive
	puts int
}

func (d *firstUploadLost) PutBlock(ctx context.Context, h string, data []byte) error {
	d.puts++
	if d.puts == 1 {
		return nil
	}
	return d.Drive.PutBlock(ctx, h, data)
}

func TestResentProgressBounded(t *testing.T) {
	_, drive := open()
	d := &firstUploadLost{Drive: drive}
	files := map[string]string{"one": strings.Repeat("x", api.MaxInline+1)}
	var peak, final int64
	result, err := bulk.Send(t.Context(), d, seq(files), bulk.Options{Commits: 1, Progress: func(p bulk.Progress) {
		peak = max(peak, p.Bytes)
		final = p.Bytes
	}})
	t.Logf("puts=%d peak=%d final=%d bytes=%d files=%d", d.puts, peak, final, result.Bytes, result.Files)
	if err != nil || d.puts != 2 || result.Files != 1 || peak > total(files) || final != total(files) {
		t.Fatalf("progress counted the lost block twice, err=%v", err)
	}
}
