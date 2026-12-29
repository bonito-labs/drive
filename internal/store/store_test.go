package store

import (
	"io"
	"log/slog"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func open(t testing.TB, dir string) *Store {
	t.Helper()
	s, err := Open(dir, Options{Name: "test", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fresh(t testing.TB) *Store {
	s := open(t, t.TempDir())
	t.Cleanup(func() { s.Close() })
	return s
}

// sign makes a person when needed and a token for them, whatever ids a test wants.
func (s *Store) sign(t testing.TB, a api.Actor, kind api.TokenKind) (secret, id string) {
	t.Helper()
	info := api.TokenInfo{ID: newID("tok"), Label: a.Label, Kind: kind, Created: s.now()}
	err := s.write(bg, func(x *txn) error {
		if err := x.exec(`INSERT INTO users (id, name, admin, created) VALUES (?, ?, ?, 1) ON CONFLICT DO NOTHING`, a.User, a.Name, a.User == "usr_boss"); err != nil {
			return err
		}
		var err error
		secret, err = x.addToken(a.User, info, false, nil, "")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return secret, info.ID
}

// suite opens one drive as whoever the conformance tests ask for.
func suite(s *Store) apitest.Open {
	return onDrive(s, func(boss *Account, drive string) string { return drive })
}

// onDrive opens what pick makes of a new drive.
func onDrive(s *Store, pick func(boss *Account, drive string) string) apitest.Open {
	owner, _ := s.sign(nopTB{}, api.Actor{User: "usr_boss", Name: "Boss", Label: "setup"}, api.DeviceToken)
	boss, err := s.Account(owner, "")
	if err != nil {
		panic(err)
	}
	info, err := boss.CreateDrive(bg, "test")
	if err != nil {
		panic(err)
	}
	id := pick(boss, info.ID)
	return func(t *testing.T, g apitest.Grant) api.Drive {
		if isDraft(id) && g.Prefix != "" {
			t.Skip("access to one folder needs a draft of that folder")
		}
		kind := g.Actor.Kind
		if kind == "" {
			kind = api.DeviceToken
		}
		secret, token := s.sign(t, g.Actor, kind)
		if err := s.write(bg, func(x *txn) error {
			var n int64
			if _, err := x.get(`SELECT n FROM drives WHERE id = ?`, []any{id}, &n); err != nil {
				return err
			}
			role := api.Editor
			if g.Owner {
				role = api.Owner
			}
			if err := x.exec(`INSERT INTO members (drive, user, role) SELECT n, ?, ? FROM drives WHERE id = ? ON CONFLICT DO NOTHING`, g.Actor.User, string(role), info.ID); err != nil {
				return err
			}
			if g.Prefix == "" && !g.ReadOnly {
				return nil
			}
			folder := ""
			if g.Prefix != "" {
				f, ok, err := x.tree(n, forever).find(g.Prefix)
				if err != nil || !ok {
					return api.Errorf(api.CodeNotFound, "no folder %s: %v", g.Prefix, err)
				}
				folder = f.ID
			}
			if err := x.exec(`UPDATE tokens SET scoped = 1 WHERE id = ?`, token); err != nil {
				return err
			}
			return x.exec(`INSERT INTO grants (token, drive, folder, path, write) VALUES (?, ?, ?, ?, ?)`, token, n, folder, g.Prefix, !g.ReadOnly)
		}); err != nil {
			t.Fatal(err)
		}
		a, err := s.Account(secret, g.Actor.Session)
		if err != nil {
			t.Fatal(err)
		}
		d, err := a.Open(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
}

type nopTB struct{ testing.TB }

func (nopTB) Helper() {}

func TestConformance(t *testing.T) {
	t.Parallel()
	apitest.Run(t, apitest.GrantByID, func(t *testing.T) apitest.Open { return suite(fresh(t)) })
}
