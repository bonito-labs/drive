package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/url"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

var _ api.Links = (*Drive)(nil)

// linkable is the version a link may give now. Unlike a manifest, it needs the
// file to be there also for an earlier version.
func (a access) linkable(id string, rev int64) (node, error) {
	_, died, err := a.tree.last(id)
	if err == nil && died != 0 {
		err = notFound()
	}
	if err != nil {
		return node{}, err
	}
	n, err := a.revision(id, rev)
	if err == nil && n.Kind != api.File {
		err = api.Errorf(api.CodeInvalid, "%s is a folder. A link gives one file.", n.Path)
	}
	return n, err
}

// CreateLink makes a link. Its URL is only the path: the server puts its address
// in front.
func (d *Drive) CreateLink(ctx context.Context, req api.LinkRequest) (api.Link, error) {
	life, err := req.Life()
	if err != nil {
		return api.Link{}, err
	}
	if req.Path != "" {
		if req.Path, err = names.Clean(req.Path); err != nil {
			return api.Link{}, err
		}
	} else if req.ID == "" {
		return api.Link{}, api.Errorf(api.CodeInvalid, "Name the file by id or by path.")
	}
	var link api.Link
	err = d.s.write(ctx, func(t *txn) error {
		a, err := d.access(t.conn)
		if err != nil {
			return err
		}
		c, err := d.by.caller(t.conn)
		if err != nil {
			return err
		}
		id := req.ID
		if id == "" {
			n, ok, err := a.tree.find(req.Path)
			if err != nil {
				return err
			}
			if !ok || !a.sees(req.Path) {
				return notFound()
			}
			id = n.ID
		}
		n, err := a.linkable(id, req.Rev)
		if err != nil {
			return err
		}
		if k := a.actor.Kind; k == api.AgentToken || k == api.SandboxToken {
			return api.Errorf(api.CodeForbidden, "A link lets anyone read a file without a token, so only a person can make one. Ask them to run bonito link, or to make it in the console.")
		}
		if req.ID != "" && req.Path != "" && req.Path != n.Path {
			return api.Errorf(api.CodeStale, "%s is now at %s. Look at it again.", req.Path, n.Path)
		}
		now := d.s.now().UTC()
		var live int
		if _, err := t.get(`SELECT COUNT(*) FROM shared WHERE token = ? AND expires > ?`, []any{c.token.ID, now.UnixNano()}, &live); err != nil {
			return err
		}
		if live >= api.MaxLinks {
			return api.Errorf(api.CodeInvalid, "This access has %d links already. Revoke some with bonito link revoke, or wait for them to end.", live)
		}
		expires := now.Add(life)
		if end := c.token.Expires; end != nil && expires.After(*end) {
			expires = *end
		}
		actor, err := json.Marshal(a.actor)
		if err != nil {
			return err
		}
		secret, hash := newSecret("")
		link = api.Link{ID: api.LinkID(secret), Drive: d.id, Entry: id, Path: n.Path, Rev: req.Rev, Created: now, Expires: expires, By: a.actor,
			URL: "/l/" + secret + "/" + url.PathEscape(n.Name)}
		return t.exec(`INSERT INTO shared (id, hash, drive, token, entry, rev, name, actor, created, expires) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			link.ID, hash, d.n, c.token.ID, id, req.Rev, n.Name, actor, now.UnixNano(), expires.UnixNano())
	})
	if err != nil {
		return api.Link{}, err
	}
	return link, nil
}

// mayRevoke reports whether the caller sees a link that a token made.
func (q *conn) mayRevoke(a access, caller, token string) (bool, error) {
	if a.decides() {
		return true, nil
	}
	return q.below(token, caller)
}

// ofDrive picks the links of a drive and of its drafts.
const ofDrive = `drive IN (SELECT ?1 UNION SELECT n FROM drafts WHERE parent = ?1)`

// linkDrive opens the drive that a link is of, which is a, or a draft of it that
// the caller may see. draft is the id of a draft.
func (q *conn) linkDrive(c caller, a access, n, of int64) (in access, draft string, err error) {
	if of == n {
		return a, "", nil
	}
	if in, err = q.access(c, of); err != nil {
		return in, "", err
	}
	_, err = q.get(`SELECT id FROM drives WHERE n = ?`, []any{of}, &draft)
	return in, draft, err
}

func (d *Drive) Links(ctx context.Context) ([]api.Link, error) {
	links := []api.Link{}
	err := d.view(ctx, func(a access) error {
		q := a.tree.q
		c, err := d.by.caller(q)
		if err != nil {
			return err
		}
		type row struct {
			api.Link
			drive            int64
			token            string
			actor            []byte
			created, expires int64
		}
		var all []row
		if err := q.each(`SELECT id, drive, token, entry, rev, actor, created, expires FROM shared WHERE `+ofDrive+` AND expires > ?2 ORDER BY created, id`,
			[]any{d.n, d.s.now().UnixNano()}, func(rows *sql.Rows) (bool, error) {
				var r row
				err := rows.Scan(&r.ID, &r.drive, &r.token, &r.Entry, &r.Rev, &r.actor, &r.created, &r.expires)
				all = append(all, r)
				return true, err
			}); err != nil {
			return err
		}
		links = links[:0]
		for _, r := range all {
			if ok, err := q.mayRevoke(a, a.holder, r.token); err != nil {
				return err
			} else if !ok {
				continue
			}
			in, of, err := q.linkDrive(c, a, d.n, r.drive)
			if api.CodeOf(err) == api.CodeNotFound {
				continue
			} else if err != nil {
				return err
			}
			if of == "" {
				of = d.id
			}
			p, died, err := in.tree.last(r.Entry)
			if err != nil {
				return err
			}
			if ok, err := in.has(r.Entry, p, died); err != nil {
				return err
			} else if ok {
				r.Path = p
			}
			r.Drive, r.Created, r.Expires = of, time.Unix(0, r.created).UTC(), time.Unix(0, r.expires).UTC()
			if err := json.Unmarshal(r.actor, &r.By); err != nil {
				return err
			}
			links = append(links, r.Link)
		}
		return nil
	})
	return links, err
}

func (d *Drive) RevokeLink(ctx context.Context, id string) error {
	return d.s.write(ctx, func(t *txn) error {
		a, err := d.access(t.conn)
		if err != nil {
			return err
		}
		var token string
		var of int64
		ok, err := t.get(`SELECT token, drive FROM shared WHERE `+ofDrive+` AND id = ?2`, []any{d.n, id}, &token, &of)
		if err == nil && ok {
			ok, err = t.mayRevoke(a, a.holder, token)
		}
		if err == nil && ok {
			var c caller
			if c, err = d.by.caller(t.conn); err == nil {
				_, _, err = t.linkDrive(c, a, d.n, of)
				if api.CodeOf(err) == api.CodeNotFound {
					ok, err = false, nil
				}
			}
		}
		if err != nil {
			return err
		}
		if !ok {
			return api.Errorf(api.CodeNotFound, "There is no such link here. bonito link list shows them.")
		}
		return t.exec(`DELETE FROM shared WHERE id = ?`, id)
	})
}

// Linked is the file behind a link, read as the token that made it may now. Every
// block asks again, so a download stops soon after the link ends.
type Linked struct {
	*Drive
	Name string // as it was when the link was made: a later name is not for the holder to learn
	Rev  int64  // 0 means the current version
	File api.Manifest
	hash []byte
}

// Linked finds the file a secret leads to. Any *api.Error means the link does not work.
func (s *Store) Linked(ctx context.Context, secret string) (*Linked, error) {
	l := &Linked{hash: hashSecret(secret)}
	return l, l.check(ctx, s)
}

func (l *Linked) check(ctx context.Context, s *Store) error {
	return s.read(ctx, func(q *conn) error {
		var drive, expires int64
		var token, entry string
		if ok, err := q.get(`SELECT drive, token, entry, rev, name, expires FROM shared WHERE hash = ?`, []any{l.hash}, &drive, &token, &entry, &l.Rev, &l.Name, &expires); err != nil {
			return err
		} else if !ok || s.now().UnixNano() >= expires {
			return notFound()
		}
		d := &Drive{s: s, by: &Account{s: s, token: token}, n: drive}
		a, err := d.access(q)
		if err != nil {
			return err
		}
		n, err := a.linkable(entry, l.Rev)
		if err != nil || l.Drive != nil {
			return err
		}
		n.CopyOf = "" // whoever opens a link sees this file only
		l.Drive, l.File.Entry = d, n.Entry
		l.File.Blocks, err = q.blocksOf(n.CID)
		return err
	})
}

func (l *Linked) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if err := l.check(ctx, l.s); err != nil {
		return nil, err
	}
	return l.Drive.ReadBlock(ctx, hash, offset, length)
}
