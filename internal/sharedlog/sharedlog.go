// Package sharedlog keeps the order of all changes to a database that several
// computers share. Round n is the object log/n, which only one of them can
// create. Each computer has the whole database and applies the rounds in order.
package sharedlog

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
)

var (
	// ErrTaken says that another computer wrote this round first.
	ErrTaken = errors.New("another computer was first")
	// ErrUnknown says that the round may have been written. Until Read settles
	// that, the caller must neither keep nor give up the change.
	ErrUnknown = errors.New("nobody knows yet whether the change was saved")
	// ErrCompacted says that the round is too old to be there. Begin again
	// from a snapshot.
	ErrCompacted = errors.New("the change is too old to be read")
	// ErrNewer says that a newer version of Bonito wrote the data.
	ErrNewer = errors.New("a newer version of Bonito uses this storage")
	// ErrDamaged says that something in the storage cannot be used. After
	// Restore returns it, Latest finds an older snapshot if there is one.
	ErrDamaged = errors.New("data in the shared storage is damaged")
	// ErrTooLarge says that a round changes more than MaxRound. Nothing was sent.
	ErrTooLarge = errors.New("the change is too large")
)

// MaxRound is how many bytes of pages a round can have, since every computer
// holds them in memory. The largest commit, of 1,000 files with 64 KiB each,
// has about 64 MiB. Only a change of the tables in a large database comes near.
const MaxRound = 256 << 20

// WayOut is what a person can do about a round that is damaged.
const WayOut = "If another computer shares these drives, keep Bonito running there for about an hour. If it has the change, it puts a whole copy into the storage, and this computer goes on by itself. If none has it, run bonito cloud disconnect here, which keeps the files of this computer, and connect to an empty storage"

// Page is one page of the database.
type Page struct {
	No   uint32
	Data []byte
}

// Round is what one transaction changed.
type Round struct {
	Seq      int64 // the first is 1
	Writer   string
	Nonce    string // unique to this attempt, to recognise it after a lost answer
	Schema   int    // migrations of the database after the round
	Time     time.Time
	PageSize int
	Pages    uint32 // size of the database after the round
	Changed  []Page
}

// Snapshot is the whole database as round Seq left it.
type Snapshot struct {
	Seq      int64
	Schema   int
	PageSize int
	Pages    uint32
	Time     time.Time
	Name     string // where it is
	// Wanted is the first round above Seq that some computer found damaged, or 0.
	// One that has it should save a snapshot. Only Latest sets it.
	Wanted int64
}

type Options struct {
	Now func() time.Time
	Log *slog.Logger
	// Keep is how long rounds stay after a snapshot has them; 7 days.
	Keep time.Duration
}

// Shared is the log. Implementations are safe for concurrent use.
type Shared interface {
	// ID names this shared data. It never changes.
	ID() string
	// Append writes a round. It returns nil once the round is there, else
	// ErrTaken, ErrUnknown or an error that means that it is not there, as
	// ErrTooLarge does.
	Append(ctx context.Context, r Round) error
	// Read returns fs.ErrNotExist for a round that nobody has written yet.
	Read(ctx context.Context, seq int64) (Round, error)
	// Latest returns fs.ErrNotExist when there is no snapshot.
	Latest(ctx context.Context) (Snapshot, error)
	// Restore writes a snapshot as a new database file.
	Restore(ctx context.Context, s Snapshot, file string) error
	// Save uploads the database in file, which nobody changes meanwhile.
	Save(ctx context.Context, s Snapshot, file string) error
	// Compact removes what no computer needs any more.
	Compact(ctx context.Context) error
	// Objects is the bucket, for the blocks of large files.
	Objects() remote.Objects
}
