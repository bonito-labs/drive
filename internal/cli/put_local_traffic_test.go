package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A refused batch must send neither an inline commit nor a large block.
type watchedUpload struct {
	api.Drive
	requests atomic.Int32
}

func (d *watchedUpload) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	d.requests.Add(1)
	return d.Drive.MissingBlocks(ctx, hashes)
}

func (d *watchedUpload) PutBlock(ctx context.Context, hash string, data []byte) error {
	d.requests.Add(1)
	return d.Drive.PutBlock(ctx, hash, data)
}

func (d *watchedUpload) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.requests.Add(1)
	return d.Drive.Commit(ctx, req)
}

func TestPutChecksExplicitNamesBeforeSending(t *testing.T) {
	r := newRig(t)
	where := filepath.Join(t.TempDir(), "target", "project")
	if err := os.MkdirAll(where, 0o700); err != nil {
		t.Fatal(err)
	}
	makeFile := func(name string) string {
		t.Helper()
		p := filepath.Join(where, name)
		if err := os.WriteFile(p, bytes.Repeat([]byte("invented\n"), 8000), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b, private, example := makeFile("a"), makeFile("b"), makeFile(".env.test"), makeFile(".env.example")
	watch := &watchedUpload{Drive: r.drive}
	r.drive = watch
	for _, args := range [][]string{
		{"put", "--replace", private, "public.txt"},
		{"put", "--base", "0", private, "named.txt"},
		{"put", private, a, b, "docs/"},
		{"put", a, private, b, "docs/"},
		{"put", a, b, private, "docs/"},
		{"put", "-r", a, b, private, "docs/"},
	} {
		r.expect(ExitFailed, "", "Nothing was uploaded.", args...)
		if got := watch.requests.Load(); got != 0 {
			t.Fatalf("%v sent %d requests carrying content, hashes or commits", args, got)
		}
	}
	r.expect(0, "a rev 1\n", "", "put", a)
	r.expect(0, ".env.example rev 2\n", "", "put", example)
	if watch.requests.Load() == 0 {
		t.Fatal("allowed files never reached the drive")
	}
}

func TestPutRefusesLocalFolderSelectedAsDot(t *testing.T) {
	r := newRig(t)
	localFiles(t, "target/report.txt", "target/.env", "target/.env.example")
	t.Chdir("target")
	watch := &watchedUpload{Drive: r.drive}
	r.drive = watch
	r.expect(ExitFailed, "", "named target stay on your computer. Nothing was uploaded. From inside that folder you can send one file with bonito put report.txt docs/", "put", "-r", ".", "out/")
	if watch.requests.Load() != 0 {
		t.Fatal("the refused folder sent content or a commit")
	}
	r.expect(0, "docs/report.txt rev 1\n", "", "put", "report.txt", "docs/")
	r.expect(0, "docs/.env.example rev 2\n", "", "put", ".env.example", "docs/")
	r.expect(0, "docs/\ndocs/.env.example\ndocs/report.txt\n", "", "ls", "-r")
}
