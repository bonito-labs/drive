package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWindowsZip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "release files")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := []struct {
		name, body string
		mode       os.FileMode
	}{
		{"LICENSE", "license\n", 0o644},
		{"NOTICE", "Café 日本語\r\n", 0o644},
		{"THIRD_PARTY_NOTICES", "third party\n", 0o644},
		{"WINDOWS.txt", "PowerShell\n", 0o644},
		{"bonito.exe", "MZ\x00\r\n\xff\r", 0o755},
	}
	var paths []string
	for _, f := range want {
		p := filepath.Join(dir, f.name)
		if err := os.WriteFile(p, []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	pack := func() []byte {
		t.Helper()
		out := filepath.Join(dir, "test release.zip")
		if err := run(out, time.Unix(0, 0).UTC(), paths); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	data := pack()
	slices.Reverse(paths)
	if !bytes.Equal(data, pack()) {
		t.Fatal("reversing the inputs changed the ZIP")
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(z.File) != len(want) {
		t.Fatalf("got %d entries, want %d", len(z.File), len(want))
	}
	floor := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, f := range z.File {
		w := want[i]
		if f.Name != w.name || f.Mode() != w.mode || !f.Modified.Equal(floor) {
			t.Errorf("entry %d: got %q %v %v, want %q %v %v", i, f.Name, f.Mode(), f.Modified, w.name, w.mode, floor)
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(body) != w.body {
			t.Errorf("%s: got %q, %v, want %q", f.Name, body, err, w.body)
		}
	}
}

func TestZipDuplicateNames(t *testing.T) {
	for _, name := range []string{"LICENSE", "license"} {
		var buf bytes.Buffer
		files := []file{{name: "LICENSE"}, {name: "NOTICE"}, {name: name}}
		err := writeZip(&buf, time.Unix(0, 0), files)
		if err == nil || !strings.Contains(err.Error(), "duplicate") || buf.Len() != 0 {
			t.Errorf("%q: got %v and %d bytes, want a duplicate error before writing", name, err, buf.Len())
		}
	}
}
