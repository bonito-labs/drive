package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

// exportWire counts what an export asks a real server for.
type exportWire struct {
	mu     sync.Mutex
	asked  map[string]int // by the last part of the path, "block" for one block
	hashes []int          // in each request for many
	refuse func(w http.ResponseWriter, kind string) bool
}

func (w *exportWire) take() (map[string]int, []int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	asked, hashes := w.asked, w.hashes
	w.asked, w.hashes = map[string]int{}, nil
	return asked, hashes
}

func wireExport(d *desk) *exportWire {
	d.t.Helper()
	w := &exportWire{asked: map[string]int{}}
	target, err := url.Parse(d.url)
	if err != nil {
		d.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		kind := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		if api.ValidHash(kind) {
			kind = "block"
		}
		var body struct{ Hashes []string }
		if kind == "read" {
			data, err := io.ReadAll(r.Body)
			if err != nil || json.Unmarshal(data, &body) != nil {
				d.t.Errorf("not a list of blocks: %q %v", data, err)
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
		w.mu.Lock()
		w.asked[kind]++
		if kind == "read" {
			w.hashes = append(w.hashes, len(body.Hashes))
		}
		refuse := w.refuse
		w.mu.Unlock()
		if refuse == nil || !refuse(rw, kind) {
			proxy.ServeHTTP(rw, r)
		}
	}))
	d.t.Cleanup(front.Close)
	if err := config.Update(d.getenv, func(c *config.Config) error {
		s, _, err := c.Pick("")
		s.URL = front.URL
		c.Set(s)
		return err
	}); err != nil {
		d.t.Fatal(err)
	}
	return w
}

// smallFiles puts files of many sizes in the drive and returns the tree an
// export of it makes.
func smallFiles(d *desk, count int) map[string]string {
	d.t.Helper()
	files := map[string]string{"empty": "", "é/ü ñ.txt": "unicode", "binary": "\x00\xff\r\n\x00"}
	for i := range count {
		files[fmt.Sprintf("docs/%03d", i)] = strings.Repeat(fmt.Sprintf("%d\n", i%(count-5)), 1+i*7) // some are the same
	}
	files["most"] = strings.Repeat("m", api.MaxInline)
	files["more"] = strings.Repeat("n", api.MaxInline+1)
	files["blocks"] = strings.Repeat("b", api.BlockSize+1)
	d.ok("import", "--drive", "team", folder(d.t, files), "team:")
	files["docs/"], files["é/"] = "", ""
	return files
}

func TestExportGathersSmallFiles(t *testing.T) {
	d := newDesk(t)
	want := smallFiles(d, 200)
	w := wireExport(d)
	dir := filepath.Join(t.TempDir(), "copy")
	d.ok("export", "--drive", "team", dir)
	checkExportTree(t, dir, want)
	asked, _ := w.take()
	// Only the two files over the limit are asked for one by one.
	if asked["manifest"] != 2 || asked["block"] != 3 || asked["read"] == 0 || asked["read"] > 5 {
		t.Errorf("first export: %v", asked)
	}

	d.ok("export", "--drive", "team", dir)
	if asked, _ := w.take(); asked["manifest"]+asked["block"]+asked["read"] != 0 {
		t.Errorf("nothing new: %v", asked)
	}

	for i := range 20 {
		name := fmt.Sprintf("docs/%03d", i)
		want[name] = fmt.Sprintf("new %d", i)
		d.at("team", name, want[name])
	}
	want["docs/005"] = "edited here"
	if err := os.WriteFile(filepath.Join(dir, "docs", "005"), []byte(want["docs/005"]), 0o644); err != nil {
		t.Fatal(err)
	}
	w.take()
	got := d.exits(ExitFailed, "changed_here_and_kept", "export", "--json", "--drive", "team", dir)
	var s exportSummary
	if json.Unmarshal([]byte(got.out), &s) != nil || s.Written != 19 || !slices.Equal(s.Kept, []string{"docs/005"}) || len(s.Failed) != 0 {
		t.Errorf("update: %+v", got)
	}
	checkExportTree(t, dir, want)
	if asked, hashes := w.take(); asked["manifest"]+asked["block"] != 0 || !slices.Equal(hashes, []int{20}) {
		t.Errorf("update: %v %v", asked, hashes)
	}
}

// Files that are here already are not downloaded to find that out.
func TestExportResumeGathersMissing(t *testing.T) {
	d := newDesk(t)
	want := smallFiles(d, 50)
	info, err := d.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	here := maps.Clone(want)
	maps.DeleteFunc(here, func(name, _ string) bool { return strings.HasSuffix(name, "/") || strings.HasSuffix(name, "7") })
	dir := folder(t, here)
	w := wireExport(d)
	d.ok("export", "--resume", "--at", fmt.Sprint(info.Seq), "--drive", "team", dir)
	checkExportTree(t, dir, want)
	if asked, hashes := w.take(); asked["manifest"]+asked["block"] != 0 || !slices.Equal(hashes, []int{5}) {
		t.Errorf("%v %v", asked, hashes)
	}
}

// What cannot be had together is asked for one by one, and so are the reasons.
func TestExportGathersNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(w http.ResponseWriter)
	}{
		{"not known to the server", func(w http.ResponseWriter) { http.NotFound(w, nil) }},
		{"refused", func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }},
		{"damaged", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("\x00\x00\x00\x01x"))
		}},
		{"not there", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("\xff\xff\xff\xff"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDesk(t)
			want := smallFiles(d, 10)
			w := wireExport(d)
			w.refuse = func(rw http.ResponseWriter, kind string) bool {
				if kind == "read" {
					tc.answer(rw)
				}
				return kind == "read"
			}
			dir := filepath.Join(t.TempDir(), "copy")
			d.ok("export", "--drive", "team", dir)
			checkExportTree(t, dir, want)

			w.refuse = func(rw http.ResponseWriter, kind string) bool {
				if kind == "read" {
					tc.answer(rw)
				} else if kind == "manifest" {
					rw.Header().Set("Content-Type", "application/json")
					rw.WriteHeader(http.StatusNotFound)
					_, _ = rw.Write([]byte(`{"error":{"code":"not_found","message":"No such version."}}`))
				}
				return kind == "read" || kind == "manifest"
			}
			got := d.exits(ExitFailed, "", "export", "--json", "--drive", "team", filepath.Join(t.TempDir(), "copy"))
			var s exportSummary
			if json.Unmarshal([]byte(got.out), &s) != nil || s.Files != 1 || len(s.Failed) != 15 || s.Failed[0].Error != "No such version." {
				t.Errorf("%+v", got)
			}
		})
	}
}
