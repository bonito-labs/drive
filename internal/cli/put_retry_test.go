package cli

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type interruptedUpload struct {
	*watchedUpload
	mu   sync.Mutex
	puts []string
}

func (d *interruptedUpload) PutBlock(ctx context.Context, hash string, data []byte) error {
	// Blocks can arrive in either order. Finish the first before refusing the next.
	d.mu.Lock()
	defer d.mu.Unlock()
	d.puts = append(d.puts, hash)
	if len(d.puts) == 2 {
		return errors.New("interrupted upload")
	}
	return d.watchedUpload.PutBlock(ctx, hash, data)
}

func TestPutFileIDRetryAfterInterruptedBlock(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		r.twoFolders()
		args := append([]string{"put"}, r.get("cur/x.txt", "edit")...)
		args = append(args, "edit", "cur/x.txt")
		edit := strings.Repeat("a", api.BlockSize) + "tail"
		mustWrite(t, "edit", edit)
		d := &interruptedUpload{watchedUpload: &watchedUpload{Drive: r.watch}}
		r.rig.drive = d

		r.expect(ExitFailed, "", "interrupted upload", args...)
		if len(d.puts) != 2 || d.puts[0] == d.puts[1] || len(r.watch.sent) != 0 {
			t.Fatalf("interrupted upload sent %v and %d ops", d.puts, len(r.watch.sent))
		}

		// A different file now has the same path and rev. Refuse even before asking for missing blocks.
		r.swap()
		before := d.requests.Load()
		r.expect(ExitConflict, "", "old/x.txt", args...)
		if d.requests.Load() != before || r.read("cur/x.txt") != fileIDOther || r.read("old/x.txt") != fileIDRead {
			t.Fatal("retry sent data or changed a file after the name was reused")
		}

		args[len(args)-1] = "old/x.txt"
		if status, _, msg := r.cli("", args...); status != 0 || r.read("old/x.txt") != edit {
			t.Fatalf("retry at the new name: %d %q", status, msg)
		}
		if len(d.puts) != 3 || d.puts[2] != d.puts[1] {
			t.Fatalf("expected only the interrupted block to be resent, got %v", d.puts)
		}
	})
}
