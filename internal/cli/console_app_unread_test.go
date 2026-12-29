package cli

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

func appMountRecord(t *testing.T, c computer, id, as string) mountRecord {
	t.Helper()
	r := mountRecord{state: filepath.Join(c["BONITO_HOME"], mountsFolder, id), Server: "studio", Drive: "Notes", DriveID: id, Folder: filepath.Join(c["HOME"], id), As: as}
	if err := os.MkdirAll(filepath.Join(r.state, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	return r
}

func nextAppMounts(t *testing.T, s *appSession, unread bool) []appMount {
	t.Helper()
	status := s.until("mount status", func(r appReply) bool { return r.Status != nil }).Status
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Unread bool `json:"mounts_unread"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Unread != unread {
		t.Fatalf("mounts_unread = %v, want %v", wire.Unread, unread)
	}
	return status.Mounts
}

func TestAppBusyJournalRecovers(t *testing.T) {
	c := newComputer(t)
	r := appMountRecord(t, c, "notes", "")
	drive := apitest.NewMem("Notes").Open(apitest.Grant{Owner: true})
	fs, err := vfs.Open(t.Context(), vfs.Options{Drive: drive, Dir: filepath.Join(r.state, "files")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if fs != nil {
			fs.Close()
		}
	}()
	s := startApp(t, c)
	if got := nextAppMounts(t, s, true); len(got) != 1 || !got[0].Stopped {
		t.Fatalf("busy: %+v", got)
	}
	err = fs.Close()
	fs = nil
	if err != nil {
		t.Fatal(err)
	}
	if got := nextAppMounts(t, s, false); len(got) != 1 || got[0].Stopped || got[0].Unsent != 0 {
		t.Fatalf("after the lock was released: %+v", got)
	}
}

func TestAppUnreadJournal(t *testing.T) {
	c := newComputer(t)
	r := appMountRecord(t, c, "notes", "")
	state := mountState{Folder: r.Folder, Status: vfs.Status{Unsent: 2}}
	live := httptest.NewServer(control("test", func() mountState { return state }, nil))
	defer live.Close()
	r.Address, r.Key = strings.TrimPrefix(live.URL, "http://"), "test"
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	s := startApp(t, c)
	if got := nextAppMounts(t, s, false); len(got) != 1 || !got[0].On || got[0].Unsent != 2 {
		t.Fatalf("live: %+v", got)
	}
	journal := filepath.Join(r.state, "files", "journal.db")
	if err := os.Mkdir(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	r.Address, r.Key = "", ""
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	if got := nextAppMounts(t, s, true); len(got) != 1 || got[0].On || got[0].Stopped || got[0].Unsent != 2 {
		t.Fatalf("unreadable: %+v", got)
	}
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if got := nextAppMounts(t, s, false); len(got) != 1 || got[0].Unsent != 0 {
		t.Fatalf("after repair: %+v", got)
	}
}

func TestAppUnreadMountRecords(t *testing.T) {
	c := newComputer(t)
	appMountRecord(t, c, "notes", "")
	agent := appMountRecord(t, c, "agent", "writer")
	if err := os.WriteFile(filepath.Join(agent.state, "files", "journal.db"), []byte("invalid database"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := appMountRecord(t, c, "other", "")
	if err := os.WriteFile(filepath.Join(r.state, mountFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := startApp(t, c)
	if got := nextAppMounts(t, s, true); len(got) != 1 || got[0].DriveID != "notes" {
		t.Fatalf("healthy mount: %+v", got)
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	s.send(appRequest{Refresh: true})
	if got := nextAppMounts(t, s, false); len(got) != 2 {
		t.Fatalf("after repair: %+v", got)
	}
}

func TestAppUnreadMountDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	c := newComputer(t)
	if err := os.MkdirAll(c["BONITO_HOME"], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c["BONITO_HOME"], mountsFolder), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	nextAppMounts(t, startApp(t, c), true)
}

func TestAppUnreadPartialRecords(t *testing.T) {
	for name, raw := range map[string]string{
		"null": "null", "empty": "{}", "wrong type": `{"drive_id":1}`,
		"missing folder": `{"server":"studio","drive":"Notes","drive_id":"d"}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newComputer(t)
			r := appMountRecord(t, c, "notes", "")
			if err := os.WriteFile(filepath.Join(r.state, mountFile), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := nextAppMounts(t, startApp(t, c), true); len(got) != 0 {
				t.Fatalf("partial record shown: %+v", got)
			}
		})
	}
}
