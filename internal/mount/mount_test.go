//go:build darwin || linux

package mount

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// counted counts the content that comes from the server.
type counted struct {
	api.Drive
	bytes atomic.Int64
}

func (c *counted) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	r, err := c.Drive.ReadBlock(ctx, hash, offset, length)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.TeeReader(r, writer(func(p []byte) { c.bytes.Add(int64(len(p))) })), r}, nil
}

type writer func([]byte)

func (w writer) Write(p []byte) (int, error) { w(p); return len(p), nil }

// start mounts a drive for real when BONITO_TEST_MOUNT=1. Another process
// unmounts it by force and kills this one if it is still there after two minutes.
func start(t *testing.T, drive api.Drive) string {
	t.Helper()
	if os.Getenv("BONITO_TEST_MOUNT") != "1" {
		t.Skip("set BONITO_TEST_MOUNT=1 to mount for real")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "bonito-mnt")
	dog := exec.Command("/bin/sh", "-c", `sleep 120; umount -f "$1" || fusermount3 -uz "$1"; kill -9 "$2"`, "sh", dir, strconv.Itoa(os.Getpid()))
	dog.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := dog.Start(); err != nil {
		t.Fatal(err)
	}
	m, err := Start(t.Context(), Options{
		Connect: func(context.Context) (api.Drive, error) { return drive, nil },
		Dir:     dir, State: filepath.Join(base, "state"), Name: "Bonito Test", Log: t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if err := m.Detach(ctx, false); err != nil {
			t.Error("unmount:", err)
			if err := m.Detach(ctx, true); err != nil {
				t.Error("unmount by force:", err)
			}
		}
		if on, err := Mounted(dir); on || err != nil {
			t.Error("still mounted:", dir, err)
			return // the other process stays
		}
		syscall.Kill(-dog.Process.Pid, syscall.SIGKILL)
		dog.Wait()
		if left, err := m.Close(ctx); left > 0 || err != nil {
			t.Errorf("%d changes left: %v", left, err)
		}
	})
	return dir
}

func soon(t *testing.T, what string, limit time.Duration, ok func() bool) time.Duration {
	t.Helper()
	begin := time.Now()
	for !ok() {
		if time.Since(begin) > limit {
			t.Fatalf("%s: not after %s", what, limit)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Since(begin)
}

func save(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The systems keep what they know of a file for a while. A change made
// elsewhere has to show before that ends.
func TestFresh(t *testing.T) {
	mem := apitest.NewMem("team")
	a, b := start(t, mem.Open(apitest.Grant{Actor: api.Actor{User: "ada"}})), start(t, mem.Open(apitest.Grant{Actor: api.Actor{User: "bob"}}))
	shows := func(name, want string) func() bool {
		return func() bool { data, _ := os.ReadFile(filepath.Join(b, name)); return string(data) == want }
	}
	save(t, filepath.Join(a, "doc"), "0")
	soon(t, "a new file", 10*time.Second, shows("doc", "0"))
	var took []time.Duration
	for i := range 20 {
		for range 10 * (i % 7) { // so that saves come at any age of what is known
			shows("doc", "")()
			time.Sleep(10 * time.Millisecond)
		}
		text := fmt.Sprint(i, " and some")
		save(t, filepath.Join(a, "doc"), text)
		took = append(took, soon(t, "a save", 10*time.Second, shows("doc", text)))
	}
	slices.Sort(took)
	t.Log(took)
	if took[10] > 600*time.Millisecond {
		t.Errorf("half of the saves took longer than %s to show", took[10])
	}

	open, err := os.Open(filepath.Join(b, "doc"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if err := os.Remove(filepath.Join(a, "doc")); err != nil {
		t.Fatal(err)
	}
	soon(t, "a delete", 10*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(b, "doc"))
		return errors.Is(err, fs.ErrNotExist)
	})
	if data, err := io.ReadAll(open); string(data) != "19 and some" {
		t.Errorf("an open file that someone deleted reads %q, %v", data, err)
	}
}

func TestMiddleOfBigFile(t *testing.T) {
	mem := apitest.NewMem("team")
	drive := &counted{Drive: mem.Open(apitest.Grant{Actor: api.Actor{User: "ada"}})}
	ctx := t.Context()
	var hashes []string
	var blocks [][]byte
	for range 10 {
		block := make([]byte, api.BlockSize)
		rand.Read(block)
		if err := drive.PutBlock(ctx, api.HashBlock(block), block); err != nil {
			t.Fatal(err)
		}
		hashes, blocks = append(hashes, api.HashBlock(block)), append(blocks, block)
	}
	const count = 2560 // 10 GiB
	content := &api.Content{Size: count * api.BlockSize}
	for i := range count {
		content.Blocks = append(content.Blocks, hashes[i%len(hashes)])
	}
	if _, err := drive.Commit(ctx, api.CommitRequest{Key: "big", Ops: []api.Op{{Kind: api.OpPut, Path: "big.mov", Content: content}}}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(start(t, drive), "big.mov"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := make([]byte, 1<<20)
	begin := time.Now()
	if _, err := f.ReadAt(got, count/2*api.BlockSize+1<<20); err != nil {
		t.Fatal(err)
	}
	took := time.Since(begin)
	time.Sleep(time.Second) // for what is read ahead
	if want := blocks[count/2%len(blocks)][1<<20:][:1<<20]; !bytes.Equal(got, want) {
		t.Error("read something else")
	}
	t.Logf("%d KiB came from the server, in %s", drive.bytes.Load()>>10, took)
	if n := drive.bytes.Load(); n > 12<<20 {
		t.Errorf("%d bytes came from the server for 1 MiB", n)
	}
}

// Some of the names are in the drive and some only on this computer.
func TestListing(t *testing.T) {
	dir := start(t, apitest.NewMem("team").Open(apitest.Grant{Actor: api.Actor{User: "ada"}}))
	var want []string
	for i := range 300 {
		name := fmt.Sprintf("%03d", i)
		save(t, filepath.Join(dir, name), "")
		if err := os.Symlink(name, filepath.Join(dir, name+".link")); err != nil {
			t.Fatal(err)
		}
		want = append(want, name, name+".link")
	}
	out, err := exec.CommandContext(t.Context(), "ls", dir).Output()
	if got := strings.Fields(string(out)); err != nil || !slices.Equal(got, want) {
		t.Errorf("%d names, want %d: %v", len(got), len(want), err)
	}
}
