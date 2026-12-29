package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// localFiles makes files with invented content in a new working folder.
func localFiles(t *testing.T, files ...string) {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, file := range files {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("EXAMPLE=invented\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPutRefusesWhatStaysHere(t *testing.T) {
	r := newRig(t)
	localFiles(t, ".env", ".ENV.local", "a.txt", "app/.env", "node_modules/m.js")
	for _, c := range []struct {
		name string
		args []string
	}{
		{".env", []string{".env"}},
		{".env", []string{".env", "docs/"}},
		{".env", []string{"app/.env"}},
		{".env", []string{"--replace", ".env"}},
		{".ENV.local", []string{".ENV.local"}},
		{".env", []string{".env", "settings.txt"}},
		{".env", []string{"a.txt", "docs/.env"}},
		{".env", []string{"-", "docs/.env"}},
		{".env", []string{"-r", ".env", "docs/"}},
		{"node_modules", []string{"node_modules"}},
		{"node_modules", []string{"-r", "node_modules"}},
	} {
		r.expect(1, "", "named "+c.name+" stay on your computer. Nothing was uploaded.", append([]string{"put"}, c.args...)...)
	}
	r.expect(0, "", "", "ls", "-r")
}

func TestPutRefusesTheWholeBatch(t *testing.T) {
	r := newRig(t)
	localFiles(t, ".env", "a.txt", "b.txt")
	for _, args := range [][]string{
		{"put", ".env", "a.txt", "b.txt", "docs/"},
		{"put", "a.txt", ".env", "b.txt", "docs/"},
		{"put", "a.txt", "b.txt", ".env", "docs/"},
		{"put", "-r", "a.txt", "b.txt", ".env", "docs/"},
	} {
		r.expect(1, "", ".env: Files and folders named .env stay on your computer. Nothing was uploaded. Leave it out to upload the rest.", args...)
	}
	r.expect(0, "", "", "ls", "-r")
	r.expect(0, "docs/a.txt rev 1\ndocs/b.txt rev 1\n", "", "put", "a.txt", "b.txt", "docs/")
}

func TestPutTakesWhatIsNotLocal(t *testing.T) {
	r := newRig(t)
	localFiles(t, ".env.example", "environment.txt", "target/report.txt")
	r.expect(0, ".env.example rev 1\n", "", "put", ".env.example")
	r.expect(0, "docs/.env.example rev 2\ndocs/environment.txt rev 2\n", "", "put", ".env.example", "environment.txt", "docs/")
	r.expect(0, "report.txt rev 3\n", "", "put", "target/report.txt")
	r.expect(0, "target/report.txt rev 4\n", "", "put", "target/report.txt", "target/")
	if got := r.read(".env.example"); got != "EXAMPLE=invented\n" {
		t.Errorf("on the drive: %q", got)
	}
}
