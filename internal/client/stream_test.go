package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// slowDrive takes a second for each block, or as long as wait says.
type slowDrive struct {
	api.Drive
	m      api.Manifest
	blocks map[string][]byte
	wait   func(i int) time.Duration
	answer func(i int, data []byte) ([]byte, error)

	mu          sync.Mutex
	asked       []int
	lengths     []int64
	flying, top int
}

func (d *slowDrive) Manifest(context.Context, string, int64) (api.Manifest, error) { return d.m, nil }

func (d *slowDrive) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	i := slices.Index(d.m.Blocks, hash)
	d.mu.Lock()
	d.asked, d.lengths = append(d.asked, i), append(d.lengths, length)
	d.flying++
	d.top = max(d.top, d.flying)
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.flying--; d.mu.Unlock() }()
	pause := time.Second
	if d.wait != nil {
		pause = d.wait(i)
	}
	select {
	case <-time.After(pause):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	data := d.blocks[hash][offset : offset+length]
	if d.answer != nil {
		var err error
		if data, err = d.answer(i, data); err != nil {
			return nil, err
		}
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func slowFile(t *testing.T, size int) (*slowDrive, []byte, *api.Reader) {
	t.Helper()
	content := make([]byte, size)
	rand.NewChaCha8([32]byte{1}).Read(content)
	d := &slowDrive{blocks: map[string][]byte{}, m: api.Manifest{Entry: api.Entry{Path: "f", Size: int64(size)}}}
	for part := range slices.Chunk(content, api.BlockSize) {
		d.blocks[api.HashBlock(part)] = part
		d.m.Blocks = append(d.m.Blocks, api.HashBlock(part))
	}
	r, err := api.OpenFile(t.Context(), d, "f", 0)
	if err != nil {
		t.Fatal(err)
	}
	return d, content, r
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

func TestStreamKeepsTheOrder(t *testing.T) {
	d, content, r := slowFile(t, 13*api.BlockSize+5)
	// Later blocks arrive first.
	d.wait = func(i int) time.Duration { return time.Duration(100-7*i) * time.Millisecond }
	size := int64(len(content))
	for _, c := range []struct {
		start, length int64
		asked         int
	}{
		{0, size, 14},
		{0, 0, 0},
		{size, 0, 0},
		{size - 1, 1, 1},
		{api.BlockSize - 1, 2, 2},
		{10, 3 * api.BlockSize, 4},
		{api.BlockSize, 7 * api.BlockSize, 7},
	} {
		synctest.Test(t, func(t *testing.T) {
			d.asked, d.lengths, d.top = nil, nil, 0
			var out bytes.Buffer
			if err := Stream(t.Context(), r, c.start, c.length, &out); err != nil || !bytes.Equal(out.Bytes(), content[c.start:c.start+c.length]) {
				t.Errorf("%d+%d: %d bytes, %v", c.start, c.length, out.Len(), err)
			}
			var total int64
			for _, n := range d.lengths {
				total += n
			}
			if len(d.asked) != c.asked || total != c.length || d.top > parallel {
				t.Errorf("%d+%d: asked for %v, %d bytes, %d at once", c.start, c.length, d.asked, total, d.top)
			}
		})
	}
}

func TestStreamWaitsForASlowReader(t *testing.T) {
	d, content, r := slowFile(t, 12*api.BlockSize)
	synctest.Test(t, func(t *testing.T) {
		in, out := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := Stream(t.Context(), r, 0, int64(len(content)), out)
			out.Close()
			done <- err
		}()
		for i := range 3 {
			time.Sleep(time.Hour)
			synctest.Wait()
			if len(d.asked) != parallel+i {
				t.Errorf("asked for %v with %d blocks taken", d.asked, i)
			}
			if _, err := io.CopyN(io.Discard, in, api.BlockSize); err != nil {
				t.Fatal(err)
			}
		}
		rest, err := io.ReadAll(in)
		if err != nil || !bytes.Equal(rest, content[3*api.BlockSize:]) {
			t.Errorf("%d bytes, %v", len(rest), err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func TestStreamFailsWhereTheFirstBadBlockIs(t *testing.T) {
	refused := api.Errorf(api.CodeForbidden, "Not yours.")
	for _, c := range []struct {
		name string
		bad  func(data []byte) ([]byte, error)
		more int // of the bad block
		want string
	}{
		{"refused", func([]byte) ([]byte, error) { return nil, refused }, 0, "forbidden: Not yours."},
		{"damaged", func(data []byte) ([]byte, error) { return make([]byte, len(data)), nil }, 0, "internal: Part of f came back damaged. Try again."},
		{"short", func(data []byte) ([]byte, error) { return data[:3], nil }, 3, "unexpected EOF"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, content, r := slowFile(t, 20*api.BlockSize)
			// Block 4 fails long before block 2 does, and block 0 arrives last.
			d.wait = func(i int) time.Duration { return time.Duration(6-min(i, 5)) * time.Second }
			d.answer = func(i int, data []byte) ([]byte, error) {
				switch i {
				case 2:
					return c.bad(data)
				case 4:
					return nil, errors.New("too early")
				}
				return data, nil
			}
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				err := Stream(t.Context(), r, 0, int64(len(content)), &out)
				if err == nil || err.Error() != c.want || !bytes.Equal(out.Bytes(), content[:2*api.BlockSize+c.more]) {
					t.Errorf("%d bytes, %v", out.Len(), err)
				}
				if len(d.asked) > 2+parallel {
					t.Errorf("asked for %v", d.asked)
				}
			})
		})
	}
}

func TestStreamStopsAtOnce(t *testing.T) {
	d, content, r := slowFile(t, 20*api.BlockSize)
	size := int64(len(content))
	full := errors.New("the output is full")
	for _, c := range []struct {
		name  string
		write func(p []byte, stop func()) (int, error)
		want  error
	}{
		{"output", func([]byte, func()) (int, error) { return 0, full }, full},
		{"short", func(p []byte, _ func()) (int, error) { return len(p) - 1, nil }, io.ErrShortWrite},
		{"cancel", func(p []byte, stop func()) (int, error) { stop(); return len(p), nil }, context.Canceled},
	} {
		t.Run(c.name, func(t *testing.T) {
			d.asked = nil
			d.wait = func(i int) time.Duration {
				if i == 0 {
					return time.Second
				}
				return time.Hour
			}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				start := time.Now()
				err := Stream(ctx, r, 0, size, writerFunc(func(p []byte) (int, error) {
					return c.write(p, func() { cancel(errors.New("interrupt")) })
				}))
				if !errors.Is(err, c.want) || time.Since(start) != time.Second || len(d.asked) > parallel+1 {
					t.Errorf("%v after %s, asked for %v", err, time.Since(start), d.asked)
				}
			})
		})
	}

	// All of it is out, so being stopped during the last write changes nothing.
	d.wait = nil
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		left := size
		if err := Stream(ctx, r, 0, size, writerFunc(func(p []byte) (int, error) {
			if left -= int64(len(p)); left == 0 {
				cancel()
			}
			return len(p), nil
		})); err != nil || left != 0 {
			t.Errorf("%v with %d bytes left", err, left)
		}
	})
}
