package vfs

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

type slowBlockDrive struct{ api.Drive }

func (d slowBlockDrive) PutBlock(ctx context.Context, hash string, data []byte) error {
	time.Sleep(2 * time.Second)
	return d.Drive.PutBlock(ctx, hash, data)
}

func slowBlockWriter(t *testing.T) (*rig, *apitest.Mem, fsys.Ino) {
	t.Helper()
	m := apitest.NewMem("team")
	d := slowBlockDrive{m.Open(apitest.Grant{Actor: actor("ada")})}
	r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{Drive: d}}
	r.open()
	t.Cleanup(func() { r.fs.Close() })
	r.waitFor("online", r.fs.current.Load)
	a, err := r.fs.Create(bg, fsys.Root, "data.bin", 0o644, true)
	r.do(err)
	r.do(r.fs.Open(bg, a.Ino, true))
	return r, m, a.Ino
}

// The writer pauses long enough to start each upload but resumes before
// it completes. An open file must eventually become visible on the drive.
func TestWriteDuringEveryUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, m, ino := slowBlockWriter(t)
		data := bytes.Repeat([]byte("x"), 256<<10)
		r.do(r.fs.Write(bg, ino, data, 0))
		start := time.Now()
		for time.Since(start) < maxOpen {
			time.Sleep(quietOpen + time.Second)
			r.do(r.fs.Write(bg, ino, []byte("y"), int64(len(data))))
			data = append(data, 'y')
		}
		synctest.Wait()
		if got := server(t, m)["data.bin"]; len(got) < 256<<10 || !bytes.HasPrefix(data, []byte(got)) {
			t.Errorf("only %d bytes visible after %v of appends", len(got), time.Since(start))
		}
		r.fs.Release(bg, ino, true)
		r.flush()
		if server(t, m)["data.bin"] != string(data) {
			t.Fatal("missing final append")
		}
	})
}

// Resuming a stale offline upload is different. The old block is in
// flight when the local file changes, but the new save still gets time.
func TestWriteDuringResumedUpload(t *testing.T) {
	for _, kind := range []string{"truncate", "overwrite"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, m, ino := slowBlockWriter(t)
				r.drive.partition(true)
				r.waitFor("offline", func() bool { return !r.fs.current.Load() })
				data := bytes.Repeat([]byte("x"), 256<<10)
				r.do(r.fs.Write(bg, ino, data, 0))
				time.Sleep(maxOpen + time.Second)
				r.drive.partition(false)
				nudge(r.fs.prod)
				synctest.Wait()
				r.fs.mu.Lock()
				uploading := r.fs.nodes[ino].uploads
				r.fs.mu.Unlock()
				if !uploading {
					t.Fatal("old block not uploading")
				}
				if kind == "truncate" {
					zero := int64(0)
					_, err := r.fs.Setattr(bg, ino, fsys.SetAttr{Size: &zero})
					r.do(err)
					data = data[:4]
					time.Sleep(time.Second)
					synctest.Wait()
					if len(server(t, m)) != 0 {
						t.Error("empty revision")
					}
				}
				r.do(r.fs.Write(bg, ino, []byte("NE"), 0))
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if len(server(t, m)) != 0 {
					t.Error("published before last write")
				}
				r.do(r.fs.Write(bg, ino, []byte("XT"), 2))
				copy(data, "NEXT")
				r.fs.Release(bg, ino, true)
				r.flush()
				if server(t, m)["data.bin"] != string(data) || len(history(t, m, "data.bin")) != 1 {
					t.Fatal("wrong contents or extra revision")
				}
			})
		})
	}
}
