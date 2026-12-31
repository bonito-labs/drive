package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// migrations bring a database from any earlier version to this one. Those that
// landed are frozen, which TestLandedMigrations holds to: append.
//
// changes is both the log and every version of every entry. A row is the state
// of an entry from seq until the commit in until; the current one lasts forever.
// Rows that a later op of the same commit replaced have until = seq.
//
// latest is the last commit that changed something below a folder, at any depth.
// jumped is the seq that a restore or take-over gave a drive without a commit.
// bytes of a drive is the size of the blocks in uses, each counted once. contents
// lists the blocks of files that have several; the cid of one block is its hash.
// A new file costs a random place in one index only, the hashes of blocks.
//
// A draft is a drive with a negative n and a row in drafts. Up to seq it is its
// parent, and synced is the seq of the parent that it holds. drafted has the
// entries that someone changed in it since a seq, and conflicts those that could not be
// merged with what the parent did after the rev base.
//
// named has the object of each large block when several computers share the data,
// and dropped the objects that nothing uses any more and that can be deleted.
//
// token of an invite is the one that made it, or empty when it is older than that.
var migrations = []string{`
CREATE TABLE meta (key TEXT PRIMARY KEY, value BLOB NOT NULL) WITHOUT ROWID;
INSERT INTO meta (key, value) VALUES ('epoch', lower(hex(randomblob(8))));
CREATE TABLE users (
	id TEXT PRIMARY KEY, name TEXT NOT NULL, admin INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE tokens (
	id TEXT PRIMARY KEY, hash BLOB NOT NULL UNIQUE, user TEXT NOT NULL, label TEXT NOT NULL, kind TEXT NOT NULL,
	scoped INTEGER NOT NULL, created INTEGER NOT NULL, expires INTEGER, last_used INTEGER, parent TEXT
) WITHOUT ROWID;
CREATE INDEX tokens_user ON tokens (user);
CREATE INDEX tokens_parent ON tokens (parent);
CREATE TABLE grants (
	token TEXT NOT NULL, drive INTEGER NOT NULL, folder TEXT NOT NULL, path TEXT NOT NULL, write INTEGER NOT NULL,
	inside TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (token, drive)
) WITHOUT ROWID;
CREATE TABLE drives (
	n INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, name TEXT NOT NULL, seq INTEGER NOT NULL DEFAULT 0,
	created INTEGER NOT NULL, deleted INTEGER,
	bytes INTEGER NOT NULL DEFAULT 0, quota INTEGER NOT NULL DEFAULT 0, jumped INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE members (
	drive INTEGER NOT NULL, user TEXT NOT NULL, role TEXT NOT NULL, PRIMARY KEY (drive, user)
) WITHOUT ROWID;
CREATE INDEX members_user ON members (user);
CREATE TABLE invites (
	id TEXT PRIMARY KEY, hash BLOB NOT NULL UNIQUE, drive INTEGER NOT NULL, role TEXT NOT NULL, user TEXT NOT NULL DEFAULT '',
	creator TEXT NOT NULL, created INTEGER NOT NULL, expires INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE links (hash BLOB PRIMARY KEY, token TEXT NOT NULL, expires INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE shared (
	id TEXT PRIMARY KEY, hash BLOB NOT NULL UNIQUE, drive INTEGER NOT NULL, token TEXT NOT NULL,
	entry TEXT NOT NULL, rev INTEGER NOT NULL, name TEXT NOT NULL, actor BLOB NOT NULL,
	created INTEGER NOT NULL, expires INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX shared_token ON shared (token);
CREATE INDEX shared_drive ON shared (drive);
CREATE INDEX shared_expires ON shared (expires);
CREATE TABLE sessions (hash BLOB PRIMARY KEY, token TEXT NOT NULL, expires INTEGER NOT NULL) WITHOUT ROWID;
CREATE INDEX sessions_token ON sessions (token);
CREATE TABLE devices (
	hash BLOB PRIMARY KEY, code TEXT NOT NULL UNIQUE, label TEXT NOT NULL, address TEXT NOT NULL,
	created INTEGER NOT NULL, expires INTEGER NOT NULL, state INTEGER NOT NULL, approver TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE guesses (user TEXT NOT NULL, time INTEGER NOT NULL);
CREATE INDEX guesses_user ON guesses (user);

CREATE TABLE commits (
	drive INTEGER NOT NULL, seq INTEGER NOT NULL, time INTEGER NOT NULL,
	user TEXT NOT NULL, name TEXT NOT NULL, label TEXT NOT NULL, kind TEXT NOT NULL, session TEXT NOT NULL, message TEXT NOT NULL,
	reads BLOB, undoes BLOB, accepted BLOB,
	PRIMARY KEY (drive, seq)
) WITHOUT ROWID;
CREATE INDEX commits_user ON commits (drive, user, seq);
CREATE INDEX commits_session ON commits (drive, session, seq) WHERE session <> '';
CREATE TABLE changes (
	drive INTEGER NOT NULL, seq INTEGER NOT NULL, n INTEGER NOT NULL, op TEXT NOT NULL,
	id TEXT NOT NULL, parent TEXT NOT NULL, name TEXT NOT NULL, fold TEXT NOT NULL, kind TEXT NOT NULL,
	size INTEGER NOT NULL, cid BLOB, exec INTEGER NOT NULL, mtime INTEGER NOT NULL, deleted INTEGER NOT NULL, copy_of TEXT NOT NULL,
	path TEXT NOT NULL, was TEXT NOT NULL, prev INTEGER NOT NULL, until INTEGER NOT NULL,
	PRIMARY KEY (drive, seq, n)
) WITHOUT ROWID;
CREATE UNIQUE INDEX changes_now ON changes (drive, id) WHERE until = 9223372036854775807;
CREATE UNIQUE INDEX changes_fold ON changes (drive, parent, fold) WHERE until = 9223372036854775807 AND deleted = 0;
CREATE TABLE latest (drive INTEGER NOT NULL, folder TEXT NOT NULL, seq INTEGER NOT NULL, PRIMARY KEY (drive, folder)) WITHOUT ROWID;
CREATE INDEX changes_name ON changes (drive, parent, name) WHERE until = 9223372036854775807 AND deleted = 0;
CREATE INDEX changes_trash ON changes (drive, path, id) WHERE until = 9223372036854775807 AND deleted = 1;
CREATE INDEX changes_id ON changes (drive, id, seq);
CREATE INDEX changes_then ON changes (drive, parent, name, seq);
CREATE INDEX changes_fold_then ON changes (drive, parent, fold, seq) WHERE until < 9223372036854775807 AND deleted = 0;
CREATE INDEX changes_trash_then ON changes (drive, path, id) WHERE until < 9223372036854775807 AND deleted = 1;
CREATE TABLE drafts (
	n INTEGER PRIMARY KEY, parent INTEGER NOT NULL, seq INTEGER NOT NULL, folder TEXT NOT NULL, path TEXT NOT NULL,
	creator BLOB NOT NULL, changed INTEGER NOT NULL, synced INTEGER NOT NULL
);
CREATE INDEX drafts_parent ON drafts (parent);
CREATE TABLE drafted (drive INTEGER NOT NULL, id TEXT NOT NULL, since INTEGER NOT NULL, PRIMARY KEY (drive, id)) WITHOUT ROWID;
CREATE TABLE conflicts (
	drive INTEGER NOT NULL, id TEXT NOT NULL, copy TEXT NOT NULL, base INTEGER NOT NULL, reason TEXT NOT NULL, PRIMARY KEY (drive, id)
) WITHOUT ROWID;
CREATE TABLE keys (
	drive INTEGER NOT NULL, token TEXT NOT NULL, key TEXT NOT NULL, hash BLOB NOT NULL, result BLOB NOT NULL,
	refused INTEGER NOT NULL, time INTEGER NOT NULL, PRIMARY KEY (drive, token, key)
) WITHOUT ROWID;
CREATE INDEX keys_time ON keys (time);

CREATE TABLE deletes (token TEXT NOT NULL, drive INTEGER NOT NULL, time INTEGER NOT NULL, files INTEGER NOT NULL);
CREATE INDEX deletes_token ON deletes (token, drive);
CREATE TABLE holds (
	id TEXT PRIMARY KEY, drive INTEGER NOT NULL, token TEXT NOT NULL, actor BLOB NOT NULL, message TEXT NOT NULL,
	files INTEGER NOT NULL, paths BLOB NOT NULL, commits INTEGER NOT NULL, created INTEGER NOT NULL,
	bytes INTEGER NOT NULL DEFAULT 0, UNIQUE (drive, token)
) WITHOUT ROWID;
CREATE TABLE held (
	hold TEXT NOT NULL, n INTEGER NOT NULL, drive INTEGER NOT NULL, token TEXT NOT NULL, key TEXT NOT NULL,
	hash BLOB NOT NULL, actor BLOB NOT NULL, request BLOB NOT NULL, ops BLOB NOT NULL, same INTEGER NOT NULL, PRIMARY KEY (hold, n)
) WITHOUT ROWID;
CREATE UNIQUE INDEX held_key ON held (drive, token, key);
CREATE TABLE held_files (hold TEXT NOT NULL, id TEXT NOT NULL, drive INTEGER NOT NULL, PRIMARY KEY (hold, id)) WITHOUT ROWID;

CREATE TABLE contents (cid BLOB PRIMARY KEY, size INTEGER NOT NULL, blocks BLOB NOT NULL);
CREATE TABLE blocks (n INTEGER PRIMARY KEY AUTOINCREMENT, hash BLOB NOT NULL UNIQUE, size INTEGER NOT NULL);
CREATE TABLE small (block INTEGER PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE uses (
	block INTEGER NOT NULL, drive INTEGER NOT NULL, id TEXT NOT NULL, PRIMARY KEY (block, drive, id)
) WITHOUT ROWID;
CREATE INDEX uses_drive ON uses (drive);
CREATE TABLE lost (hash BLOB PRIMARY KEY) WITHOUT ROWID;
CREATE TABLE added (user TEXT NOT NULL, hour INTEGER NOT NULL, bytes INTEGER NOT NULL, PRIMARY KEY (user, hour)) WITHOUT ROWID;
CREATE TABLE uploads (
	hash BLOB NOT NULL, drive INTEGER NOT NULL, holder TEXT NOT NULL, time INTEGER NOT NULL, PRIMARY KEY (hash, drive, holder)
) WITHOUT ROWID;
CREATE INDEX uploads_time ON uploads (time);
CREATE INDEX uploads_holder ON uploads (holder);
`, `
ALTER TABLE commits ADD COLUMN past BLOB;
`, `
ALTER TABLE drives ADD COLUMN rules BLOB;
CREATE TABLE holds_new (
	id TEXT PRIMARY KEY, drive INTEGER NOT NULL, token TEXT NOT NULL, actor BLOB NOT NULL, message TEXT NOT NULL,
	files INTEGER NOT NULL, paths BLOB NOT NULL, commits INTEGER NOT NULL, created INTEGER NOT NULL,
	bytes INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT 'deletes', rule BLOB
) WITHOUT ROWID;
INSERT INTO holds_new (id, drive, token, actor, message, files, paths, commits, created, bytes)
	SELECT id, drive, token, actor, message, files, paths, commits, created, bytes FROM holds;
DROP TABLE holds;
ALTER TABLE holds_new RENAME TO holds;
CREATE UNIQUE INDEX holds_deletes ON holds (drive, token) WHERE reason = 'deletes';
CREATE INDEX holds_drive ON holds (drive);
`, `
ALTER TABLE invites ADD COLUMN token TEXT NOT NULL DEFAULT '';
`, `
ALTER TABLE holds ADD COLUMN closed INTEGER NOT NULL DEFAULT 0;
DROP INDEX holds_deletes;
CREATE UNIQUE INDEX holds_deletes ON holds (drive, token) WHERE reason = 'deletes' AND closed = 0;
`, `
DELETE FROM shared WHERE token NOT IN (SELECT id FROM tokens WHERE kind = 'device');
`, `
ALTER TABLE members ADD COLUMN looked INTEGER;
`, `
CREATE TABLE named (block INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);
CREATE TABLE dropped (name TEXT PRIMARY KEY, time INTEGER NOT NULL) WITHOUT ROWID;
`}

// frozen refuses data that has other tables than its version says: builds from
// before the first release changed the first version in place.
func frozen(q *conn) error {
	var version int
	if _, err := q.get("PRAGMA user_version", nil, &version); err != nil || version == 0 || version > len(migrations) {
		return err
	}
	want, err := schemaOf(version)
	if err != nil {
		return err
	}
	if got, err := q.schema(); err != nil || got == want {
		return err
	}
	return errors.New("this data was made by a test build of Bonito from before the first release, and this version cannot read it. Nothing was changed. To keep the files, start the build that made it, take them out with its bonito export or from its mounted folder, and put them into a new server")
}

var schemas sync.Map // by version

func schemaOf(version int) (string, error) {
	if text, ok := schemas.Load(version); ok {
		return text.(string), nil
	}
	var text string
	err := onDatabase(bg, "file::memory:", func(q *conn) error {
		for _, migration := range migrations[:version] {
			if _, err := q.c.ExecContext(bg, migration); err != nil {
				return err
			}
		}
		var err error
		text, err = q.schema()
		return err
	})
	if err == nil {
		schemas.Store(version, text)
	}
	return text, err
}

// schema names every table with its columns and every index. The text that made
// them may differ between versions of SQLite.
func (q *conn) schema() (string, error) {
	var all strings.Builder
	err := q.each(`SELECT m.type, m.name, COALESCE(c.name, ''), COALESCE(c.type, '') FROM sqlite_schema m LEFT JOIN pragma_table_xinfo(m.name) c ORDER BY m.name, c.name`, nil, func(rows *sql.Rows) (bool, error) {
		var kind, name, column, of string
		err := rows.Scan(&kind, &name, &column, &of)
		fmt.Fprintln(&all, kind, name, column, of)
		return true, err
	})
	return all.String(), err
}

// ErrOtherVersion is from Attach. Open upgrades older data.
var ErrOtherVersion = errors.New("this data belongs to another version of Bonito. Start its server with this version once, then try again")

// current refuses data that another version of Bonito has to upgrade or read.
func current(q *conn, newest int) error {
	var version int
	if _, err := q.get("PRAGMA user_version", nil, &version); err != nil {
		return err
	}
	if version != newest {
		return ErrOtherVersion
	}
	return frozen(q)
}

func migrate(q *conn) error {
	var version int
	if _, err := q.get("PRAGMA user_version", nil, &version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("this data was written by a newer Bonito. Update Bonito on this machine, then start it again")
	}
	if err := frozen(q); err != nil {
		return err
	}
	for ; version < len(migrations); version++ {
		text := fmt.Sprintf("BEGIN IMMEDIATE; %s; PRAGMA user_version = %d; COMMIT;", migrations[version], version+1)
		if _, err := q.c.ExecContext(bg, text); err != nil {
			q.c.ExecContext(bg, "ROLLBACK")
			return fmt.Errorf("cannot upgrade the database to version %d: %w", version+1, err)
		}
	}
	return nil
}
