package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

const oldWarning = "abcde234567a"

func interruptedRecord(t *testing.T, c computer, id string) mountRecord {
	t.Helper()
	r := appMountRecord(t, c, id, "")
	if err := os.WriteFile(filepath.Join(r.state, "files", "check-save-"+oldWarning), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestInterruptedStatus(t *testing.T) {
	c := newComputer(t)
	r := interruptedRecord(t, c, "drive")
	check := func(on bool) {
		t.Helper()
		out := c.ok(t, "status").out
		if !strings.Contains(out, "Check your last save") || !strings.Contains(out, "bonito status --reviewed "+oldWarning) || strings.Contains(out, "is saved on the server") {
			t.Fatalf("text: %s", out)
		}
		raw := c.ok(t, "status", "--json").out
		var wire struct {
			Mounts []struct {
				Interrupted []string `json:"interrupted"`
				Mounted     bool     `json:"mounted"`
				Unsent      []string `json:"unsent"`
			}
		}
		if err := json.Unmarshal([]byte(raw), &wire); err != nil || len(wire.Mounts) != 1 || !slices.Equal(wire.Mounts[0].Interrupted, []string{oldWarning}) ||
			wire.Mounts[0].Mounted != on || len(wire.Mounts[0].Unsent) != 0 || strings.Contains(raw, "private-instance") {
			t.Fatalf("json: %s, %v", raw, err)
		}
		now, unread := mountsNow(t.Context(), c["BONITO_HOME"], nil, true)
		if len(now) != 1 || now[0].On != on || now[0].Unsent != 0 || !unread {
			t.Fatalf("app: %+v unread=%t", now, unread)
		}
	}
	check(false)
	state := mountState{Folder: r.Folder, Drive: r.Drive, Status: vfs.Status{State: vfs.Connected}}
	live := httptest.NewServer(control("local", func() mountState { return state }, nil))
	defer live.Close()
	r.Address, r.Key, r.Instance = strings.TrimPrefix(live.URL, "http://"), "local", "private-instance"
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	check(true)
	var text bytes.Buffer
	if err := r.printMounted(Env{Stdout: &text}, state, true, false); err != nil || !strings.Contains(text.String(), "Check your last save") {
		t.Fatalf("mount: %s %v", text.String(), err)
	}
	if out := c.ok(t, "status", "--reviewed", oldWarning).out; !strings.Contains(out, "--undo-review "+oldWarning) {
		t.Fatal(out)
	}
	if out := c.ok(t, "status").out; !strings.Contains(out, "Connected. Everything is saved on the server.") || strings.Contains(out, oldWarning) {
		t.Fatal(out)
	}
	if raw := c.ok(t, "status", "--json").out; strings.Contains(raw, "interrupted") {
		t.Fatal(raw)
	}
	if _, unread := mountsNow(t.Context(), c["BONITO_HOME"], nil, false); unread {
		t.Fatal("app did not clear")
	}
	if c.run("status", "--reviewed", oldWarning).status == 0 {
		t.Fatal("reused an old ID")
	}
	c.ok(t, "status", "--undo-review", oldWarning)
	check(true)
	r.Address, r.Key, r.Instance = "", "", ""
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	check(false)
	c.ok(t, "status", "--reviewed", oldWarning)
	if got := c.status(t).Mounts; len(got) != 0 {
		t.Fatalf("closed after review: %+v", got)
	}
}

func TestInterruptedStatusPreservesJournal(t *testing.T) {
	c := newComputer(t)
	r := interruptedRecord(t, c, "drive")
	journal := filepath.Join(r.state, "files", "journal.db")
	db, err := sql.Open("sqlite", journal)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE nodes (ino INTEGER PRIMARY KEY, node BLOB NOT NULL);
		CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO nodes VALUES
			(1,'{"i":1,"id":"root","d":true}'),
			(2,'{"i":2,"p":1,"n":"offline","x":true}'),
			(3,'{"i":3,"p":1,"n":"blocked","x":true,"ho":"refused"}'),
			(4,'{"i":4,"p":1,"n":"partial","x":true,"to":[[0,10]]}');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	// Removing a dead mount must not acknowledge it or promise no loss.
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	r.Address = strings.TrimPrefix(dead.URL, "http://")
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	notice := c.ok(t, "unmount", r.Folder).out
	if strings.Contains(notice, "Nothing is lost") || !strings.Contains(notice, "Check your last save") ||
		!strings.Contains(notice, "Not sent yet: 2 changes") || !strings.Contains(notice, "Not saved: 1 change") {
		t.Errorf("dead unmount: %s", notice)
	}
	for _, reviewed := range []bool{false, true} {
		if reviewed {
			c.ok(t, "status", "--reviewed", oldWarning)
		}
		closed := c.status(t).Mounts
		if len(closed) != 1 || !slices.Equal(closed[0].Unsent, []string{"blocked", "offline", "partial"}) ||
			len(closed[0].LastKnown) != 2 || closed[0].LastKnown[0].Reason != "refused" || closed[0].LastKnown[1].Reason != "incomplete" ||
			(len(closed[0].Interrupted) == 0) != reviewed {
			t.Fatalf("closed: %+v", closed)
		}
		out := c.ok(t, "status").out
		if !strings.Contains(out, "blocked: A person refused") || !strings.Contains(out, "Not sent yet: 1 change (offline)") || strings.Contains(out, "Check your last save") == reviewed {
			t.Fatal(out)
		}
	}
	after, err := os.ReadFile(journal)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("journal changed: %v", err)
	}
}

func TestInterruptedReviewScope(t *testing.T) {
	c := newComputer(t)
	r := interruptedRecord(t, c, "one")
	for _, args := range [][]string{
		{"--reviewed", "../mount.json"}, {"--reviewed", "zzzzzzzzzzzz"}, {"--reviewed", oldWarning, "--json"},
		{"--reviewed", oldWarning, "--undo-review", oldWarning}, {"--reviewed", oldWarning, "--reviewed", oldWarning}, {"--reviewed="},
	} {
		if out := c.run(append([]string{"status"}, args...)...); out.status == 0 {
			t.Fatalf("accepted %q: %s", args, out.out)
		}
	}
	if err := (agentAccess{Server: config.Server{Token: "synthetic"}}).save(c.config(t), "codex"); err != nil {
		t.Fatal(err)
	}
	c["CODEX_THREAD_ID"] = "test"
	if out := c.run("status", "--reviewed", oldWarning); out.status != ExitDenied {
		t.Fatalf("agent: %+v", out)
	}
	delete(c, "CODEX_THREAD_ID")
	other := interruptedRecord(t, c, "two")
	if out := c.run("status", "--reviewed", oldWarning); out.status == 0 || !strings.Contains(out.errOut, "More than one") {
		t.Fatalf("ambiguous: %+v", out)
	}
	for _, rec := range []mountRecord{r, other} {
		if _, err := os.Stat(filepath.Join(rec.state, "files", "check-save-"+oldWarning)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInterruptedRecordSetup(t *testing.T) {
	c := newComputer(t)
	r := mountRecord{DriveID: "one", Drive: "team", Server: "local", Folder: "/fixture", PID: 123, Session: "old", Instance: "old", Key: "old", Address: "old", state: filepath.Join(c["BONITO_HOME"], mountsFolder, "one")}
	if err := os.MkdirAll(r.state, 0o700); err != nil {
		t.Fatal(err)
	}
	undo, err := r.beforeAttach()
	if err != nil || undo == nil {
		t.Fatalf("prepare: %v", err)
	}
	if got, err := readMount(r.state); err != nil || got.DriveID != "one" || got.PID != 0 || got.Key != "" || got.Address != "" || got.Session != "" || got.Instance != "" {
		t.Fatalf("provisional record: %+v %v", got, err)
	}
	fs, err := vfs.Open(t.Context(), vfs.Options{Drive: apitest.NewMem("team").Open(apitest.Grant{Owner: true}), Dir: filepath.Join(r.state, "files")})
	if err != nil {
		t.Fatal(err)
	}
	busy := c.ok(t, "status").out
	if err := fs.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(busy, "Check again in a moment") || strings.Contains(busy, "--force") || strings.Contains(busy, "Check your last save") {
		t.Fatal(busy)
	}
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	if _, err := readMount(r.state); !os.IsNotExist(err) {
		t.Fatalf("after undo: %v", err)
	}
	file := filepath.Join(r.state, mountFile)
	legacy := []byte(`{"drive_id":"one","drive":"old","folder":"/old","future_field":true}`)
	if err := os.WriteFile(file, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	if undo, err := r.beforeAttach(); err != nil || undo != nil {
		t.Fatalf("old record: %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, legacy) {
		t.Fatalf("old record changed: %s %v", got, err)
	}
}

func TestInterruptedStatusErrors(t *testing.T) {
	c := newComputer(t)
	r := interruptedRecord(t, c, "drive")
	files := filepath.Join(r.state, "files")
	// One bad marker must not hide another warning or a journal error.
	bad := filepath.Join(files, "check-save-aaaaaaaaaaaa")
	if err := os.WriteFile(bad, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(files, "journal.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, journalErr := vfs.InspectWaiting(files)
	if journalErr == nil {
		t.Fatal("expected a journal read error")
	}
	out := c.ok(t, "status").out
	if !strings.Contains(out, cannotCheckSave) || !strings.Contains(out, oldWarning) || !strings.Contains(out, clean(journalErr.Error())) {
		t.Fatal(out)
	}
	if c.run("status", "--reviewed", "aaaaaaaaaaaa").status == 0 {
		t.Fatal("accepted damaged marker")
	}
	if got, err := os.ReadFile(bad); err != nil || string(got) != "damaged" {
		t.Fatalf("changed damaged marker: %q %v", got, err)
	}
	// A previous review cannot be overwritten by another with the same name.
	if err := os.WriteFile(filepath.Join(files, "reviewed-save-"+oldWarning), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c.run("status", "--reviewed", oldWarning).status == 0 {
		t.Fatal("overwrote existing review")
	}
	if got := c.status(t).Mounts; len(got) != 1 || !slices.Equal(got[0].Interrupted, []string{oldWarning}) {
		t.Fatalf("lost warning: %+v", got)
	}
}

func TestInterruptedReviewNeedsCompleteLocalState(t *testing.T) {
	for _, kind := range []string{"token", "unreadable record", "linked files", "linked mount", "linked mounts"} {
		t.Run(kind, func(t *testing.T) {
			c := newComputer(t)
			r := interruptedRecord(t, c, "drive")
			files := filepath.Join(r.state, "files")
			switch kind {
			case "token":
				c["CODEX_THREAD_ID"], c["BONITO_TOKEN"], c["BONITO_URL"] = "test", "synthetic", "http://127.0.0.1:1"
			case "unreadable record":
				other := interruptedRecord(t, c, "other")
				if err := os.WriteFile(filepath.Join(other.state, mountFile), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				dir := map[string]string{"linked files": files, "linked mount": r.state, "linked mounts": filepath.Dir(r.state)}[kind]
				moved := filepath.Join(t.TempDir(), "moved")
				if err := os.Rename(dir, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, dir); err != nil {
					t.Fatal(err)
				}
			}
			if got := c.run("status", "--reviewed", oldWarning); got.status == 0 || kind == "token" && got.status != ExitDenied {
				t.Errorf("review: %+v", got)
			}
			if _, err := os.Lstat(filepath.Join(files, "check-save-"+oldWarning)); err != nil {
				t.Fatal("lost warning", err)
			}
		})
	}
}
