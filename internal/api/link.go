package api

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"strings"
	"time"
)

// How long a link to a file lasts, and how many one token can have at once.
const (
	LinkTTL    = time.Hour
	MinLinkTTL = time.Minute
	MaxLinkTTL = 7 * 24 * time.Hour
	MaxLinks   = 1000
)

// Link is an address that gives one file to whoever has it, never more than the
// token that made it may read at the moment of use. Agents and sandboxes make none.
type Link struct {
	ID    string `json:"id"`
	Drive string `json:"drive"`
	Entry string `json:"entry"`
	// Path is where the file is now, or empty if the caller cannot see it there.
	Path    string    `json:"path,omitempty"`
	Rev     int64     `json:"rev,omitempty"` // 0 means the current version
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	By      Actor     `json:"by"`
	// URL holds the secret, so it is there only when the link is made.
	URL         string `json:"url,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"` // with URL: of the server's own certificate
}

// LinkRequest names a file by id or by path. If both are set, the path must
// still be where the file is.
type LinkRequest struct {
	Path string        `json:"path,omitempty"`
	ID   string        `json:"id,omitempty"`
	Rev  int64         `json:"rev,omitempty"`
	TTL  time.Duration `json:"ttl,omitempty"`
}

// Life is how long the link is asked to last.
func (r LinkRequest) Life() (time.Duration, error) {
	switch {
	case r.Rev < 0:
		return 0, Errorf(CodeInvalid, "A revision cannot be below zero.")
	case r.TTL == 0:
		return LinkTTL, nil
	case r.TTL < MinLinkTTL || r.TTL > MaxLinkTTL:
		return 0, Errorf(CodeInvalid, "A link lasts from 1 minute to 7 days (168h).")
	}
	return r.TTL, nil
}

// Links is what a Drive can also do on a server that gives out links. A token
// sees the links that it and the tokens it made have made, and a person who sees
// the whole drive sees and can revoke all of them.
type Links interface {
	CreateLink(ctx context.Context, req LinkRequest) (Link, error)
	Links(ctx context.Context) ([]Link, error)
	RevokeLink(ctx context.Context, id string) error
}

// LinkID is the id of the link with this secret, so that a link can be revoked
// by its address.
func LinkID(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return "lnk_" + strings.ToLower(base32.StdEncoding.EncodeToString(sum[:10]))
}
