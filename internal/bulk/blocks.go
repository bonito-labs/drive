package bulk

import (
	"context"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// knownBlocks remembers recent confirmations for one Send. A long import
// must not keep a hash for every block it has ever encountered.
type knownBlocks map[string]time.Time

func (k knownBlocks) recent(hash string) bool {
	// The store eventually expires uncommitted uploads. Recheck old PUTs
	// during transfers that last several days.
	return time.Since(k[hash]) < time.Hour
}

func (k knownBlocks) remember(hash string) {
	if len(k) >= 4096 {
		clear(k)
	}
	k[hash] = time.Now()
}

// counter shares block transfers between files. Upload still reads and
// verifies every source independently, even for blocks already on the drive.
type counter struct {
	api.Drive
	r    *run
	j    *job
	size int64
}

func (c counter) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	c.r.mu.Lock()
	known, checking := c.r.known, c.r.checking
	var ask []string
	for _, hash := range hashes {
		if !known.recent(hash) {
			ask = append(ask, hash)
		}
	}
	c.r.mu.Unlock()
	if len(ask) == 0 {
		return nil, nil
	}
	// Visibility can change as soon as a file leaves a shared folder.
	// Share overlapping lookups for one block but cache only uploads.
	if len(ask) == 1 {
		result, err, _ := checking.Do(ask[0], func() (any, error) {
			return c.Drive.MissingBlocks(ctx, ask)
		})
		return result.([]string), err
	}
	return c.Drive.MissingBlocks(ctx, ask)
}

func (c counter) PutBlock(ctx context.Context, hash string, data []byte) error {
	r := c.r
	r.mu.Lock()
	// Two files can both have been told this block is missing. Wait for
	// the first PUT and take over if it failed or its file changed.
	for r.uploading[hash] != nil {
		done := r.uploading[hash]
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
		r.mu.Lock()
	}
	known := r.known
	if known.recent(hash) {
		r.mu.Unlock()
		return nil
	}
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		return err
	}
	r.uploading[hash] = make(chan struct{})
	r.mu.Unlock()

	err := c.Drive.PutBlock(ctx, hash, data)
	if err != nil && api.CodeOf(err) == api.CodeUnavailable && ctx.Err() == nil {
		// The bytes may have arrived even if the reply did not. Check
		// before letting another file send them again.
		if missing, check := c.Drive.MissingBlocks(ctx, []string{hash}); check == nil && len(missing) == 0 {
			err = nil
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.uploading[hash])
	delete(r.uploading, hash)
	if err == nil {
		known.remember(hash)
		// A missing-block retry can transfer the same bytes twice.
		n := min(int64(len(data)), max(c.size-c.j.sent, 0))
		c.j.sent += n
		r.progress.Bytes += n
		r.progress.NoAnswer = false
		r.tell()
	}
	return err
}
