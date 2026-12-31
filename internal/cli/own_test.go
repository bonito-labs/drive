package cli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/config"
)

// The folder with the sign-ins and the key to the storage never goes into a
// drive, whatever it is called.
func TestOwnFoldersStayHere(t *testing.T) {
	a := newComputer(t)
	apart := filepath.Join(a["HOME"], "work", "drives") // --data, below what is sent
	a.up(t, "--data", apart)
	secret := a.saved(t).Token
	work := filepath.Join(a["HOME"], "work")
	other := filepath.Join(work, "older")
	getenv := func(k string) string { return map[string]string{"BONITO_HOME": other}[k] }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(work, "app"), 0o700))
	for name, text := range map[string]string{"note.txt": "hello\n", "app/config.json": `{"servers":[{"name":"web"}]}`} {
		must(os.WriteFile(filepath.Join(work, filepath.FromSlash(name)), []byte(text), 0o600))
	}
	must(config.Update(getenv, func(c *config.Config) error {
		c.Set(config.Server{Name: "x", URL: "http://127.0.0.1:1", Token: "bon_hidden"})
		return nil
	}))
	set := cloud.Settings{Address: project, Key: "sb_secret_hidden"}
	must(cloud.Save(a["BONITO_HOME"], apart, set))
	must(cloud.Save(filepath.Join(work, "keys only"), apart, set))
	t.Cleanup(func() { a.run("down", "--data", apart) })

	// HOME holds BONITO_HOME, and work the folders of others.
	r := a.ok(t, "import", a["HOME"], "Drive:all")
	if !strings.Contains(r.out, "Left out: "+ownFolder+" (4)") {
		t.Errorf("import does not say what it left out: %+v", r)
	}
	r = a.ok(t, "put", "-r", a["HOME"], "Drive:put")
	if !strings.Contains(r.errOut, "Left out: "+ownFolder+" (4)") {
		t.Errorf("put does not say what it left out: %+v", r)
	}
	want := []string{"all/work/app/config.json", "all/work/note.txt", "put/work/app/config.json", "put/work/note.txt"}
	there := func() {
		t.Helper()
		got := strings.Fields(a.ok(t, "find", "**").out)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("on the drive: %q", got)
		}
	}
	there()

	inside := [][]string{
		{"import", a["BONITO_HOME"], "Drive:x"}, {"import", filepath.Join(a["BONITO_HOME"], "cloud"), "Drive:x"},
		{"import", filepath.Join(apart, "blocks"), "Drive:x"},
		{"put", "-r", apart, "Drive:x"}, {"put", filepath.Join(a["BONITO_HOME"], "config.json"), "Drive:x"},
		{"put", filepath.Join(other, "config.json"), "Drive:x"},
	}
	link := filepath.Join(a["HOME"], "link")
	if err := os.Symlink(a["BONITO_HOME"], link); err == nil { // Windows may not allow it
		inside = append(inside, []string{"import", link, "Drive:x"}, []string{"put", "-r", link, "Drive:x"}, []string{"put", filepath.Join(link, "config.json"), "Drive:x"})
	}
	must(os.MkdirAll(filepath.Join(apart, "blocks"), 0o700))
	for _, args := range inside {
		if r := a.run(args...); r.status == 0 || !strings.Contains(r.errOut, "Nothing was uploaded") || strings.Contains(r.out+r.errOut, secret) {
			t.Errorf("%q: %+v", args, r)
		}
	}
	there()
}

// The home may lead to a data folder on another disk.
func TestOwnFoldersThroughLinks(t *testing.T) {
	home, disk := t.TempDir(), t.TempDir()
	data := filepath.Join(disk, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(data, filepath.Join(home, "server")); err != nil {
		t.Skip(err)
	}
	own := findOwn(Env{Getenv: func(k string) string { return map[string]string{"BONITO_HOME": home}[k] }})
	info, err := os.Lstat(data)
	if err != nil || !own.has(data, info) {
		t.Fatal("the data folder is not known", err)
	}
	if info, err = os.Lstat(disk); err != nil || own.has(disk, info) {
		t.Fatal("an ordinary folder is taken for one", err)
	}
}

func TestChildrenGetNoKeys(t *testing.T) {
	keys := []string{cloudKeyVar, "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}
	for _, name := range append(keys, "BONITO_OTHER") {
		t.Setenv(name, "x")
	}
	has := func(env []string, name string) bool { return slices.Contains(env, name+"=x") }
	for i, name := range keys {
		if has(childEnv(false), name) {
			t.Errorf("%s reaches every program", name)
		}
		if has(childEnv(true), name) != (i > 0) {
			t.Errorf("%s for a server with a bucket", name)
		}
	}
	if !has(childEnv(false), "BONITO_OTHER") {
		t.Error("the rest is gone")
	}
}

// Only the server of this computer can say something here, and only if it shares.
func TestMountAsksOnlySharedServers(t *testing.T) {
	asked := 0
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"user":{},"server":{"protocol":1,"shared":true,"notice":"Trouble."}}`))
	}))
	defer web.Close()
	home := t.TempDir()
	dir := filepath.Join(home, "server")
	var out strings.Builder
	env := Env{Stdout: &out, Getenv: func(k string) string { return map[string]string{"BONITO_HOME": home}[k] }}
	err := config.Update(env.Getenv, func(c *config.Config) error {
		c.Set(config.Server{Name: "local", URL: web.URL, Token: "t"})
		return nil
	})
	if err := errors.Join(err, os.MkdirAll(dir, 0o700), writeRun(dir, runInfo{URL: web.URL})); err != nil {
		t.Fatal(err)
	}
	tellNotice(context.Background(), env, "local")
	if asked != 0 {
		t.Fatal("an ordinary server was asked")
	}
	if err := (cloud.Place{ID: "x", Address: project}).Save(dir); err != nil {
		t.Fatal(err)
	}
	tellNotice(context.Background(), env, "local")
	if asked != 1 || out.String() != "Note: Trouble.\n" {
		t.Fatal(asked, out.String())
	}
}

// A home that is also the person's own does not make all of their files Bonito's.
func TestHomeThatHoldsEverything(t *testing.T) {
	a := newComputer(t)
	a["BONITO_HOME"] = a["HOME"]
	t.Setenv("BONITO_HOME", a["HOME"])
	a.up(t)
	notes := filepath.Join(a["HOME"], "notes")
	if err := errors.Join(os.Mkdir(notes, 0o700), os.WriteFile(filepath.Join(notes, "a.txt"), []byte("a\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	a.ok(t, "import", notes, "Drive:notes")
	a.ok(t, "put", filepath.Join(notes, "a.txt"), "Drive:one.txt")
	a.ok(t, "import", a["HOME"], "Drive:all")
	got := strings.Fields(a.ok(t, "find", "**").out)
	got = slices.DeleteFunc(got, func(p string) bool { return strings.HasPrefix(p, "all/start.") }) // whether to start at login
	if !slices.Equal(got, []string{"all/notes/a.txt", "notes/a.txt", "one.txt"}) {
		t.Fatalf("on the drive: %q", got)
	}
	for _, name := range []string{"config.json", "server"} {
		if r := a.run("put", "-r", filepath.Join(a["HOME"], name), "Drive:x"); r.status == 0 || !strings.Contains(r.errOut, "Nothing was uploaded") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestOrdinaryFoldersAreNotOurs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		name = filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
		return filepath.Dir(name)
	}
	has := func(folder string) bool {
		t.Helper()
		info, err := os.Lstat(folder)
		if err != nil {
			t.Fatal(err)
		}
		return ownFolders{}.has(folder, info)
	}
	for _, folder := range []string{
		write("another program/config.json", `{"servers":[{"url":"https://example.com","token":"abc"}]}`),
		write("name only/bonito.db", "notes about a fish\n"),
	} {
		if has(folder) {
			t.Errorf("%s is taken for Bonito's", folder)
		}
	}
	if folder := write("older home/config.json", `{"servers":[{"name":"x","url":"http://127.0.0.1:1","token":"bon_x"}]}`); !has(folder) {
		t.Error("another home is not known")
	}
}

// The file with the sign-ins stays here under a second name too.
func TestHardLinkToSignIns(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	work := filepath.Join(a["HOME"], "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(a["BONITO_HOME"], "config.json"), filepath.Join(work, "x.json")); err != nil {
		t.Skip(err)
	}
	a.ok(t, "import", work, "Drive:")
	if r := a.run("find", "**"); r.out != "" {
		t.Fatal(r.out)
	}
	if r := a.run("put", filepath.Join(work, "x.json"), "Drive:x"); r.status == 0 {
		t.Fatalf("%+v", r)
	}
}

func TestImportGitLeavesOutOurFolders(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	repo := filepath.Join(a["HOME"], "repo")
	commit := func(files map[string]string) {
		t.Helper()
		for name, text := range files {
			name = filepath.Join(repo, filepath.FromSlash(name))
			if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		gitRun(t, repo, "add", "-A")
		gitRun(t, repo, "commit", "-qm", "x")
	}
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-q", "-b", "main")
	commit(map[string]string{"dots/bonito/agents/claude.json": `{"token":"bon_a"}`, "a.txt": "a\n", "app/config.json": `{"servers":[{"url":"x","token":"y"}]}`})
	commit(map[string]string{"dots/bonito/config.json": `{"servers":[{"name":"x","url":"http://127.0.0.1:1","token":"bon_x"}]}`})
	commit(map[string]string{"old/cloud/0123456789abcdef.json": `{"address":"x","key":"sb_secret_x"}`, "old/name": "x"})
	r := a.ok(t, "import", "--git", repo, "Drive:repo")
	if got := strings.Fields(a.ok(t, "find", "**").out); !slices.Equal(got, []string{"repo/a.txt", "repo/app/config.json"}) || !strings.Contains(r.out, ownFolder) {
		t.Fatalf("on the drive: %q, said %s", got, r.out)
	}
	commit(map[string]string{"config.json": `{"servers":[{"name":"x","url":"http://127.0.0.1:1","token":"bon_x"}]}`})
	if r := a.run("import", "--git", repo, "Drive:again"); r.status == 0 || !strings.Contains(r.errOut, "Bonito's own folder") {
		t.Fatalf("%+v", r)
	}
}

func TestForegroundMountDropsKeys(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "x")
	t.Setenv(cloudKeyVar, "x")
	t.Setenv("BONITO_OTHER", "x")
	dropKeys()
	if os.Getenv("AWS_SECRET_ACCESS_KEY")+os.Getenv(cloudKeyVar) != "" || os.Getenv("BONITO_OTHER") != "x" {
		t.Fatal(os.Environ())
	}
}
