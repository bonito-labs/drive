package remote

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemory(t *testing.T) { contract(t, NewMemory()) }

func TestS3(t *testing.T) { contract(t, newFake().openS3(t)) }

func TestSupabase(t *testing.T) {
	f := newFake()
	f.none = true
	contract(t, f.openSupabase(t))
}

func TestRealSupabase(t *testing.T) {
	c := Config{URL: os.Getenv("BONITO_TEST_SUPABASE_URL"), Key: os.Getenv("BONITO_TEST_SUPABASE_KEY"), Folder: "test " + fmt.Sprint(time.Now().UnixNano())}
	if c.URL == "" {
		t.Skip("set BONITO_TEST_SUPABASE_URL and BONITO_TEST_SUPABASE_KEY to a project for tests")
	}
	contract(t, open(t, c))
	unluckyRace(t, open(t, c))
}

func TestRealS3(t *testing.T) {
	c := Config{
		Address: os.Getenv("BONITO_TEST_BUCKET"), Folder: "test " + fmt.Sprint(time.Now().UnixNano()),
		AccessKey: os.Getenv("AWS_ACCESS_KEY_ID"), SecretKey: os.Getenv("AWS_SECRET_ACCESS_KEY"), SessionToken: os.Getenv("AWS_SESSION_TOKEN"),
	}
	if c.Address == "" {
		t.Skip("set BONITO_TEST_BUCKET, as in s3://test?endpoint=http://127.0.0.1:9000, and its keys")
	}
	contract(t, open(t, c))
	unluckyRace(t, open(t, c))
}

func list(t testing.TB, o Objects, prefix, after string) (names []string) {
	t.Helper()
	if err := o.List(t.Context(), prefix, after, func(o Object) error { names = append(names, o.Name); return nil }); err != nil {
		t.Fatal(err)
	}
	return names
}

func part(o Objects, ctx context.Context, name string, offset, length int64) ([]byte, error) {
	r, err := o.Get(ctx, name, offset, length)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// contract is what everything in this package has to do. It leaves nothing behind.
func contract(t *testing.T, o Objects) {
	ctx := t.Context()
	if err := Check(ctx, o); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var group sync.WaitGroup
		gate := make(chan struct{}, 16)
		err := o.List(context.Background(), "", "", func(found Object) error {
			gate <- struct{}{}
			group.Go(func() {
				if err := o.Delete(context.Background(), found.Name); err != nil {
					t.Error(err)
				}
				<-gate
			})
			return nil
		})
		group.Wait()
		if err != nil {
			t.Error(err)
		}
	})
	if left := list(t, o, "", ""); len(left) > 0 {
		t.Fatal("Check left", left)
	}

	t.Run("objects", func(t *testing.T) {
		const name = "some/odd name+(1)&=@,!*'.x"
		if _, err := part(o, ctx, name, 0, -1); !errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrUnavailable) {
			t.Error("Get of nothing:", err)
		}
		if _, err := part(o, ctx, name, 0, 0); !errors.Is(err, fs.ErrNotExist) {
			t.Error("Get of a part of nothing:", err)
		}
		if _, err := o.Size(ctx, name); !errors.Is(err, fs.ErrNotExist) {
			t.Error("Size of nothing:", err)
		}
		if err := o.Delete(ctx, name); err != nil {
			t.Error("Delete of nothing:", err)
		}
		if err := o.Create(ctx, name, []byte("0123456789")); err != nil {
			t.Fatal(err)
		}
		for range 2 { // the same data is no excuse
			if err := o.Create(ctx, name, []byte("0123456789")); !errors.Is(err, ErrExists) {
				t.Error("Create of a name that is taken:", err)
			}
		}
		for _, c := range []struct {
			offset, length int64
			want           string
		}{{0, -1, "0123456789"}, {0, 3, "012"}, {4, 2, "45"}, {4, -1, "456789"}, {4, math.MaxInt64, "456789"}, {8, 100, "89"}, {0, 100, "0123456789"}, {9, 1, "9"}, {10, 1, ""}, {10, -1, ""}, {50, 5, ""}, {3, 0, ""}} {
			if got, err := part(o, ctx, name, c.offset, c.length); err != nil || string(got) != c.want {
				t.Errorf("Get %d %d: %q %v", c.offset, c.length, got, err)
			}
		}
		for i := range 5 {
			want := bytes.Repeat([]byte{byte(i)}, i*1000)
			if err := o.Put(ctx, name, want); err != nil {
				t.Fatal(err)
			}
			if got, err := part(o, ctx, name, 0, -1); err != nil || !bytes.Equal(got, want) {
				t.Errorf("Put %d: got %d bytes, %v", i, len(got), err)
			}
			if size, err := o.Size(ctx, name); err != nil || size != int64(len(want)) {
				t.Errorf("Put %d: the size is %d, %v", i, size, err)
			}
			if got, err := part(o, ctx, name, 0, 10); err != nil || !bytes.Equal(got, want[:min(10, len(want))]) {
				t.Errorf("Put %d: got a part of %d bytes, %v", i, len(got), err)
			}
		}
		if err := o.Delete(ctx, name); err != nil {
			t.Fatal(err)
		}
		if _, err := part(o, ctx, name, 0, -1); !errors.Is(err, fs.ErrNotExist) {
			t.Error("Get of a deleted object:", err)
		}
		if err := o.Create(ctx, name, nil); err != nil {
			t.Error("Create of a name that is free again:", err)
		}
		big := bytes.Repeat([]byte("0123456789abcdef"), 5<<20/16)
		if err := o.Put(ctx, name, big); err != nil {
			t.Fatal(err)
		}
		if got, err := part(o, ctx, name, 0, -1); err != nil || !bytes.Equal(got, big) {
			t.Error("5 MiB came back as", len(got), err)
		}
	})

	t.Run("race", func(t *testing.T) {
		for round := range 10 {
			name := fmt.Sprint("race/", round)
			var results [16]error
			var group sync.WaitGroup
			start := make(chan struct{})
			for i := range results {
				group.Go(func() {
					<-start
					results[i] = o.Create(ctx, name, fmt.Append(nil, i))
				})
			}
			close(start)
			group.Wait()
			var won []string
			for i, err := range results {
				if err == nil {
					won = append(won, fmt.Sprint(i))
				} else if !errors.Is(err, ErrExists) {
					t.Error(err)
				}
			}
			if got, err := part(o, ctx, name, 0, -1); err != nil || !slices.Equal(won, []string{string(got)}) {
				t.Fatalf("%v won and %q is there, %v", won, got, err)
			}
		}
	})

	t.Run("list", func(t *testing.T) {
		var want []string
		for i := range 1100 {
			want = append(want, fmt.Sprintf("list/%05d", i*7))
		}
		others := []string{"list/A", "list/a", "list/a-b", "list/ab/c", "list/a.b", "list/_", "list/Z/1", "list_/x", "list%/x", "lisT/x"}
		others = slices.DeleteFunc(others, func(s string) bool { return strings.Contains(s, "%") }) // Supabase does not take it
		var group sync.WaitGroup
		gate := make(chan struct{}, 16)
		for _, name := range slices.Concat(want, others) {
			gate <- struct{}{}
			group.Go(func() {
				if err := o.Put(ctx, name, []byte(name)); err != nil {
					t.Error(err)
				}
				<-gate
			})
		}
		group.Wait()
		for _, name := range others {
			if strings.HasPrefix(name, "list/") {
				want = append(want, name)
			}
		}
		slices.Sort(want)
		if got := list(t, o, "list/", ""); !slices.Equal(got, want) {
			t.Fatalf("listed %d of %d", len(got), len(want))
		}
		for _, after := range []string{"list/00007", "list/00008", "list/07000", "list/a", "list/zzz", "a", "z"} {
			var rest []string
			for _, name := range want {
				if name > after {
					rest = append(rest, name)
				}
			}
			if got := list(t, o, "list/", after); !slices.Equal(got, rest) {
				t.Errorf("after %s: %d of %d", after, len(got), len(rest))
			}
		}
		if got := list(t, o, "list/a", ""); !slices.Equal(got, []string{"list/a", "list/a-b", "list/a.b", "list/ab/c"}) {
			t.Error(got)
		}
		if got := list(t, o, "list_", ""); !slices.Equal(got, []string{"list_/x"}) {
			t.Error(got)
		}
		if got := list(t, o, "nothing/", ""); len(got) > 0 {
			t.Error(got)
		}
		stop, calls := errors.New("stop"), 0
		if err := o.List(ctx, "list/", "", func(o Object) error {
			if calls++; o.Size != int64(len(o.Name)) {
				t.Error(o)
			}
			return stop
		}); !errors.Is(err, stop) || calls != 1 {
			t.Error(calls, err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := o.Create(ctx, "canceled", nil); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		if _, err := o.Get(ctx, "canceled", 0, -1); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
}

// both runs a test against the two protocols.
func both(t *testing.T, test func(t *testing.T, f *fake, o Objects)) {
	t.Run("s3", func(t *testing.T) { f := newFake(); test(t, f, f.openS3(t)) })
	t.Run("supabase", func(t *testing.T) { f := newFake(); test(t, f, f.openSupabase(t)) })
}

func lose(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
	serve(httptest.NewRecorder(), r)
	panic(http.ErrAbortHandler)
}

func answer(status int, after string) func(http.ResponseWriter, *http.Request, http.HandlerFunc) bool {
	return func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Retry-After", after)
		w.WriteHeader(status)
		return true
	}
}

func cut(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
	if r.Method == http.MethodHead {
		return lose(w, r, serve)
	}
	whole := httptest.NewRecorder()
	serve(whole, r)
	for name, values := range whole.Header() {
		w.Header()[name] = values
	}
	w.Header().Set("Content-Length", fmt.Sprint(whole.Body.Len()))
	w.WriteHeader(whole.Code)
	w.Write(whole.Body.Bytes()[:whole.Body.Len()/2])
	http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

// Two of three requests go wrong, each in another way, and nobody notices.
func TestTrouble(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		drop := func(http.ResponseWriter, *http.Request, http.HandlerFunc) bool { panic(http.ErrAbortHandler) }
		ways := []func(http.ResponseWriter, *http.Request, http.HandlerFunc) bool{lose, answer(503, ""), cut, drop, answer(429, "0"), lose, answer(500, "")}
		var mu sync.Mutex
		tried, next := map[string]int{}, 0
		f.trouble = func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
			data, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(data))
			q := r.URL.Query()
			q.Del("cacheNonce")
			// Racers send the same requests, so tell them apart by what they send.
			id := fmt.Sprint(r.Method, r.URL.Path, q, r.Header.Get("Range"), r.Header.Get(madeBy), hash(data))
			mu.Lock()
			tried[id]++
			turn, way := tried[id], ways[next%len(ways)]
			if turn%3 != 0 {
				next++
			}
			mu.Unlock()
			return turn%3 != 0 && way(w, r, serve)
		}
		switch o := o.(type) { // concurrent calls can share a turn
		case *s3:
			o.pause = 100 * time.Microsecond
		case *supabase:
			o.pause = 100 * time.Microsecond
		}
		ctx := t.Context()
		for i := range 40 {
			name, data := fmt.Sprint("n/", i), bytes.Repeat([]byte{byte(i)}, 1000)
			if err := o.Create(ctx, name, data); err != nil {
				t.Fatal(i, err)
			}
			if err := o.Create(ctx, name, data); !errors.Is(err, ErrExists) {
				t.Fatal(i, err)
			}
			if got, err := part(o, ctx, name, 0, -1); err != nil || !bytes.Equal(got, data) {
				t.Fatal(i, len(got), err)
			}
			if got, err := part(o, ctx, name, 100, 500); err != nil || !bytes.Equal(got, data[100:600]) {
				t.Fatal(i, len(got), err)
			}
			if size, err := o.Size(ctx, name); err != nil || size != 1000 {
				t.Fatal(i, size, err)
			}
			if err := o.Put(ctx, name, data[:i]); err != nil {
				t.Fatal(i, err)
			}
			if i%2 == 0 {
				if err := o.Delete(ctx, name); err != nil {
					t.Fatal(i, err)
				}
			}
		}
		if got := list(t, o, "", ""); len(got) != 20 {
			t.Fatal(got)
		}
	})
}

func isCreate(r *http.Request) bool {
	return r.URL.Path == "/storage/v1/object/move" || r.Header.Get("If-None-Match") != ""
}

func TestCreateWithoutAnAnswer(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		ctx := t.Context()
		blind := false
		f.trouble = func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
			return isCreate(r) && lose(w, r, serve) || blind && r.Method != http.MethodPost && r.Method != http.MethodPut && answer(503, "")(w, r, serve)
		}
		if err := o.Create(ctx, "a", []byte("x")); err != nil {
			t.Error("its own object is there, and it says", err)
		}
		if err := o.Create(ctx, "a", []byte("x")); !errors.Is(err, ErrExists) {
			t.Error("another call's object is there, and it says", err)
		}
		blind = true
		before := f.requests()
		if err := o.Create(ctx, "b", []byte("x")); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrExists) {
			t.Error("nobody can know, and it says", err)
		}
		if n := f.requests() - before; n > 4*tries {
			t.Error(n, "requests")
		}
	})
}

// A move that the server only gets to after everybody has given up must not
// make the object appear.
func TestLateMove(t *testing.T) {
	f := newFake()
	o := f.openSupabase(t)
	var late []func()
	f.trouble = func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
		if !isCreate(r) {
			return false
		}
		data, _ := io.ReadAll(r.Body)
		again := httptest.NewRequest(r.Method, r.URL.String(), bytes.NewReader(data))
		again.Header = r.Header.Clone()
		f.mu.Lock()
		late = append(late, func() { serve(httptest.NewRecorder(), again) })
		f.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	if err := o.Create(t.Context(), "a", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	// The server also locks f.mu when it handles a replayed move.
	f.mu.Lock()
	moves := slices.Clone(late)
	f.mu.Unlock()
	for _, move := range moves {
		move()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(moves) != tries || len(late) != len(moves) || len(f.objects) > 0 {
		t.Fatal(len(moves), len(late), f.objects)
	}
}

func TestRefusedAfterALostAnswer(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		n := 0
		f.trouble = func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
			if n++; n == 1 {
				lose(w, r, serve)
			}
			return answer(403, "")(w, r, serve)
		}
		if err := o.Put(t.Context(), "a", nil); !errors.Is(err, ErrUnavailable) {
			t.Error(err)
		}
		if err := o.Put(t.Context(), "a", nil); err == nil || errors.Is(err, ErrUnavailable) {
			t.Error(err)
		}
	})
}

func TestWaits(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		way := answer(429, "1")
		n := 0
		f.trouble = func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
			n++
			return n == 1 && way(w, r, serve)
		}
		began := time.Now()
		if err := o.Put(t.Context(), "a", nil); err != nil || time.Since(began) < time.Second {
			t.Error(time.Since(began), err)
		}
		n, way = 0, answer(503, "3600")
		began = time.Now()
		if err := o.Put(t.Context(), "a", nil); !errors.Is(err, ErrUnavailable) || n != 1 || time.Since(began) > 10*time.Second {
			t.Error(time.Since(began), n, err)
		}
		n, way = 0, answer(503, "20")
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		began = time.Now()
		if err := o.Put(ctx, "a", nil); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 10*time.Second {
			t.Error(time.Since(began), err)
		}
	})
}

func TestStalls(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		switch o := o.(type) {
		case *s3:
			o.stall = 50 * time.Millisecond
		case *supabase:
			o.stall = 50 * time.Millisecond
		}
		if err := o.Put(t.Context(), "a", []byte("0123456789")); err != nil {
			t.Fatal(err)
		}
		silent, begun := false, false
		var asked atomic.Int32
		f.trouble = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			if silent {
				asked.Add(1)
				<-r.Context().Done()
			} else if !begun {
				begun = true
				w.Header().Set("Content-Length", "10")
				w.Header().Set("ETag", `"`+hash([]byte("0123456789"))+`"`)
				io.WriteString(w, "0123")
				http.NewResponseController(w).Flush()
				<-r.Context().Done()
				return true
			}
			return silent
		}
		if got, err := part(o, t.Context(), "a", 0, -1); string(got) != "0123456789" {
			t.Errorf("%q %v", got, err)
		}
		silent = true
		if _, err := o.Size(t.Context(), "a"); !errors.Is(err, errStalled) || !errors.Is(err, ErrUnavailable) {
			t.Error(err)
		}
		if n := asked.Load(); n != 2 { // each one takes long
			t.Error("a silent storage was asked", n, "times")
		}
	})
}

func TestListTellsTheHash(t *testing.T) {
	both(t, func(t *testing.T, _ *fake, o Objects) {
		data := []byte("0123456789")
		if err := o.Put(t.Context(), "a", data); err != nil {
			t.Fatal(err)
		}
		if err := o.List(t.Context(), "a", "", func(o Object) error {
			if o.MD5 != md5Of(data) {
				t.Errorf("%+v", o)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	for tag, want := range map[string]string{`"` + md5Of(nil) + `-2"`: "", "": "", `"` + strings.ToUpper(md5Of(nil)) + `"`: md5Of(nil)} {
		if got := md5In(tag); got != want {
			t.Errorf("%s is %q", tag, got)
		}
	}
}

func TestChangedWhileRead(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		ctx := t.Context()
		if err := o.Put(ctx, "a", bytes.Repeat([]byte("a"), 1000)); err != nil {
			t.Fatal(err)
		}
		n := 0
		f.trouble = func(w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) bool {
			n++
			return n == 1 && cut(w, r, serve)
		}
		r, err := o.Get(ctx, "a", 0, -1)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if err := o.Put(ctx, "a", bytes.Repeat([]byte("b"), 1000)); err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(r); !errors.Is(err, ErrUnavailable) || bytes.Contains(got, []byte("b")) {
			t.Errorf("%q %v", got, err)
		}
	})
}

func TestCheckRefuses(t *testing.T) {
	refuses := func(t *testing.T, o Objects, want string) {
		t.Helper()
		err := Check(t.Context(), o)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "do-not-show") {
			t.Errorf("%v, want %s", err, want)
		}
	}
	both(t, func(t *testing.T, f *fake, o Objects) {
		f.private = false
		_, isS3 := o.(*s3)
		if isS3 {
			refuses(t, o, "anyone can read")
		} else {
			refuses(t, o, "is public")
		}
		f.private = true
		f.trouble = answer(401, "")
		refuses(t, o, "key")
		f.trouble = answer(502, "")
		refuses(t, o, "cannot be reached")
		f.trouble = answer(302, "")
		refuses(t, o, "302")
		f.trouble = func(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc) bool {
			io.WriteString(w, "<html>Welcome to the hotel")
			return true
		}
		refuses(t, o, "")
	})
	f := newFake()
	f.atomic = false
	refuses(t, f.openS3(t), "overwrite each other")
	if len(f.objects) > 0 {
		t.Error("Check left", f.objects)
	}
	f = newFake()
	f.none = true
	refuses(t, f.openS3(t), "Create a private one first")
	f = newFake()
	f.trouble = answer(540, "")
	refuses(t, f.openSupabase(t), "paused")
	if f.requests() != 1 {
		t.Error(f.requests(), "requests to a paused project")
	}
	refuses(t, quick(open(t, Config{URL: f.start(t, f.serveSupabase), Key: "sb_secret_do-not-show-another"})), "paused")
	f.trouble = nil
	refuses(t, quick(open(t, Config{URL: f.start(t, f.serveSupabase), Key: "sb_secret_do-not-show-another"})), "Supabase refuses the key")
	refuses(t, quick(open(t, Config{URL: "https://nothing.invalid", Key: testKey})), "")
	refuses(t, quick(open(t, Config{URL: "http://127.0.0.1:1", Key: testKey})), "cannot be reached")
}

func TestCheckClearsOldUploads(t *testing.T) {
	f := newFake()
	o := f.openSupabase(t)
	f.objects["my folder/.new/old"] = fakeObject{made: time.Now().Add(-25 * time.Hour)}
	f.objects["my folder/.new/young"] = fakeObject{made: time.Now()}
	f.objects["my folder/kept"] = fakeObject{made: time.Now().Add(-25 * time.Hour)}
	if err := Check(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.objects["my folder/.new/old"]; ok || len(f.objects) != 2 {
		t.Error(f.objects)
	}
	if got := list(t, o, "", ""); !slices.Equal(got, []string{"kept"}) {
		t.Error(got)
	}
}

func TestBucketThatIsGone(t *testing.T) {
	both(t, func(t *testing.T, f *fake, o Objects) {
		f.none = true
		if err := o.List(t.Context(), "", "", func(Object) error { return nil }); err == nil {
			t.Error("it is listed as empty")
		}
		if _, err := o.Get(t.Context(), "a", 0, -1); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Error(err)
		}
	})
}

func jwt(claims string) string {
	return "eyJhbGciOiJIUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".do-not-show"
}

func TestOpenRefuses(t *testing.T) {
	const url, ref = "https://abcdefghijklmnopqrst.supabase.co", "abcdefghijklmnopqrst"
	for _, c := range []struct {
		Config
		want string
	}{
		{Config{}, "missing"},
		{Config{URL: url, Address: "s3://b"}, "not both"},
		{Config{URL: "abcdefghijklmnopqrst"}, "looks like"},
		{Config{URL: "https://supabase.com/dashboard/project/" + ref, Key: testKey}, "looks like"},
		{Config{URL: "http://abcdefghijklmnopqrst.supabase.co", Key: testKey}, "https://"},
		{Config{URL: url}, "missing"},
		{Config{URL: url, Key: "sb_publishable_do-not-show"}, "publishable"},
		{Config{URL: url, Key: "sbp_do-not-show"}, "not the secret key"},
		{Config{URL: url, Key: "sb_secret_do-not\nshow"}, "Copy it again"},
		{Config{URL: url, Key: jwt(`{"role":"anon"}`)}, "anon key"},
		{Config{URL: url, Key: jwt(`{"role":"service_role","ref":"zzzzzzzzzzzzzzzzzzzz"}`)}, "belongs to the project"},
		{Config{URL: url, Key: testKey, Bucket: "a/b"}, "name of a bucket"},
		{Config{URL: url, Key: testKey, Folder: "a/../b"}, "cannot be the name"},
		{Config{URL: url, Key: testKey, Folder: "é"}, "English letters"},
		{Config{Address: "b", AccessKey: "a", SecretKey: "b"}, "looks like"},
		{Config{Address: "s3://b", SecretKey: "do-not-show"}, "both"},
		{Config{Address: "s3://b?secret=x", AccessKey: "a", SecretKey: "b"}, "region and endpoint"},
	} {
		if o, err := Open(t.Context(), c.Config); err == nil || o != nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "do-not-show") {
			t.Errorf("%v, want %s", err, c.want)
		}
	}
	for _, c := range []Config{
		{URL: url + "/", Key: " " + testKey + "\n"},
		{URL: url, Key: jwt(`{"role":"service_role","ref":"` + ref + `"}`)},
		{URL: "https://files.example.com", Key: jwt(`{"role":"service_role","ref":"` + ref + `"}`)},
		{URL: "http://127.0.0.1:54321", Key: jwt(`{"role":"service_role"}`)},
	} {
		if _, err := Open(t.Context(), c); err != nil {
			t.Error(err)
		}
	}
	b := open(t, Config{Address: "s3://b/a/c?region=eu-1", AccessKey: "a", SecretKey: "b", Folder: "/d/"}).(*s3)
	if b.base.String() != "https://b.s3.eu-1.amazonaws.com/" || b.prefix != "a/c/d/" {
		t.Error(b.base, b.prefix)
	}
	for _, name := range []string{"", "/a", "a/", "a//b", "a/../b", ".", "é", "a\nb"} {
		if err := b.Create(t.Context(), name, nil); err == nil || errors.Is(err, ErrUnavailable) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// The first example of a signed GET in the documentation of S3.
func TestSignature(t *testing.T) {
	s := signer{
		region: "us-east-1", key: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		now: func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) },
	}
	req := httptest.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	s.sign(req, nil)
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41") {
		t.Fatal(got)
	}
}
