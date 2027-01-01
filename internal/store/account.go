package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

var lowerBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func newID(kind string) string {
	var b [10]byte
	rand.Read(b[:])
	return kind + "_" + lowerBase32.EncodeToString(b[:])
}

// newSecret returns a secret and the hash that is stored for it. The secret is
// random, so a plain hash cannot be guessed back.
func newSecret(prefix string) (string, []byte) {
	var b [32]byte
	rand.Read(b[:])
	secret := prefix + base64.RawURLEncoding.EncodeToString(b[:])
	return secret, hashSecret(secret)
}

func hashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// Account is what one token may do. Every call checks the token again.
type Account struct {
	s       *Store
	token   string
	session string
	agent   *api.Actor // set when an agent or sandbox asks
}

var _ api.Account = (*Account)(nil)

// Account finds the account behind a secret.
func (s *Store) Account(secret, session string) (*Account, error) {
	return s.accountByHash(hashSecret(secret), session)
}

func (s *Store) accountByHash(hash []byte, session string) (*Account, error) {
	a := &Account{s: s, session: session}
	err := s.read(bg, func(q *conn) error {
		if ok, err := q.get(`SELECT id FROM tokens WHERE hash = ?`, []any{hash}, &a.token); err != nil {
			return err
		} else if !ok {
			return signedOut()
		}
		c, err := a.caller(q)
		if err == nil && c.token.Kind != api.DeviceToken {
			actor := c.actor()
			actor.Session = session
			a.agent = &actor
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	s.used.mark(a.token, s.now())
	return a, nil
}

// Agent is who asks and the id of the token, when that is an agent or a sandbox.
func (a *Account) Agent() (api.Actor, string) {
	if a.agent == nil {
		return api.Actor{}, ""
	}
	return *a.agent, a.token
}

func signedOut() error {
	return api.Errorf(api.CodeUnauthorized, "This access does not work or has ended. Sign in again with bonito login.")
}

type grant struct {
	drive  int64
	folder string
	path   string
	write  bool
	inside string // ids of the folders this one was narrowed from, with spaces between
}

// caller is the person and token behind a call.
type caller struct {
	user   api.User
	token  api.TokenInfo
	scoped bool
	grants []grant
}

const tokenColumns = `t.id, t.label, t.kind, t.scoped, t.created, t.last_used, t.expires, COALESCE(t.parent, '')`

func scanToken(row scanner, more ...any) (api.TokenInfo, bool, error) {
	var info api.TokenInfo
	var scoped bool
	var created int64
	var used, expires sql.NullInt64
	err := row.Scan(append([]any{&info.ID, &info.Label, &info.Kind, &scoped, &created, &used, &expires, &info.MadeBy}, more...)...)
	info.Created = time.Unix(0, created).UTC()
	for _, at := range []struct {
		from sql.NullInt64
		to   **time.Time
	}{{used, &info.LastUsed}, {expires, &info.Expires}} {
		if at.from.Valid {
			when := time.Unix(0, at.from.Int64).UTC()
			*at.to = &when
		}
	}
	return info, scoped, err
}

func (a *Account) caller(q *conn) (caller, error) {
	var c caller
	found := false
	err := q.each(`SELECT `+tokenColumns+`, u.id, u.name, u.admin FROM tokens t JOIN users u ON u.id = t.user WHERE t.id = ?`, []any{a.token},
		func(rows *sql.Rows) (bool, error) {
			var err error
			c.token, c.scoped, err = scanToken(rows, &c.user.ID, &c.user.Name, &c.user.Admin)
			found = true
			return false, err
		})
	if err != nil {
		return c, err
	}
	if !found || c.token.Expires != nil && !a.s.now().Before(*c.token.Expires) {
		return c, signedOut()
	}
	if c.scoped {
		if c.grants, err = q.grants(a.token); err != nil {
			return c, err
		}
		c.token.Grants, err = q.shownGrants(c.grants)
	}
	return c, err
}

func (q *conn) grants(token string) ([]grant, error) {
	var all []grant
	err := q.each(`SELECT drive, folder, path, write, inside FROM grants WHERE token = ?`, []any{token}, func(rows *sql.Rows) (bool, error) {
		var g grant
		err := rows.Scan(&g.drive, &g.folder, &g.path, &g.write, &g.inside)
		all = append(all, g)
		return true, err
	})
	return all, err
}

func (q *conn) shownGrants(grants []grant) ([]api.Grant, error) {
	shown := []api.Grant{}
	for _, g := range grants {
		var id string
		if _, err := q.get(`SELECT id FROM drives WHERE n = ?`, []any{g.drive}, &id); err != nil {
			return nil, err
		}
		shown = append(shown, api.Grant{Drive: id, Folder: g.path, Write: g.write})
	}
	return shown, nil
}

func (c caller) grant(drive int64) (grant, bool) {
	if !c.scoped {
		return grant{drive: drive, write: true}, true
	}
	for _, g := range c.grants {
		if g.drive == drive {
			return g, true
		}
	}
	return grant{}, false
}

// person fails unless a person holds this token and it covers everything they may do.
func (c caller) person() error {
	if c.scoped || c.token.Kind != api.DeviceToken {
		return api.Errorf(api.CodeForbidden, "An agent's access cannot do this. Do it on a computer you signed in on.")
	}
	return nil
}

func noDrive() error {
	return api.Errorf(api.CodeNotFound, "There is no such drive, or you are not a member of it.")
}

func (d *Drive) access(q *conn) (access, error) {
	if d.by == nil { // the server itself, which sees all of the drive and writes nothing
		a := access{tree: q.tree(d.n, forever)}
		ok, err := q.get(`SELECT name, seq FROM drives WHERE n = ? AND deleted IS NULL`, []any{d.n}, &a.name, &a.seq)
		if err == nil && !ok {
			err = noDrive()
		}
		if err == nil {
			a.scope, err = newScope(a.tree, "")
		}
		return a, err
	}
	c, err := d.by.caller(q)
	if err != nil {
		return access{}, err
	}
	a, err := q.access(c, d.n)
	a.actor.Session = d.by.session
	return a, err
}

func (c caller) actor() api.Actor {
	return api.Actor{User: c.user.ID, Name: c.user.Name, Label: c.token.Label, Kind: c.token.Kind}
}

func (q *conn) access(c caller, drive int64) (access, error) {
	if drive < 0 {
		return q.draftAccess(c, drive)
	}
	a := access{tree: q.tree(drive, forever), holder: c.token.ID, actor: c.actor()}
	ok, err := q.get(`SELECT d.name, d.seq, m.role FROM drives d JOIN members m ON m.drive = d.n AND m.user = ? WHERE d.n = ? AND d.deleted IS NULL`,
		[]any{c.user.ID, drive}, &a.name, &a.seq, &a.role)
	if err != nil {
		return a, err
	}
	g, granted := c.grant(drive)
	if !ok || !granted {
		return a, noDrive()
	}
	a.write = g.write && a.role != api.Viewer
	if a.scope, err = newScope(a.tree, g.folder); err != nil {
		return a, err
	}
	return a, a.scope.keepInside(strings.Fields(g.inside))
}

func (a *Account) Me(ctx context.Context) (api.Me, error) {
	var me api.Me
	err := a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		me = api.Me{User: c.user, Token: c.token, Server: a.s.Server()}
		return err
	})
	return me, err
}

// Server says what this server is.
func (s *Store) Server() api.Server {
	return api.Server{Name: s.opt.Name, Version: s.opt.Version, Protocol: api.Protocol}
}

type driveRow struct {
	n        int64
	id, name string
}

func (q *conn) drivesOf(c caller) ([]driveRow, error) {
	var all []driveRow
	err := q.each(`SELECT d.n, d.id, d.name FROM members m JOIN drives d ON d.n = m.drive WHERE m.user = ? AND d.deleted IS NULL ORDER BY d.name, d.id`,
		[]any{c.user.ID}, func(rows *sql.Rows) (bool, error) {
			var d driveRow
			err := rows.Scan(&d.n, &d.id, &d.name)
			if _, ok := c.grant(d.n); ok {
				all = append(all, d)
			}
			return true, err
		})
	for _, g := range c.grants { // a draft is listed only for who sees nothing else of its drive
		if err == nil && g.drive < 0 {
			var d driveRow
			var ok bool
			if ok, err = q.get(`SELECT n, id, name FROM drives WHERE n = ? AND deleted IS NULL`, []any{g.drive}, &d.n, &d.id, &d.name); ok {
				all = append(all, d)
			}
		}
	}
	return all, err
}

// drive finds one by id or by name.
func (q *conn) drive(c caller, name string) (driveRow, error) {
	if isDraft(name) {
		return q.draft(c, name)
	}
	all, err := q.drivesOf(c)
	if err != nil {
		return driveRow{}, err
	}
	var found []driveRow
	for _, d := range all {
		if d.id == name {
			return d, nil
		}
		if names.Fold(d.name) == names.Fold(name) {
			found = append(found, d)
		}
	}
	switch len(found) {
	case 0:
		return driveRow{}, noDrive()
	case 1:
		return found[0], nil
	}
	return driveRow{}, api.Errorf(api.CodeInvalid, "You have %d drives named %s. Use the drive's id instead.", len(found), name)
}

func (a *Account) Drives(ctx context.Context) ([]api.DriveInfo, error) {
	infos := []api.DriveInfo{}
	err := a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		all, err := q.drivesOf(c)
		if err != nil {
			return err
		}
		infos = infos[:0]
		for _, d := range all {
			access, err := q.access(c, d.n)
			if api.CodeOf(err) == api.CodeNotFound && err != nil {
				continue
			} else if err != nil {
				return err
			}
			infos = append(infos, access.info(a.s, d.id))
		}
		return nil
	})
	return infos, err
}

func (a *Account) Open(ctx context.Context, name string) (api.Drive, error) {
	d := &Drive{s: a.s, by: a}
	err := a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		row, err := q.drive(c, name)
		if err != nil {
			return err
		}
		d.n, d.id = row.n, row.id
		in, err := q.access(c, row.n)
		d.of = in.of
		return err
	})
	if err != nil {
		return nil, err
	}
	return d, nil
}

// ID names the drive on this server.
func (d *Drive) ID() string { return d.id }

// DraftOf is the id of the drive that a draft belongs to, or empty for a drive.
func (d *Drive) DraftOf() string { return d.of }

// change runs fn as the caller in a write transaction.
func (a *Account) change(ctx context.Context, fn func(t *txn, c caller) error) error {
	return a.s.write(ctx, func(t *txn) error {
		c, err := a.caller(t.conn)
		if err != nil {
			return err
		}
		return fn(t, c)
	})
}

// owned runs fn when the caller is a person who owns the drive.
func (a *Account) owned(ctx context.Context, name string, fn func(t *txn, c caller, d driveRow) error) error {
	return a.change(ctx, func(t *txn, c caller) error {
		d, err := t.drive(c, name)
		if err != nil {
			return err
		}
		if err := c.person(); err != nil {
			return err
		}
		if d.n < 0 {
			return noNesting()
		}
		if role, err := t.role(d.n, c.user.ID); err != nil {
			return err
		} else if role != api.Owner {
			return api.Errorf(api.CodeForbidden, "Only an owner of %s can do this.", d.name)
		}
		return fn(t, c, d)
	})
}

func (q *conn) role(drive int64, user string) (api.Role, error) {
	var role api.Role
	_, err := q.get(`SELECT role FROM members WHERE drive = ? AND user = ?`, []any{drive, user}, &role)
	return role, err
}

// cleanLabel checks a name that people see: a drive, a person or a token.
func cleanLabel(what, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return "", api.Errorf(api.CodeInvalid, "%s needs a name of up to 100 characters, with no control characters.", what)
	}
	return name, nil
}

// DriveName tidies the name of a new drive, or says what is wrong with it.
func DriveName(name string) (string, error) {
	name, err := cleanLabel("A drive", name)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, "drv_") || strings.HasPrefix(name, "dft_") {
		return "", api.Errorf(api.CodeInvalid, "A drive name cannot contain slashes or start with drv_ or dft_.")
	}
	return name, nil
}

func (t *txn) freeDriveName(c caller, name string) (string, error) {
	name, err := DriveName(name)
	if err != nil {
		return "", err
	}
	all, err := t.drivesOf(c)
	for _, d := range all {
		if names.Fold(d.name) == names.Fold(name) {
			return "", api.Errorf(api.CodeExists, "You already have a drive named %s.", d.name)
		}
	}
	return name, err
}

func (a *Account) CreateDrive(ctx context.Context, name string) (api.DriveInfo, error) {
	var info api.DriveInfo
	err := a.change(ctx, func(t *txn, c caller) error {
		if c.scoped {
			return api.Errorf(api.CodeForbidden, "This access is limited to some drives and cannot make new ones.")
		}
		var one int
		if writes, err := t.get(`SELECT 1 FROM members m JOIN drives d ON d.n = m.drive WHERE m.user = ? AND m.role <> ? AND d.deleted IS NULL`, []any{c.user.ID, api.Viewer}, &one); err != nil {
			return err
		} else if !writes && !c.user.Admin {
			return api.Errorf(api.CodeForbidden, "Only people who can change files in some drive here can make new ones. Ask to become an editor.")
		}
		d, err := t.createDrive(c, name, a.s.now())
		if err != nil {
			return err
		}
		access, err := t.access(c, d.n)
		info = access.info(a.s, d.id)
		return err
	})
	return info, err
}

func (t *txn) createDrive(c caller, name string, now time.Time) (driveRow, error) {
	name, err := t.freeDriveName(c, name)
	if err != nil {
		return driveRow{}, err
	}
	d := driveRow{id: newID("drv"), name: name}
	if _, err := t.get(`INSERT INTO drives (id, name, created) VALUES (?, ?, ?) RETURNING n`, []any{d.id, name, now.UnixNano()}, &d.n); err != nil {
		return d, err
	}
	return d, t.exec(`INSERT INTO members (drive, user, role) VALUES (?, ?, ?)`, d.n, c.user.ID, api.Owner)
}

func (a *Account) RenameDrive(ctx context.Context, drive, name string) error {
	return a.owned(ctx, drive, func(t *txn, c caller, d driveRow) error {
		if names.Fold(name) != names.Fold(d.name) {
			var err error
			if name, err = t.freeDriveName(c, name); err != nil {
				return err
			}
		}
		return t.exec(`UPDATE drives SET name = ? WHERE n = ?`, strings.TrimSpace(name), d.n)
	})
}

func (a *Account) DeleteDrive(ctx context.Context, drive string) error {
	return a.owned(ctx, drive, func(t *txn, _ caller, d driveRow) error {
		t.onCommit(a.s.hub.accessChanged)
		return t.exec(`UPDATE drives SET deleted = ? WHERE n = ?`, a.s.now().UnixNano(), d.n)
	})
}

// seen runs fn when the caller is a member of the drive and not limited to a folder.
func (a *Account) seen(ctx context.Context, name string, fn func(q *conn, d driveRow) error) error {
	return a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		d, err := q.drive(c, name)
		if err != nil {
			return err
		}
		if c.scoped {
			return api.Errorf(api.CodeForbidden, "This access covers files only, not who is in the drive.")
		}
		if d.n < 0 {
			return noNesting()
		}
		return fn(q, d)
	})
}

func (a *Account) Members(ctx context.Context, drive string) ([]api.Membership, error) {
	all := []api.Membership{}
	err := a.seen(ctx, drive, func(q *conn, d driveRow) error {
		return q.each(`SELECT u.id, u.name, u.admin, m.role FROM members m JOIN users u ON u.id = m.user WHERE m.drive = ? ORDER BY u.name, u.id`,
			[]any{d.n}, func(rows *sql.Rows) (bool, error) {
				var m api.Membership
				err := rows.Scan(&m.User.ID, &m.User.Name, &m.User.Admin, &m.Role)
				all = append(all, m)
				return true, err
			})
	})
	return all, err
}

func validRole(role api.Role) error {
	switch role {
	case api.Owner, api.Editor, api.Viewer:
		return nil
	}
	return api.Errorf(api.CodeInvalid, "A role is owner, editor or viewer.")
}

// keepOwner fails when user is the only owner left.
func (t *txn) keepOwner(drive int64, user string) error {
	var others int
	if _, err := t.get(`SELECT COUNT(*) FROM members WHERE drive = ? AND role = 'owner' AND user <> ?`, []any{drive, user}, &others); err != nil {
		return err
	}
	if others == 0 {
		return api.Errorf(api.CodeInvalid, "A drive needs an owner. Make someone else an owner first.")
	}
	return nil
}

func (a *Account) SetMember(ctx context.Context, drive, user string, role api.Role) error {
	if err := validRole(role); err != nil {
		return err
	}
	return a.owned(ctx, drive, func(t *txn, c caller, d driveRow) error {
		now, err := t.role(d.n, user)
		if err != nil {
			return err
		}
		if now == "" {
			if !c.user.Admin {
				return api.Errorf(api.CodeNotFound, "That person is not in this drive. Invite them with bonito invite.")
			}
			var name string
			if ok, err := t.get(`SELECT name FROM users WHERE id = ?`, []any{user}, &name); err != nil {
				return err
			} else if !ok {
				return api.Errorf(api.CodeNotFound, "There is no such person on this server. Invite them with bonito invite.")
			}
		}
		if now == api.Owner && role != api.Owner {
			if err := t.keepOwner(d.n, user); err != nil {
				return err
			}
		}
		t.onCommit(a.s.hub.accessChanged)
		return t.exec(`INSERT INTO members (drive, user, role) VALUES (?, ?, ?) ON CONFLICT DO UPDATE SET role = excluded.role`, d.n, user, role)
	})
}

func (a *Account) RemoveMember(ctx context.Context, drive, user string) error {
	return a.change(ctx, func(t *txn, c caller) error {
		d, err := t.drive(c, drive)
		if err != nil {
			return err
		}
		if err := c.person(); err != nil {
			return err
		}
		if d.n < 0 {
			return noNesting()
		}
		mine, err := t.role(d.n, c.user.ID)
		if err != nil {
			return err
		}
		if mine != api.Owner && user != c.user.ID {
			return api.Errorf(api.CodeForbidden, "Only an owner of %s can do this.", d.name)
		}
		role, err := t.role(d.n, user)
		if err != nil {
			return err
		}
		switch role {
		case "":
			return api.Errorf(api.CodeNotFound, "That person is not in this drive.")
		case api.Owner:
			if err := t.keepOwner(d.n, user); err != nil {
				return err
			}
		}
		t.onCommit(a.s.hub.accessChanged)
		return t.exec(`DELETE FROM members WHERE drive = ? AND user = ?`, d.n, user)
	})
}

const (
	inviteTime    = 7 * 24 * time.Hour
	maxInviteTime = 30 * 24 * time.Hour
)

func (a *Account) Invites(ctx context.Context, drive string) ([]api.Invite, error) {
	all := []api.Invite{}
	err := a.seen(ctx, drive, func(q *conn, d driveRow) error {
		return q.each(`SELECT id, role, expires FROM invites WHERE drive = ? AND user = '' AND expires > ? ORDER BY expires`,
			[]any{d.n, a.s.now().UnixNano()}, func(rows *sql.Rows) (bool, error) {
				i := api.Invite{Drive: d.id}
				var expires int64
				err := rows.Scan(&i.ID, &i.Role, &expires)
				i.Expires = time.Unix(0, expires).UTC()
				all = append(all, i)
				return true, err
			})
	})
	return all, err
}

// CreateInvite returns the invite with its code as the URL. The server adds its address.
func (a *Account) CreateInvite(ctx context.Context, drive string, role api.Role, ttl time.Duration) (api.Invite, error) {
	if err := validRole(role); err != nil {
		return api.Invite{}, err
	}
	if ttl <= 0 {
		ttl = inviteTime
	}
	var i api.Invite
	err := a.owned(ctx, drive, func(t *txn, c caller, d driveRow) error {
		var err error
		i, err = t.issueInvite(c, d, role, ttl, a.s.now())
		return err
	})
	return i, err
}

// Provision creates a drive and the first co-owner invitation atomically.
// Existing drives are never reused, even after a client retries a lost response.
func (a *Account) Provision(ctx context.Context, name string) (api.Invite, error) {
	var i api.Invite
	err := a.change(ctx, func(t *txn, c caller) error {
		if err := c.admin(); err != nil {
			return err
		}
		now := a.s.now()
		d, err := t.createDrive(c, name, now)
		if err != nil {
			return err
		}
		i, err = t.issueInvite(c, d, api.Owner, time.Hour, now)
		return err
	})
	return i, err
}

func (t *txn) issueInvite(c caller, d driveRow, role api.Role, ttl time.Duration, now time.Time) (api.Invite, error) {
	secret, hash := newSecret("")
	i := api.Invite{ID: newID("inv"), Drive: d.id, Role: role, Expires: now.Add(min(ttl, maxInviteTime)).UTC(), URL: secret}
	return i, t.exec(`INSERT INTO invites (id, hash, drive, role, creator, token, created, expires) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		i.ID, hash, d.n, role, c.user.ID, c.token.ID, now.UnixNano(), i.Expires.UnixNano())
}

func (a *Account) RevokeInvite(ctx context.Context, drive, invite string) error {
	return a.owned(ctx, drive, func(t *txn, _ caller, d driveRow) error {
		n, err := t.run(`DELETE FROM invites WHERE drive = ? AND id = ?`, d.n, invite)
		if err == nil && n == 0 {
			return api.Errorf(api.CodeNotFound, "There is no such invite. It may have been used already.")
		}
		return err
	})
}

func (a *Account) Tokens(ctx context.Context) ([]api.TokenInfo, error) {
	all := []api.TokenInfo{}
	err := a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		var scoped []int
		if err := q.each(`SELECT `+tokenColumns+` FROM tokens t WHERE t.user = ? AND (t.expires IS NULL OR t.expires > ?) ORDER BY t.created, t.id`,
			[]any{c.user.ID, a.s.now().UnixNano()}, func(rows *sql.Rows) (bool, error) {
				info, limited, err := scanToken(rows)
				if limited {
					scoped = append(scoped, len(all))
				}
				all = append(all, info)
				return true, err
			}); err != nil {
			return err
		}
		for _, i := range scoped {
			grants, err := q.grants(all[i].ID)
			if err != nil {
				return err
			}
			if all[i].Grants, err = q.shownGrants(grants); err != nil {
				return err
			}
		}
		if c.person() != nil {
			mine := all[:0]
			for _, info := range all {
				if ok, err := q.below(info.ID, c.token.ID); err != nil {
					return err
				} else if ok {
					mine = append(mine, info)
				}
			}
			all = mine
		}
		return nil
	})
	return all, err
}

// ExtendToken gives a token another end, counted from now, or none when ttl is 0.
// Its secret stays.
func (a *Account) ExtendToken(ctx context.Context, id string, ttl time.Duration) (api.TokenInfo, error) {
	var info api.TokenInfo
	err := a.change(ctx, func(t *txn, c caller) error {
		var err error
		info, err = t.extendToken(c, id, ttl, a.s.now().UTC())
		if err == nil {
			t.onCommit(a.s.hub.accessChanged)
		}
		return err
	})
	if err != nil {
		return api.TokenInfo{}, err
	}
	return info, nil
}

func (t *txn) extendToken(c caller, id string, ttl time.Duration, now time.Time) (api.TokenInfo, error) {
	var info api.TokenInfo
	var scoped, found bool
	if err := t.each(`SELECT `+tokenColumns+` FROM tokens t WHERE t.id = ? AND t.user = ? AND (t.expires IS NULL OR t.expires > ?)`, []any{id, c.user.ID, now.UnixNano()},
		func(rows *sql.Rows) (bool, error) {
			var err error
			info, scoped, err = scanToken(rows)
			found = true
			return false, err
		}); err != nil {
		return info, err
	}
	person := c.person() == nil
	if found && !person {
		if own, err := t.below(c.token.ID, id); err != nil {
			return info, err
		} else if own {
			return info, api.Errorf(api.CodeForbidden, "An agent cannot change when it or its maker ends. Do it on a computer you signed in on.")
		}
		var err error
		if found, err = t.below(id, c.token.ID); err != nil {
			return info, err
		}
	}
	switch {
	case !found:
		return info, api.Errorf(api.CodeNotFound, "There is no such token. One that has ended cannot be extended: make a new one.")
	case ttl < 0:
		return info, api.Errorf(api.CodeInvalid, "A token cannot end in the past. To stop it now, revoke it.")
	case info.Kind == api.SandboxToken && (ttl == 0 || ttl > maxSandboxTime):
		return info, api.Errorf(api.CodeInvalid, "A sandbox token lasts at most 7 days.")
	}
	var end *time.Time
	if ttl > 0 {
		at := now.Add(ttl)
		end = &at
	}
	// An agent gives no more time than it has, or than any token between has.
	if !person {
		for above := info.MadeBy; above != ""; {
			var parent sql.NullString
			var expires sql.NullInt64
			if _, err := t.get(`SELECT parent, expires FROM tokens WHERE id = ?`, []any{above}, &parent, &expires); err != nil {
				return info, err
			}
			if limit := time.Unix(0, expires.Int64).UTC(); expires.Valid && (end == nil || end.After(limit)) {
				end = &limit
			}
			if above == c.token.ID {
				break
			}
			above = parent.String
		}
	}
	if limit := c.token.Expires; limit != nil && (end == nil || end.After(*limit)) {
		end = limit
	}
	if end != nil && !end.After(now) {
		return info, api.Errorf(api.CodeInvalid, "The token it was made with has ended. Make a new one.")
	}
	var expires any
	if end != nil {
		expires = end.UnixNano()
	}
	if err := t.exec(`UPDATE tokens SET expires = ? WHERE id = ?`, expires, id); err != nil {
		return info, err
	}
	// What an agent made does not outlast it. A computer's agents go on.
	if end != nil && info.Kind != api.DeviceToken {
		if err := t.exec(`WITH RECURSIVE under (id) AS (SELECT ? UNION SELECT t.id FROM tokens t JOIN under u ON t.parent = u.id)
			UPDATE tokens SET expires = ?2 WHERE id IN (SELECT id FROM under) AND (expires IS NULL OR expires > ?2)`, id, expires); err != nil {
			return info, err
		}
	}
	info.Expires = end
	if !scoped {
		return info, nil
	}
	grants, err := t.grants(id)
	if err != nil {
		return info, err
	}
	info.Grants, err = t.shownGrants(grants)
	return info, err
}

// below reports whether a token is, or was made with, another one.
func (q *conn) below(id, parent string) (bool, error) {
	for id != "" {
		if id == parent {
			return true, nil
		}
		var above sql.NullString
		if _, err := q.get(`SELECT parent FROM tokens WHERE id = ?`, []any{id}, &above); err != nil {
			return false, err
		}
		id = above.String
	}
	return false, nil
}

const (
	sandboxTime    = time.Hour
	maxSandboxTime = 7 * 24 * time.Hour
)

func (a *Account) CreateToken(ctx context.Context, req api.TokenRequest) (api.NewToken, error) {
	var made api.NewToken
	err := a.change(ctx, func(t *txn, c caller) error {
		var err error
		made, err = t.createToken(c, req, a.s.now().UTC())
		return err
	})
	return made, err
}

func (t *txn) createToken(c caller, req api.TokenRequest, now time.Time) (api.NewToken, error) {
	var none api.NewToken
	label, err := cleanLabel("A token", req.Label)
	if err != nil {
		return none, err
	}
	switch req.Kind {
	case api.DeviceToken:
		if err := c.person(); err != nil {
			return none, err
		}
		if len(req.Grants) > 0 {
			return none, api.Errorf(api.CodeInvalid, "A device has all of your access. Use kind agent to limit it to a drive or folder.")
		}
	case api.AgentToken:
		if c.token.Kind == api.SandboxToken {
			return none, api.Errorf(api.CodeForbidden, "A sandbox token cannot make lasting tokens.")
		}
	case api.SandboxToken:
		if req.TTL == 0 {
			req.TTL = sandboxTime
		}
		if req.TTL > maxSandboxTime {
			return none, api.Errorf(api.CodeInvalid, "A sandbox token lasts at most 7 days.")
		}
	default:
		return none, api.Errorf(api.CodeInvalid, "A token's kind is device, agent or sandbox.")
	}
	if req.TTL < 0 {
		return none, api.Errorf(api.CodeInvalid, "A token cannot end before it starts.")
	}
	info := api.TokenInfo{ID: newID("tok"), Label: label, Kind: req.Kind, Created: now, MadeBy: c.token.ID}
	if req.TTL > 0 {
		end := now.Add(req.TTL)
		info.Expires = &end
	}
	if end := c.token.Expires; end != nil && (info.Expires == nil || info.Expires.After(*end)) {
		info.Expires = end
	}
	grants, err := t.narrow(c, req.Grants)
	if err != nil {
		return none, err
	}
	scoped := c.scoped || len(req.Grants) > 0
	if scoped {
		if info.Grants, err = t.shownGrants(grants); err != nil {
			return none, err
		}
	}
	secret, err := t.addToken(c.user.ID, info, scoped, grants, c.token.ID)
	return api.NewToken{Info: info, Secret: secret}, err
}

func (t *txn) addToken(user string, info api.TokenInfo, scoped bool, grants []grant, parent string) (string, error) {
	secret, hash := newSecret("bon_")
	var expires, from any
	if info.Expires != nil {
		expires = info.Expires.UnixNano()
	}
	if parent != "" {
		from = parent
	}
	if err := t.exec(`INSERT INTO tokens (id, hash, user, label, kind, scoped, created, expires, parent) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		info.ID, hash, user, info.Label, info.Kind, scoped, info.Created.UnixNano(), expires, from); err != nil {
		return "", err
	}
	for _, g := range grants {
		if err := t.exec(`INSERT INTO grants (token, drive, folder, path, write, inside) VALUES (?, ?, ?, ?, ?, ?)`, info.ID, g.drive, g.folder, g.path, g.write, g.inside); err != nil {
			return "", err
		}
	}
	return secret, nil
}

// narrow checks that every grant asked for is inside what the caller has.
func (t *txn) narrow(c caller, asked []api.Grant) ([]grant, error) {
	if len(asked) == 0 {
		return c.grants, nil
	}
	var grants []grant
	used := map[int64]bool{}
	for _, want := range asked {
		d, err := t.drive(c, want.Drive)
		if err != nil {
			return nil, err
		}
		if used[d.n] {
			return nil, api.Errorf(api.CodeInvalid, "A token covers one folder of a drive. Make one token for each folder.")
		}
		used[d.n] = true
		a, err := t.access(c, d.n)
		if err != nil {
			return nil, err
		}
		if want.Write && !a.write {
			return nil, api.Errorf(api.CodeForbidden, "You can only read %s, so a token for it cannot write.", d.name)
		}
		inside := make([]string, len(a.outer))
		for i, o := range a.outer {
			inside[i] = o.folder
		}
		g := grant{drive: d.n, folder: a.folder, path: a.path, write: want.Write}
		if want.Folder != "" {
			p, err := names.Clean(want.Folder)
			if err != nil {
				return nil, err
			}
			n, ok, err := a.tree.find(p)
			if err != nil {
				return nil, err
			}
			if !ok || n.Kind != api.Folder || !a.sees(p) {
				return nil, api.Errorf(api.CodeNotFound, "There is no folder %s in %s.", p, d.name)
			}
			if d.n < 0 && a.folder != n.ID {
				return nil, api.Errorf(api.CodeInvalid, "A token cannot cover one folder of a draft that covers more. Make a draft of the folder with bonito draft new NAME FOLDER, and a token for that draft.")
			}
			if want.FolderID != "" && want.FolderID != n.ID {
				return nil, api.Errorf(api.CodeStale, "This folder changed. Choose it again.")
			}
			if a.folder != "" && a.folder != n.ID {
				inside = append(inside, a.folder)
			}
			g.folder, g.path = n.ID, p
		} else if want.FolderID != "" {
			return nil, api.Errorf(api.CodeInvalid, "A folder ID needs a folder path.")
		}
		g.inside = strings.Join(inside, " ")
		grants = append(grants, g)
	}
	return grants, nil
}

// RevokeToken ends a token and those made with it, which whoever had it may
// hold. A computer that signs out keeps its agents, and nobody ends their own
// sign-in by revoking the computer that let them in.
func (a *Account) RevokeToken(ctx context.Context, id string) (api.Ended, error) {
	return a.revokeToken(ctx, id, nil)
}

func (a *Account) EndsWith(ctx context.Context, id string) (api.Ended, error) {
	return a.revokeToken(ctx, id, api.Errorf(api.CodeInvalid, "Only looking."))
}

// revokeToken takes everything back again when undo is set.
func (a *Account) revokeToken(ctx context.Context, id string, undo error) (ended api.Ended, err error) {
	err = a.change(ctx, func(t *txn, c caller) error {
		var kind api.TokenKind
		ok, err := t.get(`SELECT kind FROM tokens WHERE id = ? AND user = ?`, []any{id, c.user.ID}, &kind)
		if err != nil {
			return err
		}
		if ok && c.person() != nil {
			if ok, err = t.below(id, c.token.ID); err != nil {
				return err
			}
		}
		if !ok {
			return api.Errorf(api.CodeNotFound, "There is no such token.")
		}
		t.onCommit(a.s.hub.accessChanged)
		for _, table := range []string{"invites", "links", "shared", "devices"} { // not to count them
			if err := t.exec(`DELETE FROM `+table+` WHERE expires <= ?`, a.s.now().UnixNano()); err != nil {
				return err
			}
		}
		if id == c.token.ID {
			ended, err = t.endToken(id, kind)
		} else {
			ended, err = t.endBelow(id, c.token.ID)
		}
		if err == nil {
			err = undo
		}
		return err
	})
	if err != nil && !errors.Is(err, undo) {
		return api.Ended{}, err
	}
	return ended, nil
}

// endBelow ends a token and those made with it, but none above or below keep.
func (t *txn) endBelow(id, keep string) (api.Ended, error) {
	var all api.Ended
	var made []string
	if err := t.each(`SELECT id FROM tokens WHERE parent = ?`, []any{id}, func(rows *sql.Rows) (bool, error) {
		var below string
		err := rows.Scan(&below)
		made = append(made, below)
		return true, err
	}); err != nil {
		return all, err
	}
	for _, below := range made {
		if kept, err := t.below(keep, below); err != nil {
			return all, err
		} else if kept {
			continue
		}
		ended, err := t.endBelow(below, keep)
		if err != nil {
			return all, err
		}
		all.Add(ended)
	}
	ended, err := t.endToken(id, api.DeviceToken)
	all.Add(ended)
	return all, err
}

// Users lists everyone on the server, for its admin.
func (a *Account) Users(ctx context.Context) ([]api.User, error) {
	var all []api.User
	err := a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		if err := c.admin(); err != nil {
			return err
		}
		all, err = q.people()
		return err
	})
	return all, err
}

func (c caller) admin() error {
	if err := c.person(); err != nil {
		return err
	}
	if !c.user.Admin {
		return api.Errorf(api.CodeForbidden, "Only the server's admin can do this.")
	}
	return nil
}

// RemoveUser ends all access of a person. What they did stays in the history,
// and the admin takes over the drives that would have no owner left.
func (a *Account) RemoveUser(ctx context.Context, user string) error {
	return a.change(ctx, func(t *txn, c caller) error {
		if err := c.admin(); err != nil {
			return err
		}
		if user == c.user.ID {
			return api.Errorf(api.CodeInvalid, "You cannot remove yourself.")
		}
		n, err := t.run(`DELETE FROM users WHERE id = ?`, user)
		if err != nil {
			return err
		} else if n == 0 {
			return api.Errorf(api.CodeNotFound, "There is no such person on this server.")
		}
		// Retain a removed identity so a later sign-in cannot enroll again or
		// reach another person who was assigned the old local user ID.
		if err := t.exec(`UPDATE meta SET value = '' WHERE key GLOB ? AND value = ?`, managedPrefix+"*", user); err != nil {
			return err
		}
		t.onCommit(a.s.hub.accessChanged)
		var tokens []string
		if err := t.each(`SELECT id FROM tokens WHERE user = ?`, []any{user}, func(rows *sql.Rows) (bool, error) {
			var id string
			err := rows.Scan(&id)
			tokens = append(tokens, id)
			return true, err
		}); err != nil {
			return err
		}
		for _, id := range tokens {
			if _, err := t.endToken(id, api.DeviceToken); err != nil {
				return err
			}
		}
		if err := t.exec(`INSERT INTO members (drive, user, role) SELECT m.drive, ?, 'owner' FROM members m WHERE m.user = ? AND m.role = 'owner'
			AND NOT EXISTS (SELECT 1 FROM members o WHERE o.drive = m.drive AND o.role = 'owner' AND o.user <> m.user)
			ON CONFLICT DO UPDATE SET role = 'owner'`, c.user.ID, user); err != nil {
			return err
		}
		if err := t.exec(`DELETE FROM invites WHERE creator = ?`, user); err != nil {
			return err
		}
		return t.exec(`DELETE FROM members WHERE user = ?`, user)
	})
}

// endToken also ends what was made with the token and works without it.
func (t *txn) endToken(id string, kind api.TokenKind) (ended api.Ended, err error) {
	ending := `WITH RECURSIVE ending (id) AS (SELECT ?1 UNION SELECT t.id FROM tokens t JOIN ending e ON t.parent = e.id) `
	if kind == api.DeviceToken {
		ending = `WITH ending (id) AS (SELECT ?1) `
		// What it made stays below whatever let it in.
		if err := t.exec(`UPDATE tokens SET parent = (SELECT parent FROM tokens WHERE id = ?) WHERE parent = ?`, id, id); err != nil {
			return ended, err
		}
	}
	const theirs = ` IN (SELECT id FROM ending)`
	for _, end := range []struct {
		text  string
		count *int
	}{
		{`DELETE FROM grants WHERE token` + theirs, nil},
		{`DELETE FROM sessions WHERE token` + theirs, nil},
		{`DELETE FROM links WHERE token` + theirs, &ended.SignIns},
		{`UPDATE devices SET state = ` + strconv.Itoa(refused) + ` WHERE state = ` + strconv.Itoa(approved) + ` AND approver` + theirs, &ended.SignIns},
		{`DELETE FROM invites WHERE token` + theirs + ` OR token = '' AND creator = (SELECT user FROM tokens WHERE id = ?1)`, &ended.Invites},
		{`DELETE FROM shared WHERE token` + theirs, &ended.Links},
		{`DELETE FROM uploads WHERE holder` + theirs, nil},
		// What they asked to delete is no longer anyone's wish.
		{`DELETE FROM held WHERE token` + theirs, nil},
	} {
		n, err := t.run(ending+end.text, id)
		if err != nil {
			return ended, err
		}
		if end.count != nil {
			*end.count += int(n)
		}
	}
	n, err := t.run(`DELETE FROM holds WHERE NOT EXISTS (SELECT 1 FROM held h WHERE h.hold = holds.id)`)
	if err != nil {
		return ended, err
	}
	ended.Holds = int(n)
	return ended, t.exec(ending+`DELETE FROM tokens WHERE id`+theirs, id)
}

// lastUsed collects when tokens were used, to write it now and then. The first
// use since the server started is written at once.
type lastUsed struct {
	mu    sync.Mutex
	at    map[string]time.Time
	seen  map[string]bool
	first chan struct{}
}

func (u *lastUsed) mark(token string, now time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.at == nil {
		u.at = map[string]time.Time{}
	}
	u.at[token] = now
	if !u.seen[token] {
		u.seen[token] = true
		select {
		case u.first <- struct{}{}:
		default:
		}
	}
}

func (s *Store) saveLastUsed() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
		case <-s.used.first:
		case <-s.closing:
			return
		}
		s.used.mu.Lock()
		at := s.used.at
		s.used.at = nil
		s.used.mu.Unlock()
		if len(at) == 0 {
			continue
		}
		s.write(bg, func(t *txn) error {
			for token, when := range at {
				if err := t.exec(`UPDATE tokens SET last_used = ? WHERE id = ?`, when.UnixNano(), token); err != nil {
					return err
				}
			}
			return nil
		})
	}
}
