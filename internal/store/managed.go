package store

import (
	"context"
	"crypto/rand"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

const managedPrefix = "oidc:"

// SignInManaged signs a browser in after the server has verified the provider's
// issuer and subject. Only that pair identifies the account. Display names are
// suggestions for new users, and are never used to find a returning user.
// A zero limit lets existing users sign in while registration is closed.
func (s *Store) SignInManaged(ctx context.Context, issuer, subject, displayName, label string, maxAccounts int) (string, error) {
	for _, part := range []string{issuer, subject} {
		if strings.TrimSpace(part) == "" || strings.ContainsRune(part, 0) || !utf8.ValidString(part) {
			return "", api.Errorf(api.CodeInvalid, "The sign-in provider did not supply a valid identity.")
		}
	}
	if maxAccounts < 0 {
		return "", api.Errorf(api.CodeInvalid, "The account limit cannot be negative.")
	}
	// Keep the exact pair out of the database and of its backups.
	key := managedPrefix + lowerBase32.EncodeToString(hashSecret(issuer+"\x00"+subject))
	secret, hash := newSecret("")
	err := s.write(ctx, func(t *txn) error {
		var one int
		if ok, err := t.get(`SELECT 1 FROM users WHERE admin = 1 LIMIT 1`, nil, &one); err != nil {
			return err
		} else if !ok {
			return api.Errorf(api.CodeForbidden, "The server needs an administrator before anyone can sign in.")
		}
		now := s.now()
		var user string
		found, err := t.get(`SELECT COALESCE(u.id, '') FROM meta m
			LEFT JOIN users u ON u.id = m.value AND u.admin = 0 WHERE m.key = ?`, []any{key}, &user)
		if err != nil {
			return err
		}
		if !found {
			user, err = t.enrollManaged(key, displayName, maxAccounts, now)
			if err != nil {
				return err
			}
		} else if user == "" {
			return api.Errorf(api.CodeForbidden, "This account can no longer sign in. Contact the server administrator.")
		}
		device, err := t.addDevice(user, label, now)
		if err != nil {
			return err
		}
		return t.newSession(device.Info.ID, hash, now, false)
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// Count accounts, provision the private drive and remember the identity in the
// same transaction as the session. Two first visits can only create one drive.
func (t *txn) enrollManaged(key, displayName string, limit int, now time.Time) (string, error) {
	if limit == 0 {
		return "", api.Errorf(api.CodeForbidden, "Registration on this server is closed.")
	}
	var used int
	if _, err := t.get(`SELECT COUNT(*) FROM meta m JOIN users u ON u.id = m.value WHERE m.key GLOB ?`,
		[]any{managedPrefix + "*"}, &used); err != nil {
		return "", err
	}
	if used >= limit {
		return "", api.Errorf(api.CodeFull, "This server has reached its account limit.")
	}
	name, err := cleanLabel("A person", displayName)
	if err != nil {
		name = "Member"
	}
	// A provider may give several people the same name, or a reserved one.
	base := []rune(name)
	for {
		err := t.freeName(name)
		if err == nil {
			break
		}
		if api.CodeOf(err) != api.CodeExists && api.CodeOf(err) != api.CodeInvalid {
			return "", err
		}
		name = string(base[:min(len(base), 93)]) + " " + rand.Text()[:6]
	}
	user, err := t.addUser(name, false, now)
	if err != nil {
		return "", err
	}
	if _, err := t.createDrive(caller{user: user}, "Drive", now); err != nil {
		return "", err
	}
	return user.ID, t.exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, key, user.ID)
}
