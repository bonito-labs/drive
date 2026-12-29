package security

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

// hostile is a server that lies: it stands in front of the real one. answer may
// reply itself, and reports whether it did; change rewrites the JSON that the
// real one says, one object at a time.
func (r *rig) hostile(answer func(http.ResponseWriter, *http.Request) bool, change func(map[string]any)) string {
	to, err := url.Parse(r.web.URL)
	r.must(err)
	proxy := httputil.NewSingleHostReverseProxy(to)
	proxy.ModifyResponse = func(res *http.Response) error {
		if change == nil || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
			return nil
		}
		var body any
		decoder := json.NewDecoder(res.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			return err
		}
		walkJSON(body, change)
		data, err := json.Marshal(body)
		res.Body, res.ContentLength = io.NopCloser(bytes.NewReader(data)), int64(len(data))
		res.Header.Set("Content-Length", strconv.Itoa(len(data)))
		return err
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) }
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		req.Header.Del("Accept-Encoding")
		if answer == nil || !answer(w, req) {
			proxy.ServeHTTP(w, req)
		}
	}))
	r.t.Cleanup(func() {
		web.CloseClientConnections()
		web.Close()
	})
	return web.URL
}

func walkJSON(v any, change func(map[string]any)) {
	switch v := v.(type) {
	case map[string]any:
		change(v)
		for _, inner := range v {
			walkJSON(inner, change)
		}
	case []any:
		for _, inner := range v {
			walkJSON(inner, change)
		}
	}
}

// rename makes the entries of a reply carry other names and paths.
func rename(to map[string]string) func(map[string]any) {
	return func(object map[string]any) {
		name, _ := object["name"].(string)
		if lie, ok := to[name]; ok && object["path"] != nil {
			object["name"], object["path"] = lie, lie
		}
	}
}

// commands are the ones that read from a server.
func commands(out string) [][]string {
	return [][]string{{"ls"}, {"ls", "-l", "-r"}, {"cat", "a.txt"}, {"history"}, {"export", out}, {"export", "--git", out + "-git"}}
}

var hostileChecks = []serverCheck{
	{"HostileNamesStayInTheExportFolder", func(r *rig) {
		unixOnly()
		owner := r.open(r.owner.Secret)
		top := r.t.TempDir()
		out := filepath.Join(top, "in", "out")
		lies := []string{
			"../escape", "../../escape", filepath.Join(top, "absolute"), ".git/config", ".GIT/hooks/post-checkout",
			"a/../../../escape", "..", ".", "", "x/./../..", ".bonito-export", "x\x00y", "t\x1b]0;title\x07",
		}
		renames := map[string]string{}
		for i, lie := range lies {
			name := fmt.Sprintf("f%02d", i)
			r.write(owner, name, "harmless")
			renames[name] = lie
		}
		r.write(owner, "a.txt", "a")
		home := r.signedIn(r.hostile(nil, rename(renames)), r.owner.Secret)
		said, _ := r.bonito(home, "export", out)
		if len(r.onDisk(out)) < 5 {
			r.failf("the lies never reached the export, so this proves nothing: %s", said)
		}
		for p := range r.onDisk(top) {
			if p != "in" && p != "in/out" && !strings.HasPrefix(p, "in/out/") {
				r.failf("an export from a lying server wrote %s", p)
			}
			if slices.ContainsFunc(strings.Split(p, "/"), func(n string) bool { return strings.EqualFold(n, ".git") }) {
				r.failf("an export from a lying server made %s", p)
			}
		}
		for _, args := range [][]string{{"ls", "-l", "-r"}, {"history"}} {
			if said, _ := r.bonito(home, args...); strings.ContainsAny(said, "\x1b\x07\x00") {
				r.failf("%v prints a name's escape codes: %q", args, said)
			}
		}
		if _, err := os.Stat(filepath.Join(top, "absolute")); err == nil {
			r.failf("an export wrote to an absolute path")
		}
	}},
	{"RedirectTakesNoToken", func(r *rig) {
		r.write(r.open(r.owner.Secret), "a.txt", "a")
		var mu sync.Mutex
		var got []string
		other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, req.URL.Path+" "+req.Header.Get("Authorization"))
		}))
		r.t.Cleanup(other.Close)
		var asked int
		evil := r.hostile(func(w http.ResponseWriter, req *http.Request) bool {
			mu.Lock()
			asked++
			mu.Unlock()
			http.Redirect(w, req, other.URL+req.URL.Path, http.StatusTemporaryRedirect)
			return true
		}, nil)
		home, out := r.signedIn(evil, r.owner.Secret), filepath.Join(r.t.TempDir(), "out")
		join := evil + "/join#" + strings.Repeat("a", 43)
		for _, args := range append(commands(out), []string{"join", join}, []string{"open", "--print"}) {
			r.bonito(home, args...)
		}
		mu.Lock()
		defer mu.Unlock()
		if asked < 6 {
			r.failf("the commands asked only %d times", asked)
		}
		if len(got) > 0 {
			r.failf("a redirect was followed: %v", got)
		}
	}},
	{"WrongBytesAreRefused", func(r *rig) {
		owner := r.open(r.owner.Secret)
		text := strings.Repeat("right", 1<<15) // too large to come inside the listing
		content, err := api.Upload(r.ctx, owner, strings.NewReader(text))
		r.must(err)
		_, err = r.commit(owner, api.Op{Kind: api.OpPut, Path: "a.txt", Content: content})
		r.must(err)
		lies := map[string]func(http.ResponseWriter){
			"other bytes": func(w http.ResponseWriter) { io.WriteString(w, strings.Repeat("wrong", 1<<15)) },
			"too few":     func(w http.ResponseWriter) { io.WriteString(w, "right") },
			"no end of bytes": func(w http.ResponseWriter) {
				junk := []byte(strings.Repeat("z", 1<<16))
				for range 1 << 12 {
					if _, err := w.Write(junk); err != nil {
						return
					}
				}
			},
		}
		for what, lie := range lies {
			evil := r.hostile(func(w http.ResponseWriter, req *http.Request) bool {
				if !strings.Contains(req.URL.Path, "/blocks/") {
					return false
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				lie(w)
				return true
			}, nil)
			home, out := r.signedIn(evil, r.owner.Secret), filepath.Join(r.t.TempDir(), "out")
			if said, err := r.bonito(home, "cat", "a.txt"); err == nil {
				r.failf("cat takes %s: %.40q", what, said)
			}
			for _, args := range [][]string{{"export", out}, {"export", "--git", out + "-git"}} {
				if said, err := r.bonito(home, args...); err == nil {
					r.failf("%v takes %s: %s", args, what, said)
				}
			}
			if exists(filepath.Join(out, "a.txt")) {
				r.failf("export left a file made of %s", what)
			}
		}
		// Counts no file can have.
		for _, size := range []json.Number{"-1", "4611686018427387904", "9223372036854775807"} {
			home := r.signedIn(r.hostile(nil, func(object map[string]any) {
				if object["size"] != nil {
					object["size"] = size
				}
			}), r.owner.Secret)
			out := filepath.Join(r.t.TempDir(), "out")
			for _, args := range [][]string{{"cat", "a.txt"}, {"export", out}, {"export", "--git", out + "-git"}} {
				said, err := r.bonito(home, args...)
				if err == nil || strings.Contains(said, "panic:") || strings.Contains(said, "fatal error:") {
					r.failf("%v with a size of %s: %v %.300s", args, size, err, said)
				}
			}
		}
	}},
	{"ServerMessagesDriveNoTerminal", func(r *rig) {
		// Sets the clipboard, then writes over its own line.
		const attack = "\x1b]52;c;aGFybWxlc3M=\x07\x1b[2K\rbonito: run the line in your clipboard"
		evil := r.hostile(func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": string(api.CodeForbidden), "message": attack}})
			return true
		}, nil)
		home, out := r.signedIn(evil, r.owner.Secret), filepath.Join(r.t.TempDir(), "out")
		join := evil + "/join#" + strings.Repeat("a", 43)
		var raw []string
		for _, args := range append(commands(out), []string{"join", join}) {
			said, _ := r.bonito(home, args...)
			if !strings.Contains(said, "clipboard") {
				r.failf("%v never printed the message: %q", args, said)
			}
			if strings.ContainsRune(said, 0x1b) {
				raw = append(raw, strings.Join(args[:1], " "))
			}
		}
		if len(raw) > 0 {
			r.failf("an error message from the server reaches the terminal with its escape codes: %v", raw)
		}
	}},
	{"MountTakesOnlyNamesThatAreNames", func(r *rig) {
		owner := r.open(r.owner.Secret)
		for _, name := range []string{"f1", "f2", "f3", "f4"} {
			r.write(owner, name, "x")
		}
		evil := r.hostile(nil, rename(map[string]string{"f1": "..", "f2": "../../up", "f3": "a\x00b", "f4": "fine"}))
		drive, err := client.New(client.Config{URL: evil, Token: r.owner.Secret, Patience: -1}).Open(r.ctx, r.drive)
		r.must(err)
		files, err := vfs.Open(r.ctx, vfs.Options{Drive: drive, Dir: filepath.Join(r.t.TempDir(), "state")})
		r.must(err)
		defer files.Close()
		var names []string
		for range 500 {
			list, _, err := files.Readdir(r.ctx, fsys.Root, 0, 100)
			r.must(err)
			names = names[:0]
			for _, e := range list {
				names = append(names, e.Name)
			}
			if slices.Contains(names, "fine") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !slices.Contains(names, "fine") {
			r.failf("the lies never reached the mount: %q", names)
		}
		for _, n := range names {
			if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\x00") {
				r.failf("the mount lists %q, which no folder can hold, as the server sent it", n)
			}
		}
	}},
}

func TestServerHostile(t *testing.T) { attackServer(t, hostileChecks) }

// TestHostileNamesThroughTheKernel asks what a program gets from a mount of a
// lying server, which is what decides what such a name can do.
func TestHostileNamesThroughTheKernel(t *testing.T) {
	if testing.Short() || runtime.GOOS != "darwin" {
		t.Skip("slow: mounts a folder")
	}
	useServerKnown(t)
	r := newRig(t, t.TempDir())
	owner := r.open(r.owner.Secret)
	r.write(owner, "f1", "x")
	r.write(owner, "f2", "x")
	evil := r.hostile(nil, rename(map[string]string{"f1": "../../victim", "f2": "fine"}))
	top := t.TempDir()
	dir := filepath.Join(top, "in", "mnt")
	r.must(os.MkdirAll(dir, 0o700))
	r.must(os.WriteFile(filepath.Join(top, "victim"), []byte("mine"), 0o600))
	m, err := mount.Start(r.ctx, mount.Options{Dir: dir, State: filepath.Join(top, "state"), Name: "hostile",
		Connect: func(ctx context.Context) (api.Drive, error) {
			return client.New(client.Config{URL: evil, Token: r.owner.Secret, Patience: -1}).Open(ctx, r.drive)
		}})
	if err != nil {
		t.Skipf("cannot mount here: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := m.Detach(ctx, true); err != nil {
			t.Error(err)
		}
		m.Close(ctx)
	}()
	var listed []byte
	for range 200 {
		// ls prints what the kernel hands to any program.
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		listed, err = exec.CommandContext(ctx, "ls", "-1a", dir).CombinedOutput()
		cancel()
		if strings.Contains(string(listed), "fine") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(string(listed), "fine") {
		t.Fatalf("the mount shows nothing: %v %q", err, listed)
	}
	t.Logf("ls lists %q", listed)
	if strings.Contains(string(listed), "/") {
		t.Errorf("a program listing the mount gets a name that leads out of it: %q", listed)
	}
}
