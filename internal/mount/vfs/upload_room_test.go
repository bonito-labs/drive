package vfs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// sharedLine lets all uploads share one line. Like the server, it cuts off a
// request that has not brought 16 KB for each second after the first 20.
type sharedLine struct {
	api.Drive
	rate float64       // bytes a second
	trip time.Duration // a block takes ten of them at least

	mu     sync.Mutex
	active int
	bytes  int
	most   int // bytes on their way at once
	puts   int
	cut    int
}

func (d *sharedLine) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	time.Sleep(d.trip)
	return d.Drive.MissingBlocks(ctx, hashes)
}

func (d *sharedLine) PutBlock(ctx context.Context, hash string, data []byte) error {
	const tick = 50 * time.Millisecond
	d.mu.Lock()
	d.puts++
	d.active++
	d.bytes += len(data)
	d.most = max(d.most, d.bytes)
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.active--
		d.bytes -= len(data)
	}()
	start, sent := time.Now(), 0.0
	for sent < float64(len(data)) || time.Since(start) < 10*d.trip {
		time.Sleep(tick)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		d.mu.Lock()
		sent += d.rate * tick.Seconds() / float64(d.active)
		late := sent < float64(len(data)) && time.Since(start) > 20*time.Second+time.Duration(sent/(16<<10)*1e9)
		if late {
			d.cut++
		}
		d.mu.Unlock()
		if late {
			return api.Errorf(api.CodeInvalid, "The block was cut off. Send it again.")
		}
	}
	return d.Drive.PutBlock(ctx, hash, data)
}

func newLineRig(t *testing.T, rate float64, trip time.Duration) (*rig, *sharedLine, *apitest.Mem) {
	t.Helper()
	m := apitest.NewMem("team")
	line := &sharedLine{Drive: m.Open(apitest.Grant{Actor: actor("ada")}), rate: rate, trip: trip}
	r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: line}}
	r.open()
	t.Cleanup(func() {
		if r.fs != nil {
			r.fs.Close()
		}
	})
	r.waitFor("online", r.fs.current.Load)
	return r, line, m
}

func content(name string, size int) string {
	return name + strings.Repeat("\x00", size-len(name))
}

func (r *rig) savePhotos(count, size int) map[string]string {
	r.t.Helper()
	all := map[string]string{}
	for i := range count {
		name := fmt.Sprintf("img%03d.jpg", i)
		all[name] = content(name, size)
		r.do(r.save(name, all[name]))
	}
	return all
}

// arrived says how long after start the server had count files.
func arrived(t *testing.T, m *apitest.Mem, start time.Time, count int) time.Duration {
	t.Helper()
	d := m.Open(apitest.Grant{Actor: actor("bob")})
	for time.Since(start) < 20*time.Minute {
		page, err := d.List(bg, api.ListOptions{Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) >= count {
			return time.Since(start)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("fewer than %d files arrived", count)
	return 0
}

// Files that share a slow line have to arrive one after the other. All at once
// each gets so little of it that the server gives up on them.
func TestManyUploadsOverSlowLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const files, size, rate = 60, 1 << 20, 512 << 10
		r, line, m := newLineRig(t, rate, 50*time.Millisecond)
		start := time.Now()
		all := r.savePhotos(files, size)
		first, last := arrived(t, m, start, 1), arrived(t, m, start, files)
		if whole := time.Duration(files * size / rate * 1e9); first > whole/3 || last > whole*11/10 {
			t.Errorf("the first file arrived after %v and the last after %v, and the line needs %v", first, last, whole)
		}
		if line.cut > 0 || line.puts != files || line.most > startRoom {
			t.Errorf("%d uploads for %d files, %d cut off, %d bytes at once", line.puts, files, line.cut, line.most)
		}
		r.flush()
		equal(t, "server", server(t, m), all)
	})
}

// On a fast line with a long round trip, few uploads at once would leave it idle.
func TestManyUploadsOverLongLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const files, size, trip = 200, 1 << 20, 200 * time.Millisecond
		r, line, m := newLineRig(t, 125<<20, trip)
		start := time.Now()
		r.savePhotos(files, size)
		last := arrived(t, m, start, files)
		// Alone each takes 2.2 s. With 16 at a time they would take 28 s.
		if last > 12*time.Second || line.most > maxRoom {
			t.Errorf("%d files arrived after %v, with %d bytes at once", files, last, line.most)
		}
	})
}

// waitingRig has more uploads than there is room for, and none can end.
func waitingRig(t *testing.T, count int) (*rig, *stuckLine, *apitest.Mem) {
	t.Helper()
	m := apitest.NewMem("team")
	line := &stuckLine{Drive: m.Open(apitest.Grant{Actor: actor("ada")}), stuck: true, goOn: make(chan struct{}), puts: map[string]int{}}
	r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: line}}
	r.open()
	t.Cleanup(func() {
		line.free()
		if r.fs != nil {
			r.fs.Close()
		}
	})
	r.waitFor("online", r.fs.current.Load)
	r.savePhotos(count, 1<<20)
	time.Sleep(quietOpen)
	synctest.Wait()
	return r, line, m
}

// stuckLine finishes no upload of 1 MB or more until it is freed.
type stuckLine struct {
	api.Drive
	mu    sync.Mutex
	stuck bool
	goOn  chan struct{}
	puts  map[string]int
}

func (d *stuckLine) free() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stuck {
		d.stuck = false
		close(d.goOn)
	}
}

func (d *stuckLine) PutBlock(ctx context.Context, hash string, data []byte) error {
	d.mu.Lock()
	d.puts[hash]++
	d.mu.Unlock()
	if len(data) >= 1<<20 {
		select {
		case <-d.goOn:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.Drive.PutBlock(ctx, hash, data)
}

func (d *stuckLine) started(text string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.puts[api.HashBlock([]byte(text))]
}

// Files wait only for files of about their own size.
func TestUploadsOfOtherSizesDoNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, line, m := waitingRig(t, 40)
		if n := len(line.puts); n != startRoom>>20 {
			t.Fatalf("%d uploads at once", n)
		}
		small, large := content("small", 100<<10), content("large", api.BlockSize)
		r.do(r.save("small.pdf", small))
		r.do(r.save("large.mov", large+large+large+large))
		time.Sleep(time.Second)
		synctest.Wait()
		if server(t, m)["small.pdf"] != small {
			t.Error("a small file waits for large ones")
		}
		if line.started(large) == 0 {
			t.Error("a large file waits for all smaller ones")
		}
		// An edit in a large file is as quick as a small file.
		line.free()
		r.flush()
		line.mu.Lock()
		line.stuck, line.goOn = true, make(chan struct{})
		line.mu.Unlock()
		other := content("other", api.BlockSize)
		r.do(r.save("other.mov", other+other+other+content("end", api.BlockSize)))
		time.Sleep(time.Second)
		ino, err := r.walk("large.mov")
		r.do(err)
		r.do(r.fs.Write(bg, ino, []byte("edit"), 0))
		r.do(r.fs.Sync(bg, ino))
		time.Sleep(time.Second)
		synctest.Wait()
		if edited := "edit" + large[4:]; line.started(edited) != 1 {
			t.Error("an edit in a large file waits for another large file")
		}
		clip := content("clip", api.BlockSize)
		r.do(r.save("clip.mov", clip+clip+content("end", 1<<20)))
		time.Sleep(time.Second)
		synctest.Wait()
		if line.started(clip) == 0 {
			t.Error("one large file fills its lane")
		}
	})
}

// What happens to a file while it waits for its upload.
func TestChangesWhileUploadsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const files = 40
		r, line, m := waitingRig(t, files)
		all := map[string]string{}
		for i := range files {
			name := fmt.Sprintf("img%03d.jpg", i)
			all[name] = content(name, 1<<20)
		}
		// Of the first ones some are on their way. The last ones wait.
		for _, at := range []int{0, files - 1} {
			name := fmt.Sprintf("img%03d.jpg", at)
			r.do(r.remove(name))
			delete(all, name)
		}
		for _, at := range []int{1, files - 2} {
			name := fmt.Sprintf("img%03d.jpg", at)
			r.do(r.move(name, "new "+name))
			all["new "+name] = all[name]
			delete(all, name)
		}
		for _, at := range []int{2, files - 3} {
			name := fmt.Sprintf("img%03d.jpg", at)
			all[name] = content("edited "+name, 1<<20)
			r.do(r.save(name, all[name]))
		}
		for _, at := range []int{3, files - 4} { // no longer large
			name := fmt.Sprintf("img%03d.jpg", at)
			all[name] = "short"
			r.do(r.save(name, all[name]))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		line.free()
		r.flush()
		equal(t, "server", server(t, m), all)
		for _, at := range []int{files - 1, files - 3, files - 4} {
			name := fmt.Sprintf("img%03d.jpg", at)
			if line.started(content(name, 1<<20)) != 0 {
				t.Errorf("%s was uploaded as it was before it changed", name)
			}
		}
		r.fs.mu.Lock()
		defer r.fs.mu.Unlock()
		for i := range r.fs.lanes {
			if l := &r.fs.lanes[i]; l.busy != 0 || len(l.waiting) != 0 {
				t.Errorf("lane %d still has %d bytes on their way and %d files waiting", i, l.busy, len(l.waiting))
			}
		}
	})
}

// A commit takes a round trip. The line must not be idle for so long.
func TestUploadsGoOnDuringCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, line, m := waitingRig(t, 40)
		hold := make(chan struct{})
		r.drive.mu.Lock()
		r.drive.hold = hold
		r.drive.mu.Unlock()
		line.free()
		time.Sleep(time.Second)
		synctest.Wait()
		if n := len(line.puts); n != 40 {
			t.Errorf("only %d uploads started while a commit was on its way", n)
		}
		close(hold)
		r.flush()
		if n := len(server(t, m)); n != 40 {
			t.Errorf("%d files on the server", n)
		}
	})
}

// A lost connection or a crash must leave neither a file nor its room behind.
func TestUploadsAfterLostConnectionAndCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, line, m := newLineRig(t, 8<<20, 50*time.Millisecond)
		r.drive.partition(true)
		r.waitFor("offline", func() bool { return !r.fs.current.Load() })
		all := r.savePhotos(60, 1<<20)
		time.Sleep(time.Minute)
		if line.puts != 0 {
			t.Fatalf("%d uploads while offline", line.puts)
		}
		for range 3 {
			r.drive.partition(false)
			nudge(r.fs.prod)
			time.Sleep(1500 * time.Millisecond)
			r.drive.partition(true)
			time.Sleep(5 * time.Second)
		}
		some := len(server(t, m))
		if some == 0 || some == len(all) {
			t.Fatalf("%d files arrived between the cuts", some)
		}
		r.drive.partition(false)
		time.Sleep(1500 * time.Millisecond)
		r.crash()
		r.open()
		r.flush()
		equal(t, "server", server(t, m), all)
	})
}

// A file that never comes to rest goes out in the end, even if it often has to
// wait for its turn.
func TestGrowingFileWhileUploadsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, line, m := waitingRig(t, 40)
		a, err := r.fs.Create(bg, fsys.Root, "log", 0o644, true)
		r.do(err)
		r.do(r.fs.Open(bg, a.Ino, true))
		text := content("log", 1<<20+1)
		r.do(r.fs.Write(bg, a.Ino, []byte(text), 0))
		for start := time.Now(); time.Since(start) < maxOpen; {
			time.Sleep(quietOpen + time.Second)
			r.do(r.fs.Write(bg, a.Ino, []byte("y"), int64(len(text))))
			text += "y"
		}
		line.free()
		time.Sleep(time.Second)
		synctest.Wait()
		if server(t, m)["log"] == "" {
			t.Error("a growing file is still not on the drive")
		}
		r.fs.Release(bg, a.Ino, true)
		r.flush()
		if server(t, m)["log"] != text {
			t.Error("the end is missing")
		}
	})
}
