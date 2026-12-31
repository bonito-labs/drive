package api

import (
	"context"
	"time"
)

// Role is what a member may do in a drive.
type Role string

const (
	Owner  Role = "owner"  // everything, including members and purging
	Editor Role = "editor" // read and change files
	Viewer Role = "viewer" // read files
)

// Me is the caller.
type Me struct {
	User   User      `json:"user"`
	Token  TokenInfo `json:"token"`
	Server Server    `json:"server"`
}

// User is a person on this server.
type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Admin bool   `json:"admin,omitempty"` // may add people and create drives for them
}

// Server says what the client is talking to.
type Server struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
	Shared   bool   `json:"shared,omitempty"` // other computers of the owner have the same drives
	Notice   string `json:"notice,omitempty"` // what is wrong with sharing them now
}

// Protocol is raised when an old client can no longer talk to a new server.
const Protocol = 1

// Membership is a person in a drive.
type Membership struct {
	User User `json:"user"`
	Role Role `json:"role"`
}

// Grant narrows a token to one drive, and to one folder of it.
type Grant struct {
	Drive    string `json:"drive"`
	Folder   string `json:"folder,omitempty"`    // path when the grant was made
	FolderID string `json:"folder_id,omitempty"` // on creation, Folder must still name this entry
	Write    bool   `json:"write"`
}

// TokenKind says what holds a token.
type TokenKind string

const (
	DeviceToken  TokenKind = "device"  // a computer someone signed in on
	AgentToken   TokenKind = "agent"   // an agent or an integration
	SandboxToken TokenKind = "sandbox" // short-lived, always expires
)

// TokenInfo describes a token without its secret.
type TokenInfo struct {
	ID       string     `json:"id"`
	Label    string     `json:"label"` // shown beside every change made with it
	Kind     TokenKind  `json:"kind"`
	Grants   []Grant    `json:"grants,omitempty"` // none means everything the user may do
	Created  time.Time  `json:"created"`
	LastUsed *time.Time `json:"last_used,omitempty"`
	Expires  *time.Time `json:"expires,omitempty"`
	MadeBy   string     `json:"made_by,omitempty"` // id of the token that made it, which may have ended
}

// TokenRequest asks for a token that can do no more than the caller.
type TokenRequest struct {
	Label  string        `json:"label"`
	Kind   TokenKind     `json:"kind"`
	Grants []Grant       `json:"grants,omitempty"`
	TTL    time.Duration `json:"ttl,omitempty"`
}

// NewToken is the only time a secret is shown.
type NewToken struct {
	Info   TokenInfo `json:"info"`
	Secret string    `json:"secret"`
}

// Ended counts what stopped working together with a token, besides other tokens.
type Ended struct {
	Invites int `json:"invites"`
	SignIns int `json:"sign_ins"` // sign-in links and approved computers that nobody had used yet
	Links   int `json:"links"`
	Holds   int `json:"holds"` // changes that waited for a person's answer
}

func (e *Ended) Add(more Ended) {
	e.Invites += more.Invites
	e.SignIns += more.SignIns
	e.Links += more.Links
	e.Holds += more.Holds
}

// Endings is what an Account can also do on a server that can say it.
type Endings interface {
	// EndsWith says what RevokeToken would end, and ends nothing.
	EndsWith(ctx context.Context, id string) (Ended, error)
}

// Invite lets someone join a drive once.
type Invite struct {
	ID      string    `json:"id"`
	Drive   string    `json:"drive"`
	Role    Role      `json:"role"`
	Expires time.Time `json:"expires"`
	URL     string    `json:"url,omitempty"` // only when the invite is made
}

// Account is everything around drives: who, what and with which token.
type Account interface {
	Me(ctx context.Context) (Me, error)

	Drives(ctx context.Context) ([]DriveInfo, error)
	CreateDrive(ctx context.Context, name string) (DriveInfo, error)
	RenameDrive(ctx context.Context, drive, name string) error
	DeleteDrive(ctx context.Context, drive string) error
	// Open uses one drive, by id or by name.
	Open(ctx context.Context, drive string) (Drive, error)

	Members(ctx context.Context, drive string) ([]Membership, error)
	SetMember(ctx context.Context, drive, user string, role Role) error
	RemoveMember(ctx context.Context, drive, user string) error
	Invites(ctx context.Context, drive string) ([]Invite, error)
	CreateInvite(ctx context.Context, drive string, role Role, ttl time.Duration) (Invite, error)
	RevokeInvite(ctx context.Context, drive, invite string) error

	Tokens(ctx context.Context) ([]TokenInfo, error)
	CreateToken(ctx context.Context, req TokenRequest) (NewToken, error)
	// ExtendToken makes a token end ttl from now, or never when ttl is 0, and
	// keeps its secret. An agent's access can do this only for tokens it made,
	// and gives them no more time than it has.
	ExtendToken(ctx context.Context, id string, ttl time.Duration) (TokenInfo, error)
	RevokeToken(ctx context.Context, id string) (Ended, error)

	// Users and RemoveUser are for the server's admin.
	Users(ctx context.Context) ([]User, error)
	RemoveUser(ctx context.Context, user string) error
}
