package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// The functions here are for whoever holds the data folder. They ask for no token.

// Empty reports whether nobody has an account here yet.
func (s *Store) Empty(ctx context.Context) (bool, error) {
	var one int
	found := false
	err := s.read(ctx, func(q *conn) error {
		var err error
		found, err = q.get(`SELECT 1 FROM users LIMIT 1`, nil, &one)
		return err
	})
	return !found, err
}

// Setup makes the first person, who may do everything, and a token for the
// computer they are at. It works once.
func (s *Store) Setup(ctx context.Context, name, device string) (api.NewToken, error) {
	return s.setup(ctx, name, device, false)
}

// SetupWithBrowser also lets the first owner claim one browser session. The
// permission can only be created in the transaction that creates the owner.
func (s *Store) SetupWithBrowser(ctx context.Context, name, device string) (api.NewToken, error) {
	return s.setup(ctx, name, device, true)
}

func (s *Store) setup(ctx context.Context, name, device string, browser bool) (api.NewToken, error) {
	var made api.NewToken
	err := s.write(ctx, func(t *txn) error {
		var one int
		if used, err := t.get(`SELECT 1 FROM users LIMIT 1`, nil, &one); err != nil {
			return err
		} else if used {
			return api.Errorf(api.CodeExists, "This server already has an owner. Sign in with bonito login.")
		}
		user, err := t.addUser(name, true, s.now())
		if err != nil {
			return err
		}
		if browser {
			if err := t.exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, browserSetupOwner, user.ID); err != nil {
				return err
			}
		}
		made, err = t.addDevice(user.ID, device, s.now())
		return err
	})
	return made, err
}

func (t *txn) addUser(name string, admin bool, now time.Time) (api.User, error) {
	name, err := cleanLabel("A person", name)
	if err != nil {
		return api.User{}, err
	}
	u := api.User{ID: newID("usr"), Name: name, Admin: admin}
	return u, t.exec(`INSERT INTO users (id, name, admin, created) VALUES (?, ?, ?, ?)`, u.ID, name, admin, now.UnixNano())
}

// freeName refuses a name that people here could take for somebody else.
func (t *txn) freeName(name string) error {
	return t.freeNameExcept(name, "")
}

func (t *txn) freeNameExcept(name, user string) error {
	name = strings.TrimSpace(name)
	fold := names.Fold(name)
	switch fold {
	case "you", "someone":
		return api.Errorf(api.CodeInvalid, "%s is not a name others can tell you by. Choose another.", name)
	}
	return t.each(`SELECT name FROM users WHERE id != ?`, []any{user}, func(rows *sql.Rows) (bool, error) {
		var other string
		if err := rows.Scan(&other); err != nil {
			return false, err
		}
		if names.Fold(other) == fold {
			return false, api.Errorf(api.CodeExists, "Someone here is already called %s. Choose another name.", other)
		}
		return true, nil
	})
}

func (t *txn) addDevice(user, label string, now time.Time) (api.NewToken, error) {
	label, err := cleanLabel("A device", label)
	if err != nil {
		return api.NewToken{}, err
	}
	info := api.TokenInfo{ID: newID("tok"), Label: label, Kind: api.DeviceToken, Created: now.UTC()}
	secret, err := t.addToken(user, info, false, nil, "")
	return api.NewToken{Info: info, Secret: secret}, err
}

// AddUser makes a person. An empty id picks one.
func (s *Store) AddUser(ctx context.Context, u api.User) (api.User, error) {
	err := s.write(ctx, func(t *txn) error {
		made, err := t.addUser(u.Name, u.Admin, s.now())
		if err != nil || u.ID == "" {
			u = made
			return err
		}
		return t.exec(`UPDATE users SET id = ? WHERE id = ?`, u.ID, made.ID)
	})
	return u, err
}

// Issue makes a token for a person, for someone who lost theirs.
func (s *Store) Issue(ctx context.Context, user string, req api.TokenRequest) (api.NewToken, error) {
	var made api.NewToken
	err := s.write(ctx, func(t *txn) error {
		c := caller{token: api.TokenInfo{Kind: api.DeviceToken}}
		if ok, err := t.get(`SELECT id, name, admin FROM users WHERE id = ?`, []any{user}, &c.user.ID, &c.user.Name, &c.user.Admin); err != nil {
			return err
		} else if !ok {
			return api.Errorf(api.CodeNotFound, "There is no such person on this server.")
		}
		var err error
		made, err = t.createToken(c, req, s.now().UTC())
		return err
	})
	return made, err
}

// Setting reads a value the server keeps with its data, or "".
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	if s.isLocal(key) {
		all, err := s.readLocal()
		return all[key], err
	}
	var value string
	err := s.read(ctx, func(q *conn) error {
		_, err := q.get(`SELECT value FROM meta WHERE key = ?`, []any{key}, &value)
		return err
	})
	return value, err
}

// SetSetting keeps a value.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	if s.isLocal(key) {
		return s.changeLocal(func(all map[string]string) { all[key] = value })
	}
	return s.write(ctx, func(t *txn) error {
		return t.exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT DO UPDATE SET value = excluded.value`, key, value)
	})
}
