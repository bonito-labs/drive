package store

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestUploadLimitIsPerPerson(t *testing.T) {
	now := time.Date(2030, 1, 1, 10, 30, 0, 0, time.UTC)
	s, err := Open(t.TempDir(), Options{Name: "test", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sam := api.Actor{User: "usr_boss", Name: "Boss", Label: "laptop"}
	open := func(who api.Actor, kind api.TokenKind, drive, name string) (api.Drive, string) {
		t.Helper()
		secret, _ := s.sign(t, who, kind)
		if err := s.write(bg, func(x *txn) error { return x.exec(`UPDATE users SET admin = 1`) }); err != nil {
			t.Fatal(err)
		}
		a, err := s.Account(secret, "")
		if err != nil {
			t.Fatal(err)
		}
		if drive == "" {
			info, err := a.CreateDrive(bg, name)
			if err != nil {
				t.Fatal(err)
			}
			drive = info.ID
		}
		d, err := a.Open(bg, drive)
		if err != nil {
			t.Fatal(err)
		}
		return d, drive
	}
	first, one := open(sam, api.DeviceToken, "", "one")
	agent, _ := open(sam, api.AgentToken, one, "")
	_, two := open(sam, api.DeviceToken, "", "two")
	second, _ := open(sam, api.DeviceToken, two, "")
	other, _ := open(api.Actor{User: "usr_boss2", Name: "Kim", Label: "desk"}, api.DeviceToken, "", "kims")

	data := func(fill byte, size int) []byte { return bytes.Repeat([]byte{fill}, size) }
	send := func(d api.Drive, b []byte) error { return d.PutBlock(bg, api.HashBlock(b), b) }
	write := func(d api.Drive, path string, b []byte) error {
		_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(b)), Inline: b}}}})
		return err
	}
	refused := func(err error) {
		t.Helper()
		if api.CodeOf(err) != api.CodeFull || !strings.Contains(err.Error(), "24 hours") {
			t.Fatal("not refused:", err)
		}
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	ok(write(first, "before", data(9, 5000))) // nothing is counted without a limit
	ok(s.SetUploadLimit(bg, 150_000))
	ok(send(first, data(1, 100_000)))
	ok(send(first, data(1, 100_000))) // the same again
	ok(send(second, data(1, 100_000)))
	ok(write(agent, "a", data(2, 40_000)))
	ok(write(second, "a", data(2, 40_000))) // stored already

	// Another token and another drive are the same person.
	refused(write(agent, "b", data(3, 20_000)))
	refused(write(second, "b", data(3, 20_000)))
	refused(send(second, data(4, 70_000)))
	refused(send(agent, data(5, 20_000)))
	_, err = first.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, Path: "c", Content: &api.Content{Size: 6000, Inline: data(6, 6000)}},
		{Kind: api.OpPut, Path: "d", Content: &api.Content{Size: 6000, Inline: data(7, 6000)}},
	}})
	refused(err)
	if !strings.Contains(err.Error(), "again in 25 hours") {
		t.Fatal(err)
	}
	ok(write(first, "c", data(6, 6000)))
	ok(write(other, "a", data(8, 60_000)))

	now = now.Add(23 * time.Hour)
	refused(write(first, "b", data(3, 20_000)))
	now = now.Add(2 * time.Hour)
	ok(write(first, "b", data(3, 20_000)))
	refused(send(first, data(4, 200_000)))
	ok(s.SetUploadLimit(bg, 0))
	ok(send(first, data(4, 200_000)))
}
