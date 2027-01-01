package bulk_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/bulk"
)

type memory struct{ *bytes.Reader }

func (memory) Close() error { return nil }

func held(path, text string) bulk.File {
	return bulk.File{Path: path, Size: int64(len(text)), Open: func() (bulk.Source, error) {
		return memory{bytes.NewReader([]byte(text))}, nil
	}}
}

// sample has small files in folders, an empty one and two large ones.
func sample(n int) map[string]string {
	files := map[string]string{"empty": "", "big": strings.Repeat("b", api.MaxInline+1), "z/huge": strings.Repeat("h", api.BlockSize+7)}
	for i := range n {
		files[fmt.Sprintf("d%d/f%02d", i%3, i)] = fmt.Sprintf("content %d", i)
	}
	return files
}

func seq(files map[string]string) iter.Seq2[bulk.File, error] {
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return func(yield func(bulk.File, error) bool) {
		for _, p := range paths {
			if !yield(held(p, files[p]), nil) {
				return
			}
		}
	}
}

func open() (*apitest.Mem, api.Drive) {
	mem := apitest.NewMem("x")
	return mem, mem.Open(apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ann"}})
}

// onDrive checks that each file is there, with its content and written once.
func onDrive(t *testing.T, d api.Drive, files map[string]string) {
	t.Helper()
	for path, want := range files {
		e, err := d.Stat(t.Context(), path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		got, err := apitest.ReadAll(t.Context(), d, e.ID, 0)
		if err != nil || string(got) != want {
			t.Errorf("%s: %d bytes, want %d, %v", path, len(got), len(want), err)
		}
		changes, err := d.History(t.Context(), api.HistoryOptions{ID: e.ID})
		if err != nil || len(changes.Changes) != 1 {
			t.Errorf("%s was written %d times, %v", path, len(changes.Changes), err)
		}
	}
}

func total(files map[string]string) (n int64) {
	for _, text := range files {
		n += int64(len(text))
	}
	return n
}

func TestSend(t *testing.T) {
	_, d := open()
	files := sample(40)
	var last bulk.Progress
	result, err := bulk.Send(t.Context(), d, seq(files), bulk.Options{MaxOps: 10, Progress: func(p bulk.Progress) { last = p }})
	if err != nil || result.Files != len(files) || result.Bytes != total(files) || result.Commits < 5 || len(result.Refused) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if last.Files != len(files) || last.Bytes != total(files) {
		t.Errorf("progress ended at %+v", last)
	}
	onDrive(t, d, files)
}

// deaf applies every commit and loses the first answer.
type deaf struct {
	api.Drive
	mu   *sync.Mutex
	seen map[string]bool
}

func (d deaf) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := d.Drive.Commit(ctx, req)
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.seen[req.Key] {
		d.seen[req.Key] = true
		return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "lost")
	}
	return result, err
}

func TestLostAnswerAppliesOnce(t *testing.T) {
	_, d := open()
	files := sample(30)
	seen := map[string]bool{}
	result, err := bulk.Send(t.Context(), deaf{d, &sync.Mutex{}, seen}, seq(files), bulk.Options{MaxOps: 10})
	if err != nil || result.Files != len(files) || result.Unchanged != 0 || len(result.Refused) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	info, _ := d.Info(t.Context())
	if int(info.Seq) != result.Commits || len(seen) != result.Commits {
		t.Errorf("seq %d, %d keys, %d commits", info.Seq, len(seen), result.Commits)
	}
	onDrive(t, d, files)
}

func TestRefusedFilesDoNotStopOthers(t *testing.T) {
	for _, theirs := range [][]int{{17}, {0, 3, 4, 5, 9, 17, 29}} {
		_, d := open()
		files := sample(30)
		var want []string
		for _, i := range theirs {
			p := fmt.Sprintf("d%d/f%02d", i%3, i)
			if _, err := bulk.Send(t.Context(), d, seq(map[string]string{p: "theirs"}), bulk.Options{}); err != nil {
				t.Fatal(err)
			}
			files[p] = "theirs"
			want = append(want, p)
		}
		mine := sample(30)
		mine["bad\x01name"] = "x"
		mine["not\xffutf8"] = "x"
		want = append(want, "bad\x01name", "not\xffutf8")
		result, err := bulk.Send(t.Context(), d, seq(mine), bulk.Options{})
		var got []string
		for _, r := range result.Refused {
			got = append(got, r.File.Path)
		}
		slices.Sort(got)
		slices.Sort(want)
		if err != nil || !slices.Equal(got, want) || result.Files != len(mine)-len(want) {
			t.Errorf("refused %q, want %q; %d files; %v", got, want, result.Files, err)
		}
		onDrive(t, d, files)
	}
}

func TestStopOnRefusal(t *testing.T) {
	_, d := open()
	if _, err := bulk.Send(t.Context(), d, seq(map[string]string{"b": "theirs"}), bulk.Options{}); err != nil {
		t.Fatal(err)
	}
	result, err := bulk.Send(t.Context(), d, seq(map[string]string{"a": "1", "b": "2", "c": "3"}), bulk.Options{MaxOps: 1, Commits: 1, StopOnRefusal: true})
	if api.CodeOf(err) != api.CodeExists || len(result.Refused) != 1 || result.Files != 1 {
		t.Fatalf("%+v %v", result, err)
	}
	if _, err := d.Stat(t.Context(), "c"); err == nil {
		t.Error("c was sent after the refusal")
	}
}

func TestStopOnInvalidNameInBatch(t *testing.T) {
	_, d := open()
	files := map[string]string{"bad\x01name": "1", "valid": "2"}
	result, err := bulk.Send(t.Context(), d, seq(files), bulk.Options{StopOnRefusal: true})
	if err == nil || len(result.Refused) != 1 || result.Refused[0].File.Path != "bad\x01name" || result.Files != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if _, err := d.Stat(t.Context(), "valid"); err == nil {
		t.Error("valid file was sent after the refusal")
	}
}

// moving writes to the file while it is being read.
type moving struct {
	*os.File
	change func()
}

func (m moving) ReadAt(p []byte, off int64) (int, error) {
	n, err := m.File.ReadAt(p, off)
	if len(p) > 1 {
		m.change()
	}
	return n, err
}

func TestFileChangingWhileRead(t *testing.T) {
	dir := t.TempDir()
	when := time.Now().Add(-time.Hour)
	write := func(name, text string) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Error(err)
		}
		when = when.Add(time.Second)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Error(err)
		}
	}
	var mu sync.Mutex // files are read by several goroutines
	file := func(name string, change func(int)) bulk.File {
		times := 0
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return bulk.File{Path: name, Size: info.Size(), Open: func() (bulk.Source, error) {
			f, err := os.Open(filepath.Join(dir, name))
			return moving{f, func() {
				mu.Lock()
				defer mu.Unlock()
				times++
				change(times)
			}}, err
		}}
	}
	for _, name := range []string{"once", "always", "grows", "big"} {
		write(name, "aaaa")
	}
	write("big", strings.Repeat("a", 100<<10))
	files := []bulk.File{
		file("once", func(n int) {
			if n == 1 {
				write("once", "bbbb")
			}
		}),
		file("always", func(n int) { write("always", "cccc") }),
		file("grows", func(n int) {
			if n == 1 {
				write("grows", "aaaaMORE")
			}
		}),
		file("big", func(n int) {
			if n == 1 {
				write("big", "short now")
			}
		}),
	}
	_, d := open()
	result, err := bulk.Send(t.Context(), d, func(yield func(bulk.File, error) bool) {
		for _, f := range files {
			yield(f, nil)
		}
	}, bulk.Options{Parallel: 1})
	if err != nil || result.Files != 3 || len(result.Refused) != 1 || result.Refused[0].File.Path != "always" {
		t.Fatalf("%+v %v", result, err)
	}
	onDrive(t, d, map[string]string{"once": "bbbb", "grows": "aaaaMORE", "big": "short now"})
}

func TestCanceledOpenIsRefusedWhileSendIsActive(t *testing.T) {
	_, d := open()
	files := func(yield func(bulk.File, error) bool) {
		yield(bulk.File{Path: "skipped", Open: func() (bulk.Source, error) {
			return nil, context.Canceled
		}}, nil)
	}
	result, err := bulk.Send(t.Context(), d, files, bulk.Options{})
	if err != nil || len(result.Refused) != 1 || !errors.Is(result.Refused[0].Err, context.Canceled) {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestCancel(t *testing.T) {
	_, d := open()
	files := sample(200)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result, err := bulk.Send(ctx, d, seq(files), bulk.Options{MaxOps: 10, Commits: 1, Progress: func(p bulk.Progress) {
		if p.Files > 0 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || result.Files == 0 || result.Files == len(files) || len(result.Refused) != 0 {
		t.Fatalf("%d files, %d refused, %v", result.Files, len(result.Refused), err)
	}
	page, err := d.List(t.Context(), api.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	there := 0
	for _, e := range page.Entries {
		if e.Kind == api.File {
			there++
		}
	}
	if there != result.Files {
		t.Errorf("%d files on the drive, %d counted", there, result.Files)
	}
	if _, err := bulk.Send(t.Context(), d, seq(files), bulk.Options{}); err != nil {
		t.Fatal(err)
	}
	onDrive(t, d, files)
}

// hasty gives up a commit as soon as its context ends, as the HTTP client does.
type hasty struct {
	api.Drive
	cancel context.CancelFunc
}

func (h hasty) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	h.cancel()
	if err := ctx.Err(); err != nil {
		return api.CommitResult{}, err
	}
	return h.Drive.Commit(ctx, req)
}

// A commit that has left is waited for, so that the count says what arrived.
func TestCancelWaitsForTheCommitOnItsWay(t *testing.T) {
	_, d := open()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result, err := bulk.Send(ctx, hasty{d, cancel}, seq(sample(30)), bulk.Options{MaxOps: 10, Commits: 1})
	if !errors.Is(err, context.Canceled) || result.Files != 10 {
		t.Fatalf("%d files, %v", result.Files, err)
	}
}

type down struct{ api.Drive }

func (down) Commit(context.Context, api.CommitRequest) (api.CommitResult, error) {
	return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "gone")
}

func TestServerGone(t *testing.T) {
	_, d := open()
	result, err := bulk.Send(t.Context(), down{d}, seq(sample(30)), bulk.Options{MaxOps: 10, Patience: 200 * time.Millisecond})
	if api.CodeOf(err) != api.CodeUnavailable || result.Files != 0 || len(result.Refused) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
}

// away does not answer the first few commits.
type away struct {
	api.Drive
	left *atomic.Int32
}

func (a away) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if a.left.Add(-1) >= 0 {
		return api.CommitResult{}, &api.Error{Code: api.CodeUnavailable, Message: "gone", NoAnswer: true}
	}
	return a.Drive.Commit(ctx, req)
}

func TestServerAway(t *testing.T) {
	_, d := open()
	var left atomic.Int32
	left.Store(2)
	files := sample(5)
	var told []bool
	result, err := bulk.Send(t.Context(), away{d, &left}, seq(files), bulk.Options{Commits: 1, Progress: func(p bulk.Progress) {
		told = append(told, p.NoAnswer)
	}})
	if err != nil || result.Files != len(files) || !slices.Contains(told, true) || told[len(told)-1] {
		t.Fatalf("%+v %v, told %v", result, err, told)
	}
}

// forgetful has lost the blocks by the time of the first commit.
type forgetful struct {
	api.Drive
	asked *int
}

func (f forgetful) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if *f.asked++; *f.asked == 1 {
		return api.CommitResult{}, api.Errorf(api.CodeMissing, "send the blocks")
	}
	return f.Drive.Commit(ctx, req)
}

func TestMissingBlocksAreSentAgain(t *testing.T) {
	_, d := open()
	files := sample(3)
	result, err := bulk.Send(t.Context(), forgetful{d, new(int)}, seq(files), bulk.Options{Commits: 1})
	if err != nil || result.Files != len(files) || len(result.Refused) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	onDrive(t, d, files)
}
