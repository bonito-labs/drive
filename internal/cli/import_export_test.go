package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportExportMarker(t *testing.T) {
	r := newRig(t)
	r.write("docs/"+exportMark, "mine")
	r.write("docs/deep/file", "text")
	out := t.TempDir()
	if n, _, errOut := r.cli("", "export", out, "x/docs"); n != 0 {
		t.Fatal(errOut)
	}
	mark, err := os.ReadFile(filepath.Join(out, exportMark))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "deep", exportMark), mark, 0o644); err != nil {
		t.Fatal(err)
	}

	r.write("copy/"+exportMark, "keep")
	before := r.seq()
	if n, s := r.imported("--dry-run", out, "x/copy"); n != 0 || s.Found != 3 || s.Send != 3 || s.LeftOut[exportMark] != 1 || len(s.Conflicts) != 0 || r.seq() != before {
		t.Errorf("preview: %d %+v", n, s)
	}
	for i := range 2 {
		n, s := r.imported("--replace", out, "x/copy")
		if n != 0 || s.Found != 3 || s.Sent != 3*(1-i) || s.Same != 3*i || s.LeftOut[exportMark] != 1 || r.seq() != before+1 {
			t.Errorf("import %d: %d %+v", i, n, s)
		}
	}
	if r.read("copy/"+exportMark) != "keep" || r.read("copy/"+exportMark+" (2)") != "mine" ||
		r.read("copy/deep/"+exportMark) != string(mark) || r.read("copy/deep/file") != "text" {
		t.Error("import lost or replaced user content")
	}
}

func TestImportExportLookalikes(t *testing.T) {
	r := newRig(t)
	const mark = `{"drive":"drv_abcdefghijklmnop","folder":"","epoch":"0123456789abcdef","seqs":[0],"done":true}`
	const pending = `{"drive":"dft_abcdefghijklmnop","folder":"a","epoch":"0123456789abcdef","seqs":[3,5,0],"done":false}`
	for _, data := range []string{mark, pending} {
		root := folder(t, map[string]string{exportMark: data})
		if n, s := r.imported(root); n != 0 || s.Found != 0 || s.LeftOut[exportMark] != 1 || r.seq() != 0 {
			t.Errorf("export record %q: %d %+v", data, n, s)
		}
	}
	for _, data := range []string{
		"notes", `{"seqs":[1]}`, mark + "\n", mark[:len(mark)-1] + `,"notes":"mine"}`,
		strings.Replace(mark, "[0]", "[]", 1), strings.Replace(mark, "[0]", "[1,2]", 1),
		strings.Replace(mark, "abcdefghijklmnop", "example", 1), strings.Replace(mark, "0123456789abcdef", "abc", 1),
		strings.Replace(pending, "[3,5,0]", "[3,3]", 1), strings.Replace(pending, `"a"`, `"../a"`, 1),
	} {
		root := folder(t, map[string]string{exportMark: data})
		if n, s := r.imported("--replace", root); n != 0 || s.Sent != 1 || r.read(exportMark) != data {
			t.Errorf("user file %q: %d %+v", data, n, s)
		}
	}
	root := folder(t, map[string]string{exportMark + "/file": "mine"})
	if n, s := r.imported(root, "x/in"); n != 0 || s.Sent != 1 || r.read("in/"+exportMark+"/file") != "mine" {
		t.Errorf("user folder: %d %+v", n, s)
	}
}

func TestExportResumeNotice(t *testing.T) {
	r := newRig(t)
	r.write("file", "before")
	out := t.TempDir()
	if n, _, errOut := r.cli("", "export", out); n != 0 {
		t.Fatal(errOut)
	}
	file := filepath.Join(out, exportMark)
	mark, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	r.write("file", "after")
	resume := func(args ...string) (int, string, string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(strings.Replace(string(mark), `"done":true`, `"done":false`, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		return r.cli("", append([]string{"export", out}, args...)...)
	}
	if n, _, stderr := resume("--json"); n != 0 || stderr != "" {
		t.Errorf("JSON: %d %q", n, stderr)
	}
	if n, _, stderr := resume("--at", "1"); n != 0 || stderr != "" {
		t.Errorf("explicit commit: %d %q", n, stderr)
	}
	n, stdout, stderr := resume()
	if n != 0 || !strings.HasSuffix(stdout, "at commit 1.\n") || !strings.Contains(stderr, "commit 2") || !strings.Contains(stderr, "again") {
		t.Fatalf("resume: %d %q %q", n, stdout, stderr)
	}
	n, stdout, stderr = r.cli("", "export", out)
	if n != 0 || !strings.HasSuffix(stdout, "at commit 2.\n") || stderr != "" {
		t.Errorf("refresh: %d %q %q", n, stdout, stderr)
	}
}
