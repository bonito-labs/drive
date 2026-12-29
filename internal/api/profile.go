package api

import "context"

// Profile is what an Account can also do on a server that lets people
// change their own display name from a signed-in device.
type Profile interface {
	RenameMe(ctx context.Context, req NameChange) (User, error)
}

// NameChange applies only if the signed-in person's ID and name still
// match the ones shown when the edit began.
type NameChange struct {
	User     string `json:"user"`
	Previous string `json:"previous"`
	Name     string `json:"name"`
}
