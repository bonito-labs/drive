package cli

import (
	"context"
	"errors"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
)

// dataStore is the data folder to a command that looks after it.
type dataStore interface {
	People(ctx context.Context) ([]api.User, error)
	Issue(ctx context.Context, user string, req api.TokenRequest) (api.NewToken, error)
	DriveUses(ctx context.Context) ([]store.DriveUse, error)
	SetQuota(ctx context.Context, drive string, bytes int64) error
	SetUploadLimit(ctx context.Context, bytes int64) error
	Undelete(ctx context.Context, drive string) error
	Purge(ctx context.Context, drive string) (store.Cleaned, bool, error)
	Backup(ctx context.Context, dir string, check bool) (store.BackupResult, error)
	Verify(ctx context.Context, contents bool) (store.Checked, error)
	Close() error
}

// attach opens the data beside its server. Data that several computers share is
// left to the server: a change that is not in the log would never reach the
// others, and this copy would no longer be the same as theirs.
func attach(ctx context.Context, dir string) (dataStore, error) {
	if p, err := cloud.Of(dir); err != nil {
		return nil, err
	} else if p == nil {
		s, err := store.Attach(dir, store.Options{})
		if err != nil {
			return nil, err
		}
		return s, nil
	}
	run, ok := running(ctx, dir)
	if !ok {
		return nil, errors.New("The server is not running. Start it with bonito up, then try again.")
	}
	return throughServer{dir, run.URL}, nil
}

type throughServer struct{ dir, url string }

func (t throughServer) ask(ctx context.Context, a server.Admin, out any) error {
	if out == nil {
		out = new(struct{})
	}
	return server.Local(ctx, t.dir, t.url, "admin", a, out, nil)
}

func (t throughServer) People(ctx context.Context) (out []api.User, err error) {
	err = t.ask(ctx, server.Admin{Do: "people"}, &out)
	return out, err
}

func (t throughServer) Issue(ctx context.Context, user string, req api.TokenRequest) (out api.NewToken, err error) {
	err = t.ask(ctx, server.Admin{Do: "issue", User: user, Token: req}, &out)
	return out, err
}

func (t throughServer) DriveUses(ctx context.Context) (out []store.DriveUse, err error) {
	err = t.ask(ctx, server.Admin{Do: "drives"}, &out)
	return out, err
}

func (t throughServer) SetQuota(ctx context.Context, drive string, bytes int64) error {
	return t.ask(ctx, server.Admin{Do: "quota", Drive: drive, Bytes: bytes}, nil)
}

func (t throughServer) SetUploadLimit(ctx context.Context, bytes int64) error {
	return t.ask(ctx, server.Admin{Do: "upload-limit", Bytes: bytes}, nil)
}

func (t throughServer) Undelete(ctx context.Context, drive string) error {
	return t.ask(ctx, server.Admin{Do: "undelete", Drive: drive}, nil)
}

func (t throughServer) Purge(ctx context.Context, drive string) (out store.Cleaned, later bool, err error) {
	err = t.ask(ctx, server.Admin{Do: "purge", Drive: drive}, &out)
	return out, false, err
}

func (t throughServer) Backup(ctx context.Context, dir string, check bool) (out store.BackupResult, err error) {
	err = t.ask(ctx, server.Admin{Do: "backup", Folder: dir, Check: check}, &out)
	return out, err
}

func (t throughServer) Verify(ctx context.Context, contents bool) (out store.Checked, err error) {
	err = t.ask(ctx, server.Admin{Do: "verify", Check: contents}, &out)
	return out, err
}

func (throughServer) Close() error { return nil }
