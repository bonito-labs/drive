package cli

import (
	"io"
	"strings"
	"testing"
)

func TestTerminalCatSuggestsGet(t *testing.T) {
	r := newRig(t)
	t.Chdir(t.TempDir())
	const name = "team photo.bin"
	const data = "\xff\x00"
	e := r.write(name, data)
	r.expect(0, data, "", "cat", name)

	old := isOutTerminal
	t.Cleanup(func() { isOutTerminal = old })
	isOutTerminal = func(io.Writer) bool { return true }
	status, out, note := r.cli("", "cat", name)
	if status != ExitFailed || out != "" || !strings.Contains(note, name+" is not text") ||
		!strings.Contains(note, "bonito get") || strings.Count(note, name) != 1 || strings.Contains(note, ">") {
		t.Errorf("cat: status %d, stdout %q, stderr %q", status, out, note)
	}
	r.expect(0, data, "", "cat", "--raw", name)
	r.expect(0, `{"path":"team photo.bin","id":"`+e.ID+`","rev":1,"size":2,"content_base64":"/wA="}`+"\n", "", "cat", "--json", name)

	r.expect(0, "saved photo.bin rev 1\n", "", "get", name, "saved photo.bin")
	r.write(name, "newer")
	r.expect(ExitConflict, "", "already there", "get", name, "saved photo.bin")
	getFiles(t, map[string]string{"saved photo.bin": data})
}
