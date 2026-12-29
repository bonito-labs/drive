package store

import (
	"context"

	"github.com/bonito-labs/drive/internal/api"
)

var _ api.Profile = (*Account)(nil)

// RenameMe changes the signed-in person's name. Past commits keep the name
// recorded when they were made.
func (a *Account) RenameMe(ctx context.Context, req api.NameChange) (api.User, error) {
	var user api.User
	err := a.change(ctx, func(t *txn, c caller) error {
		if err := c.person(); err != nil {
			return err
		}
		if req.User == "" || req.Previous == "" {
			return api.Errorf(api.CodeInvalid, "Include your user ID and current name. Reload and try again.")
		}
		if req.User != c.user.ID || req.Previous != c.user.Name {
			return api.Errorf(api.CodeStale, "Your account or name changed. Reload and try again.")
		}
		name, err := cleanLabel("A person", req.Name)
		if err != nil {
			return err
		}
		if name != c.user.Name {
			if err := t.freeNameExcept(name, c.user.ID); err != nil {
				return err
			}
			if err := t.exec(`UPDATE users SET name = ? WHERE id = ?`, name, c.user.ID); err != nil {
				return err
			}
			c.user.Name = name
		}
		user = c.user
		return nil
	})
	return user, err
}
