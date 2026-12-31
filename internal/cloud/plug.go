package cloud

import (
	"context"

	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
	"github.com/bonito-labs/drive/internal/store"
)

// ErrRefused says that the storage answered and does not take the key.
var ErrRefused = remote.ErrRefused

// What the parts of the shared mode are called through. Tests replace them.
var (
	// OpenObjects opens the bucket that the settings lead to, without the
	// network. In every later call a key that does not work gives ErrRefused, and
	// storage that cannot be reached remote.ErrUnavailable.
	OpenObjects = func(ctx context.Context, s Settings) (remote.Objects, error) {
		c := remote.Config{URL: s.Address, Key: s.Key}
		if s.S3() {
			c = remote.Config{Address: s.Address, AccessKey: s.KeyID, SecretKey: s.Key}
		}
		return remote.Open(ctx, c)
	}

	// CheckObjects runs when a person connects a computer or enters a key. It
	// makes the bucket if there is none, and refuses storage that does not keep
	// what remote.Objects promises.
	CheckObjects = remote.Check

	// OpenLog opens the log in a bucket, and begins one in an empty bucket.
	OpenLog = func(ctx context.Context, o remote.Objects, opt sharedlog.Options) (sharedlog.Shared, error) {
		l, err := sharedlog.Open(ctx, o, opt)
		if err != nil {
			return nil, err // a nil *Log in a Shared would not be nil
		}
		return l, nil
	}
)

// Fill brings a data folder and the shared data together. An empty log gets
// what the folder has, large files first. An empty folder gets the newest
// snapshot and the changes since. Its large files stay in the storage until
// someone reads them.
//
// Cut short, it goes on when it is called again. Whether the folder is shared
// is decided by the first round in the log and not by what Fill returns: until
// that is there, the store can still be used without the log, and after it only
// with it, even if the first snapshot is still to come.
func Fill(dir string, opt store.Options) error {
	s, err := store.Open(dir, opt)
	if err != nil {
		return err
	}
	return s.Close()
}
