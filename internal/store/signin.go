package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	linkTime    = 5 * time.Minute
	maxLinkTime = 24 * time.Hour

	sessionTime  = 30 * 24 * time.Hour
	sessionSlide = time.Hour // a session is extended at most this often, so that reads stay reads

	deviceTime    = 10 * time.Minute
	maxDevices    = 20
	maxFromOne    = 5 // waiting devices from one address
	maxGuesses    = 10
	userCodeChars = "BCDFGHJKLMNPQRSTVWXZ"
)

const (
	waiting = iota
	approved
	refused
)

func deadLink() error {
	return api.Errorf(api.CodeNotFound, "That sign-in link was used or has expired. Make a new one with bonito open.")
}

func deadInvite() error {
	return api.Errorf(api.CodeNotFound, "That invite was used or has expired. Ask for a new one.")
}

func deadDevice() error {
	return api.Errorf(api.CodeNotFound, "That sign-in has expired or is already finished. Start it again.")
}

// SignInLink makes a code that signs one computer or browser in as this person, once.
func (a *Account) SignInLink(ctx context.Context, ttl time.Duration) (code string, expires time.Time, err error) {
	if ttl <= 0 {
		ttl = linkTime
	}
	err = a.change(ctx, func(t *txn, c caller) error {
		if err := c.person(); err != nil {
			return err
		}
		now := a.s.now()
		if err := t.exec(`DELETE FROM links WHERE expires <= ?`, now.UnixNano()); err != nil {
			return err
		}
		var hash []byte
		code, hash = newSecret("")
		expires = now.Add(min(ttl, maxLinkTime)).UTC()
		return t.exec(`INSERT INTO links (hash, token, expires) VALUES (?, ?, ?)`, hash, c.token.ID, expires.UnixNano())
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return code, expires, nil
}

// RedeemLink spends a sign-in code on a new device token. When user is not
// empty the code must be that person's.
func (s *Store) RedeemLink(ctx context.Context, code, label, user string) (api.NewToken, error) {
	var made api.NewToken
	err := s.write(ctx, func(t *txn) error {
		hash, now := hashSecret(code), s.now()
		by := &Account{s: s}
		if ok, err := t.get(`SELECT token FROM links WHERE hash = ? AND expires > ?`, []any{hash, now.UnixNano()}, &by.token); err != nil {
			return err
		} else if !ok {
			return deadLink()
		}
		c, err := by.caller(t.conn)
		if api.CodeOf(err) == api.CodeUnauthorized {
			return deadLink()
		} else if err != nil {
			return err
		}
		if user != "" && c.user.ID != user {
			return api.Errorf(api.CodeForbidden, "That link signs in as %s, not as you. Sign out first if you want that.", c.user.Name)
		}
		if err := t.exec(`DELETE FROM links WHERE hash = ?`, hash); err != nil {
			return err
		}
		made, err = t.createToken(c, api.TokenRequest{Label: label, Kind: api.DeviceToken}, now.UTC())
		if err != nil {
			return err
		}
		return t.completeSetup(c.user.ID, made.Info.ID)
	})
	if err != nil {
		return api.NewToken{}, err
	}
	return made, nil
}

// NewSession returns the secret a browser keeps for a device token. The token
// must have been made for this session: it ends when the session does.
func (s *Store) NewSession(ctx context.Context, tokenID string) (string, error) {
	secret, hash := newSecret("")
	err := s.write(ctx, func(t *txn) error {
		return t.newSession(tokenID, hash, s.now(), false)
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

func (t *txn) newSession(tokenID string, hash []byte, now time.Time, setup bool) error {
	var over []string
	if err := t.each(`SELECT token FROM sessions WHERE expires <= ?`, []any{now.UnixNano()}, func(rows *sql.Rows) (bool, error) {
		var id string
		err := rows.Scan(&id)
		over = append(over, id)
		return true, err
	}); err != nil {
		return err
	}
	for _, id := range over {
		if _, err := t.endToken(id, api.DeviceToken); err != nil {
			return err
		}
	}
	var owner string
	if ok, err := t.get(`SELECT user FROM tokens WHERE id = ? AND kind = ? AND scoped = 0`, []any{tokenID, api.DeviceToken}, &owner); err != nil {
		return err
	} else if !ok {
		return signedOut()
	}
	if setup {
		if err := t.exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, browserSetupSession, tokenID); err != nil {
			return err
		}
	} else if err := t.completeSetup(owner, tokenID); err != nil {
		return err
	}
	return t.exec(`INSERT INTO sessions (hash, token, expires) VALUES (?, ?, ?)`, hash, tokenID, now.Add(sessionTime).UnixNano())
}

const browserSetupOwner = "browser_setup_owner"
const browserSetupSession = "browser_setup_session"

// An unconfirmed device belongs only to the original server, even when a
// backup or replica keeps every established sign-in. It cannot have made
// anything yet — the first use of its cookie would have completed setup.
const discardBrowserSetup = `
	DELETE FROM sessions WHERE token = (SELECT value FROM meta WHERE key = 'browser_setup_session');
	DELETE FROM tokens WHERE id = (SELECT value FROM meta WHERE key = 'browser_setup_session');
	DELETE FROM meta WHERE key IN ('browser_setup_owner', 'browser_setup_session');
`

const setupRetry = 30 * time.Second
const pendingBrowser = `SELECT users.id FROM users JOIN meta ON users.id = meta.value WHERE meta.key = ? AND users.admin = 1`

func (s *Store) BrowserSetupPending(ctx context.Context) (bool, error) {
	var pending bool
	err := s.read(ctx, func(q *conn) error {
		var owner string
		var err error
		pending, err = q.get(pendingBrowser, []any{browserSetupOwner}, &owner)
		return err
	})
	return pending, err
}

// completeSetup closes the initial owner claim on first cookie use or on
// another successful owner sign-in. A lost response can never leave a second
// working owner session behind.
func (t *txn) completeSetup(owner, confirmed string) error {
	var initial string
	if ok, err := t.get(pendingBrowser, []any{browserSetupOwner}, &initial); err != nil || !ok || initial != owner {
		return err
	}
	if err := t.retireUnconfirmed(confirmed, time.Time{}); err != nil {
		return err
	}
	return t.exec(`DELETE FROM meta WHERE key IN (?, ?)`, browserSetupOwner, browserSetupSession)
}

func (t *txn) retireUnconfirmed(confirmed string, retry time.Time) error {
	var token string
	var created int64
	if ok, err := t.get(`SELECT id, created FROM tokens JOIN meta ON id = value WHERE key = ?`, []any{browserSetupSession}, &token, &created); err != nil || !ok || token == confirmed {
		return err
	}
	if !retry.IsZero() && retry.Before(time.Unix(0, created).Add(setupRetry)) {
		return api.Errorf(api.CodeExists, "Setup just started. If your drive did not open, wait 30 seconds and try the same code again.")
	}
	_, err := t.endToken(token, api.DeviceToken)
	return err
}

// ClaimBrowser issues one provisional cookie after the server verifies the
// code. Only its first authenticated use completes setup. If the response
// never arrives, a retry replaces the unused session after a short delay.
func (s *Store) ClaimBrowser(ctx context.Context, label string) (string, error) {
	secret, hash := newSecret("")
	err := s.write(ctx, func(t *txn) error {
		var owner string
		if ok, err := t.get(pendingBrowser, []any{browserSetupOwner}, &owner); err != nil {
			return err
		} else if !ok {
			return api.Errorf(api.CodeExists, "Setup is complete. Sign in to your drive instead.")
		}
		now := s.now()
		if err := t.retireUnconfirmed("", now); err != nil {
			return err
		}
		token, err := t.addDevice(owner, label, now)
		if err != nil {
			return err
		}
		return t.newSession(token.Info.ID, hash, now, true)
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// SessionAccount finds the account behind a browser's secret and keeps the
// session alive. session labels changes, as for Account.
func (s *Store) SessionAccount(cookie, session string) (*Account, error) {
	a := &Account{s: s, session: session}
	hash, now := hashSecret(cookie), s.now()
	var expires int64
	var provisional bool
	err := s.read(bg, func(q *conn) error {
		if ok, err := q.get(`SELECT token, expires, token IS (SELECT value FROM meta WHERE key = ?) FROM sessions WHERE hash = ? AND expires > ?`, []any{browserSetupSession, hash, now.UnixNano()}, &a.token, &expires, &provisional); err != nil {
			return err
		} else if !ok {
			return signedOut()
		}
		_, err := a.caller(q)
		return err
	})
	if err != nil {
		return nil, err
	}
	if provisional {
		// Recheck the device inside the write transaction in case a retry
		// or a different sign-in just replaced it.
		if err := s.write(bg, func(t *txn) error {
			c, err := a.caller(t.conn)
			if err != nil {
				return err
			}
			return t.completeSetup(c.user.ID, a.token)
		}); err != nil {
			return nil, err
		}
	}
	if end := now.Add(sessionTime); end.Sub(time.Unix(0, expires)) >= s.slide() {
		if err := s.write(bg, func(t *txn) error {
			return t.exec(`UPDATE sessions SET expires = ? WHERE hash = ?`, end.UnixNano(), hash)
		}); err != nil {
			return nil, err
		}
	}
	s.used.mark(a.token, now)
	return a, nil
}

// EndSession signs a browser out: the session and its token end.
func (s *Store) EndSession(ctx context.Context, cookie string) error {
	return s.write(ctx, func(t *txn) error {
		var token string
		if ok, err := t.get(`SELECT token FROM sessions WHERE hash = ?`, []any{hashSecret(cookie)}, &token); err != nil || !ok {
			return err
		}
		t.onCommit(s.hub.accessChanged)
		_, err := t.endToken(token, api.DeviceToken)
		return err
	})
}

func newUserCode() string {
	code := make([]byte, 0, 8)
	var b [1]byte
	for len(code) < cap(code) {
		rand.Read(b[:])
		// Bytes past the last whole run of the alphabet would favor its start.
		if int(b[0]) < 256-256%len(userCodeChars) {
			code = append(code, userCodeChars[int(b[0])%len(userCodeChars)])
		}
	}
	return string(code)
}

// plainCode is a user code as it is stored: however it was typed.
func plainCode(code string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
}

// StartDevice begins the sign-in of a computer that a signed-in person has to approve.
func (s *Store) StartDevice(ctx context.Context, label, address string) (api.DeviceStart, error) {
	label, err := cleanLabel("A device", label)
	if err != nil {
		return api.DeviceStart{}, err
	}
	var start api.DeviceStart
	err = s.write(ctx, func(t *txn) error {
		now := s.now().UTC()
		if err := t.exec(`DELETE FROM devices WHERE expires <= ?`, now.UnixNano()); err != nil {
			return err
		}
		var all, here int
		if _, err := t.get(`SELECT COUNT(*), COUNT(*) FILTER (WHERE address = ?) FROM devices WHERE state = ?`, []any{address, waiting}, &all, &here); err != nil {
			return err
		}
		if all >= maxDevices || here >= maxFromOne {
			return api.Errorf(api.CodeRateLimited, "Too many computers are waiting to sign in. Approve or refuse them, or try again in 10 minutes.")
		}
		secret, hash := newSecret("")
		code := newUserCode()
		start = api.DeviceStart{DeviceCode: secret, UserCode: code[:4] + "-" + code[4:], Expires: now.Add(deviceTime), Interval: 2}
		return t.exec(`INSERT INTO devices (hash, code, label, address, created, expires, state, approver) VALUES (?, ?, ?, ?, ?, ?, ?, '')`,
			hash, code, label, address, now.UnixNano(), start.Expires.UnixNano(), waiting)
	})
	if err != nil {
		return api.DeviceStart{}, err
	}
	return start, nil
}

// pending runs fn on the request a user code stands for, as a person. Wrong
// codes are counted, so that nobody can try them one after another.
func (a *Account) pending(ctx context.Context, userCode string, fn func(t *txn, c caller, d api.DeviceRequest, code string) error) error {
	found := false
	err := a.change(ctx, func(t *txn, c caller) error {
		found = false // it may run again
		if err := c.person(); err != nil {
			return err
		}
		now := a.s.now()
		if err := t.exec(`DELETE FROM guesses WHERE time <= ?`, now.Add(-deviceTime).UnixNano()); err != nil {
			return err
		}
		var guesses int
		if _, err := t.get(`SELECT COUNT(*) FROM guesses WHERE user = ?`, []any{c.user.ID}, &guesses); err != nil {
			return err
		}
		if guesses >= maxGuesses {
			return api.Errorf(api.CodeRateLimited, "Too many wrong codes. Wait 10 minutes, then try again.")
		}
		code := plainCode(userCode)
		var d api.DeviceRequest
		var created, expires int64
		ok, err := t.get(`SELECT label, address, created, expires FROM devices WHERE code = ? AND state = ? AND expires > ?`,
			[]any{code, waiting, now.UnixNano()}, &d.Label, &d.Address, &created, &expires)
		if err != nil {
			return err
		}
		if !ok {
			return t.exec(`INSERT INTO guesses (user, time) VALUES (?, ?)`, c.user.ID, now.UnixNano())
		}
		found = true
		d.Created, d.Expires = time.Unix(0, created).UTC(), time.Unix(0, expires).UTC()
		return fn(t, c, d, code)
	})
	if err == nil && !found {
		err = api.Errorf(api.CodeNotFound, "No computer is waiting with that code. Check it, or start the sign-in again.")
	}
	return err
}

// Device describes a computer that waits for approval.
func (a *Account) Device(ctx context.Context, userCode string) (api.DeviceRequest, error) {
	var found api.DeviceRequest
	err := a.pending(ctx, userCode, func(_ *txn, _ caller, d api.DeviceRequest, _ string) error {
		found = d
		return nil
	})
	return found, err
}

// DecideDevice lets a waiting computer in as this person, or turns it away.
func (a *Account) DecideDevice(ctx context.Context, userCode string, approve bool) error {
	return a.pending(ctx, userCode, func(t *txn, c caller, _ api.DeviceRequest, code string) error {
		state := refused
		if approve {
			state = approved
		}
		return t.exec(`UPDATE devices SET state = ?, approver = ? WHERE code = ?`, state, c.token.ID, code)
	})
}

// PollDevice hands over the token of an approved sign-in, once.
func (s *Store) PollDevice(ctx context.Context, deviceCode string) (api.NewToken, error) {
	hash := hashSecret(deviceCode)
	find := func(q *conn) (state int, label, approver string, err error) {
		ok, err := q.get(`SELECT state, label, approver FROM devices WHERE hash = ? AND expires > ?`, []any{hash, s.now().UnixNano()}, &state, &label, &approver)
		switch {
		case err != nil:
		case !ok:
			err = deadDevice()
		case state == waiting:
			err = api.Errorf(api.CodeUnavailable, "Waiting for someone to approve this computer.")
		}
		return state, label, approver, err
	}
	// Most questions come too early, and those only read.
	if err := s.read(ctx, func(q *conn) error {
		_, _, _, err := find(q)
		return err
	}); err != nil {
		return api.NewToken{}, err
	}
	var made api.NewToken
	turnedAway := false
	err := s.write(ctx, func(t *txn) error {
		turnedAway = false
		state, label, approver, err := find(t.conn)
		if err != nil {
			return err
		}
		if err := t.exec(`DELETE FROM devices WHERE hash = ?`, hash); err != nil {
			return err
		}
		by := &Account{s: s, token: approver}
		c, err := by.caller(t.conn)
		if state == refused || api.CodeOf(err) == api.CodeUnauthorized {
			turnedAway = true
			return nil
		} else if err != nil {
			return err
		}
		made, err = t.createToken(c, api.TokenRequest{Label: label, Kind: api.DeviceToken}, s.now().UTC())
		if err != nil {
			return err
		}
		return t.completeSetup(c.user.ID, made.Info.ID)
	})
	if err == nil && turnedAway {
		err = api.Errorf(api.CodeForbidden, "The sign-in was refused. Start it again if that was a mistake.")
	}
	if err != nil {
		return api.NewToken{}, err
	}
	return made, nil
}

type invited struct {
	drive   driveRow
	role    api.Role
	creator string
}

// invite finds a code that still works: whoever made it must still own the drive.
func (q *conn) invite(code string, now time.Time) (invited, error) {
	var i invited
	ok, err := q.get(`SELECT d.n, d.id, d.name, i.role, u.name FROM invites i
		JOIN drives d ON d.n = i.drive AND d.deleted IS NULL
		JOIN members m ON m.drive = i.drive AND m.user = i.creator AND m.role = 'owner'
		JOIN users u ON u.id = i.creator
		WHERE i.hash = ? AND i.user = '' AND i.expires > ?`,
		[]any{hashSecret(code), now.UnixNano()}, &i.drive.n, &i.drive.id, &i.drive.name, &i.role, &i.creator)
	if err == nil && !ok {
		err = deadInvite()
	}
	return i, err
}

// PreviewInvite says what an invite offers, without spending it.
func (s *Store) PreviewInvite(ctx context.Context, code string) (api.InvitePreview, error) {
	var p api.InvitePreview
	err := s.read(ctx, func(q *conn) error {
		i, err := q.invite(code, s.now())
		if err != nil {
			return err
		}
		p = api.InvitePreview{Drive: i.drive.name, Role: i.role, By: i.creator, Server: s.opt.Name}
		return nil
	})
	return p, err
}

var rank = map[api.Role]int{api.Viewer: 1, api.Editor: 2, api.Owner: 3}

// Join spends an invite. With as it adds that person, and makes a device token
// only when label names the computer that needs one. Without as it makes a
// person called name and their first token.
func (s *Store) Join(ctx context.Context, code string, as *Account, name, label string) (api.DriveInfo, api.NewToken, error) {
	var info api.DriveInfo
	var made api.NewToken
	err := s.write(ctx, func(t *txn) error {
		now := s.now()
		i, err := t.invite(code, now)
		if err != nil {
			return err
		}
		var c caller
		if as != nil {
			if c, err = as.caller(t.conn); err != nil {
				return err
			}
			if err = c.person(); err != nil {
				return err
			}
		} else {
			if err = t.freeName(name); err != nil {
				return err
			}
			if c.user, err = t.addUser(name, false, now); err != nil {
				return err
			}
			c.token.Kind = api.DeviceToken
		}
		has, err := t.role(i.drive.n, c.user.ID)
		if err != nil {
			return err
		}
		if rank[i.role] > rank[has] {
			if err := t.exec(`INSERT INTO members (drive, user, role) VALUES (?, ?, ?) ON CONFLICT DO UPDATE SET role = excluded.role`, i.drive.n, c.user.ID, i.role); err != nil {
				return err
			}
			t.onCommit(s.hub.accessChanged)
		}
		if err := t.exec(`DELETE FROM invites WHERE hash = ?`, hashSecret(code)); err != nil {
			return err
		}
		switch {
		case as == nil:
			made, err = t.addDevice(c.user.ID, label, now)
		case label != "":
			made, err = t.createToken(c, api.TokenRequest{Label: label, Kind: api.DeviceToken}, now.UTC())
		}
		if err != nil {
			return err
		}
		a, err := t.access(c, i.drive.n)
		info = a.info(s, i.drive.id)
		return err
	})
	if err != nil {
		return api.DriveInfo{}, api.NewToken{}, err
	}
	return info, made, nil
}
