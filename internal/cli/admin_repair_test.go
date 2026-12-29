package cli

import (
	"bytes"
	"database/sql"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// The default store can be perfectly healthy while the restored copy is missing data.
func TestDamagedRestoreVerifyTarget(t *testing.T) {
	ctx := t.Context()
	c := computer{"BONITO_HOME": t.TempDir()}
	s, err := store.Open(filepath.Join(c["BONITO_HOME"], "server"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	owner, err := s.Setup(ctx, "Ann", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.Account(owner.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := account.CreateDrive(ctx, "Lab")
	if err != nil {
		t.Fatal(err)
	}
	d, err := account.Open(ctx, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, Path: "one.txt", Content: &api.Content{Size: 1, Inline: []byte("x")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Backup(ctx, backup, true); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(backup, "bonito.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("DELETE FROM small")
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}

	to := filepath.Join(t.TempDir(), "partial restore")
	refused := c.run("admin", "restore", "--data", to, backup)
	if refused.status == 0 || !strings.Contains(refused.errOut, "1 block in this backup is missing or damaged") || !strings.Contains(refused.errOut, "--damaged") {
		t.Fatalf("missing damage warning: %+v", refused)
	}
	r := c.ok(t, "admin", "restore", "--damaged", "--data", to, backup)
	if !strings.Contains(r.out, "1 part of a file is lost.") || !strings.Contains(r.out, "admin verify --data "+quote(to)) {
		t.Fatalf("wrong verification guidance: %s", r.out)
	}
	c.ok(t, "admin", "verify")
	if got := c.run("admin", "verify", "--data", to); got.status != ExitFailed || !strings.Contains(got.errOut, "has no data") {
		t.Fatalf("did not detect the missing part: %+v", got)
	}
}

func TestSendingAFileAgainRepairsADamagedRestore(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	dir := t.TempDir()
	noise := rand.NewChaCha8([32]byte{1})
	files := map[string][]byte{}
	// One kept in the database, one outside it, and one with a part in each.
	for name, size := range map[string]int{"small": 100, "large": 200 << 10, "both": 4<<20 + 100, "old": 300} {
		data := make([]byte, size)
		noise.Read(data)
		files[name] = data
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		a.ok(t, "put", filepath.Join(dir, name), "Drive/"+name)
	}
	newer := filepath.Join(dir, "newer")
	if err := os.WriteFile(newer, []byte("newer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.ok(t, "put", "--replace", newer, "Drive/old")
	backup := filepath.Join(t.TempDir(), "backup")
	a.ok(t, "admin", "backup", backup)

	if err := os.RemoveAll(filepath.Join(backup, "blocks")); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(backup, "bonito.db"))
	if err != nil {
		t.Fatal(err)
	}
	// A wrong small block, and one that is gone.
	for _, text := range []string{
		`UPDATE small SET data = x'00' WHERE length(data) = 100 AND block IN (SELECT n FROM blocks WHERE size = 100)`,
		`DELETE FROM small WHERE length(data) = 300`,
		`PRAGMA wal_checkpoint(TRUNCATE)`,
	} {
		if _, err := db.Exec(text); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	b := newComputer(t)
	if r := b.run("admin", "restore", backup); r.status == 0 || !strings.Contains(r.errOut, "--damaged") {
		t.Fatalf("restored a damaged backup without a word: %+v", r)
	}
	b.ok(t, "admin", "restore", "--damaged", backup)
	b.run("up")
	b.ok(t, "admin", "sign-in")
	if r := b.run("cat", "Drive/small"); r.status == 0 {
		t.Fatalf("a lost file can be read: %+v", r)
	}
	// What is lost does not stop a backup of the rest.
	b.ok(t, "admin", "backup", filepath.Join(t.TempDir(), "again"))

	for _, name := range []string{"small", "large", "both"} {
		b.ok(t, "put", filepath.Join(dir, name), "Drive/"+name)
	}
	// Only an earlier version has this one, so it comes back under another name.
	b.ok(t, "put", filepath.Join(dir, "old"), "Drive/elsewhere")
	for _, name := range []string{"small", "large", "both"} {
		if got := b.ok(t, "cat", "Drive/"+name).out; !bytes.Equal([]byte(got), files[name]) {
			t.Errorf("%s came back different", name)
		}
	}
	if r := b.ok(t, "admin", "verify"); !strings.Contains(r.out, "All good.") {
		t.Fatalf("verify: %+v", r)
	}
}
