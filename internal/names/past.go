package names

import (
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Past checks what a commit says about its origin elsewhere, and returns it as it is stored.
func Past(p *api.Past, sender api.TokenKind) (*api.Past, error) {
	switch {
	case p == nil:
		return nil, nil
	case sender == api.AgentToken || sender == api.SandboxToken:
		return nil, api.Errorf(api.CodeForbidden, "Only a person can bring in history that others wrote. Do it on a computer you signed in on.")
	case len(p.Author) > 200 || len(p.Email) > 200 || len(p.ID) > 200:
		return nil, api.Errorf(api.CodeInvalid, "An author, an email address and an id from elsewhere can each be 200 bytes long.")
	case p.Time.Year() < 1 || p.Time.Year() > 9998:
		return nil, api.Errorf(api.CodeInvalid, "The time of a change from elsewhere is out of range.")
	}
	return &api.Past{Author: Line(p.Author), Email: Line(p.Email), Time: p.Time.Truncate(time.Second), ID: Line(p.ID)}, nil
}
