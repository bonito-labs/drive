package store

import (
	"context"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Access issued for a particular MCP resource must not authenticate to the
// rest of the HTTP API, even on a replica. Prefixing the stored digest keeps
// it distinct from the ordinary token index without a database migration.
func mcpAccessHash(resource, secret string) []byte {
	return append([]byte("mcp:"), hashSecret(resource+"\x00"+secret)...)
}

// MCPAccount accepts normal Bonito tokens and the access tokens issued to
// OAuth clients for this precise public resource.
func (s *Store) MCPAccount(secret, session, resource string) (*Account, error) {
	if !strings.HasPrefix(secret, "mcp_") {
		return s.Account(secret, session)
	}
	if resource == "" {
		return nil, signedOut()
	}
	return s.accountByHash(mcpAccessHash(resource, secret), session)
}

// CreateMCPAccess rechecks the user's current rights at code redemption.
// The ordinary token list, folder binding, activity log and revocation all
// continue to work for an OAuth connection.
func (a *Account) CreateMCPAccess(ctx context.Context, resource, label string, grant api.Grant) (api.NewToken, error) {
	if resource == "" || grant.Drive == "" || (grant.Folder != "" && grant.FolderID == "") {
		return api.NewToken{}, api.Errorf(api.CodeInvalid, "Choose a drive and confirm the folder to share.")
	}
	var made api.NewToken
	err := a.change(ctx, func(t *txn, c caller) error {
		if err := c.person(); err != nil {
			return err
		}
		d, err := t.drive(c, grant.Drive)
		if err != nil {
			return err
		}
		if d.id != grant.Drive || d.n < 0 {
			return api.Errorf(api.CodeForbidden, "Choose a drive to share with this client.")
		}
		made, err = t.createToken(c, api.TokenRequest{
			Kind: api.AgentToken, Label: label, Grants: []api.Grant{grant}, TTL: 24 * time.Hour,
		}, a.s.now().UTC())
		if err != nil {
			return err
		}
		made.Secret = "mcp_" + strings.TrimPrefix(made.Secret, "bon_")
		return t.exec(`UPDATE tokens SET hash = ? WHERE id = ?`, mcpAccessHash(resource, made.Secret), made.Info.ID)
	})
	if err != nil {
		return api.NewToken{}, err
	}
	return made, nil
}
