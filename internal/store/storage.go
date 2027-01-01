package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/privatefile"
)

// keysFile holds the keys of a bucket that was linked while the server ran. It
// stays in the data folder: no backup, follower or shared storage gets it.
const keysFile = "bucket.json"

// BucketKeys are what a bucket's owner gives the server to reach it.
type BucketKeys struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// keptKeys are what is in keysFile. The region is the one that worked, since
// the next start may have another environment.
type keptKeys struct {
	BucketKeys
	Region string `json:"region,omitempty"`
}

func (k keptKeys) over(getenv func(string) string) func(string) string {
	return func(name string) string {
		switch name {
		case "AWS_REGION":
			return cmp.Or(k.Region, getenv(name))
		case "AWS_ACCESS_KEY_ID":
			return k.ID
		case "AWS_SECRET_ACCESS_KEY":
			return k.Secret
		case "AWS_SESSION_TOKEN":
			return ""
		}
		return getenv(name)
	}
}

// keysGiven says that whoever started the server chose the bucket and its keys.
func (o Options) keysGiven() bool {
	return o.Bucket != "" && o.getenv()("AWS_ACCESS_KEY_ID") != ""
}

// keys finds the keys of the bucket of the data in dir.
func (o Options) keys(dir string) (func(string) string, error) {
	if o.keysGiven() {
		return o.getenv(), nil
	}
	data, err := os.ReadFile(filepath.Join(dir, keysFile))
	if errors.Is(err, fs.ErrNotExist) {
		return o.getenv(), nil
	} else if err != nil {
		return nil, err
	}
	var kept keptKeys
	if err := json.Unmarshal(data, &kept); err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", filepath.Join(dir, keysFile), err)
	}
	return kept.over(o.getenv()), nil
}

func saveKeys(dir string, keys keptKeys) error {
	data, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	name := filepath.Join(dir, keysFile)
	f, err := privatefile.CreateTemp(name)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return errors.Join(os.Rename(f.Name(), name), syncDir(dir))
}

// Storage says where the large blocks are.
type Storage struct {
	Bucket string `json:"bucket,omitempty"` // "" for the server's disk
	// Fixed is a bucket whose keys came with the command that started the server.
	Fixed  bool  `json:"fixed,omitempty"`
	Moving bool  `json:"moving,omitempty"` // the disk is still being scanned or emptied
	Blocks int64 `json:"blocks,omitempty"` // still to move from the disk to the bucket
	Bytes  int64 `json:"bytes,omitempty"`
	// Damaged blocks stay on the disk, as the bucket has no good copy either.
	Damaged int64  `json:"damaged,omitempty"`
	Problem string `json:"problem,omitempty"` // with the bucket, when it was used last
}

// Storage says where large blocks go now.
func (s *Store) Storage(ctx context.Context) (Storage, error) {
	if b := s.linked(); b != nil && b.unsure.Load() != nil {
		asking, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := b.sure(asking); ctx.Err() == nil {
			s.bucketTrouble(err)
		}
	}
	bucket, err := s.Setting(ctx, "bucket")
	now := Storage{
		Bucket: bucket, Fixed: bucket != "" && s.opt.keysGiven(),
		Moving: bucket != "" && s.moving.Load(),
		Blocks: s.leftBlocks.Load(), Bytes: s.leftBytes.Load(), Damaged: s.damaged.Load(),
	}
	if why := s.bucketProblem.Load(); why != nil {
		now.Problem = *why
	}
	return now, err
}

func (s *Store) bucketTrouble(err error) {
	if err == nil {
		s.bucketProblem.Store(nil)
		return
	}
	text := whyUnusable(err)
	s.bucketProblem.Store(&text)
}

// linked is the bucket of this server alone that is in use, or nil.
func (s *Store) linked() *Bucket {
	if disk, ok := s.blobs.(*Disk); ok {
		return disk.next.Load()
	}
	b, _ := s.blobs.(*Bucket)
	return b
}

// LinkBucket makes large blocks go to a bucket from now on, and moves those on
// the disk there while the server works. For the bucket that the server has
// already, it changes the keys.
func (s *Store) LinkBucket(ctx context.Context, address string, keys BucketKeys) error {
	s.linking.Lock()
	defer s.linking.Unlock()
	if s.sh != nil {
		return api.Errorf(api.CodeExists, "The drives on this computer are in shared storage, and so are their large files. A bucket for this computer alone works only after bonito cloud disconnect.")
	}
	now, err := s.Storage(ctx)
	if err != nil {
		return err
	}
	if now.Fixed {
		return api.Errorf(api.CodeExists, "The command that starts this server sets its bucket. Change it there.")
	}
	kept := keptKeys{BucketKeys: keys}
	if used := s.linked(); used != nil {
		kept.Region = used.region
	}
	b, err := OpenBucket(address, kept.over(s.opt.getenv()))
	if err != nil {
		return api.Errorf(api.CodeInvalid, "This bucket cannot be used: %s.", err)
	}
	kept.Region = b.region
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if now.Bucket != "" {
		return s.changeKeys(ctx, now.Bucket, b, kept)
	}
	disk, ok := s.blobs.(*Disk)
	if !ok {
		return errors.New("the blocks are neither on the disk nor in a bucket")
	}
	if err := b.try(ctx); err != nil {
		return unusable(err)
	}
	id, err := b.claim(ctx, s.dir)
	if errors.Is(err, errTaken) {
		return api.Errorf(api.CodeExists, "Another Bonito server uses this bucket. Choose another one, or a folder in it, such as %s/second.", b.host)
	} else if err != nil {
		return unusable(err)
	}
	if err := saveKeys(s.dir, kept); err != nil {
		return s.fault(errors.Join(err, s.dropKeys()))
	}
	// Once the bucket is visible, zero counters can mean the first scan
	// hasn't run yet. Keep clients polling until the final scan finishes.
	s.moving.Store(true)
	if err := s.write(ctx, func(t *txn) error {
		return t.exec(`INSERT INTO meta (key, value) VALUES ('bucket', ?), ('bucket_id', ?)`, address, id)
	}); err != nil {
		s.moving.Store(false)
		return errors.Join(err, s.dropKeys())
	}
	disk.next.Store(b)
	if err := removeAll(filepath.Join(s.dir, claimFile)); err != nil {
		s.log.Warn("a file of linking the bucket is left", "error", err)
	}
	s.startMoving(disk)
	return nil
}

func (s *Store) changeKeys(ctx context.Context, kept string, b *Bucket, keys keptKeys) error {
	if b.name != kept {
		return api.Errorf(api.CodeExists, "This server keeps its files in %s already.", kept)
	}
	id, err := s.Setting(ctx, "bucket_id")
	if err != nil {
		return err
	}
	if err := b.try(ctx); err != nil {
		return unusable(err)
	}
	if mark, err := b.mark(ctx); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return unusable(err)
	} else if mark != id {
		return api.Errorf(api.CodeInvalid, "These keys lead to another bucket, without this server's files.")
	}
	if err := saveKeys(s.dir, keys); err != nil {
		return s.fault(err)
	}
	if used := s.linked(); used != nil {
		used.keys.Store(b.keys.Load())
		used.unsure.Store(nil)
	}
	s.bucketTrouble(nil)
	return nil
}

func (s *Store) dropKeys() error { return removeAll(filepath.Join(s.dir, keysFile)) }

// IsKeys reports whether a file is one that a server keeps the keys of its bucket in.
func IsKeys(name string, content []byte) bool {
	var k keptKeys
	d := json.NewDecoder(bytes.NewReader(content))
	d.DisallowUnknownFields()
	return name == keysFile && d.Decode(&k) == nil && k.ID != "" && k.Secret != ""
}

// KeysKept reports whether the data in a folder has the keys of its bucket with
// it, so that its server needs none from the environment.
func KeysKept(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, keysFile))
	return err == nil
}

// KeepClaim lets the data in one folder take the bucket again that the data in
// another has, or had before it was shared.
func KeepClaim(ctx context.Context, from, to string) error {
	id, err := settingIn(ctx, from, "bucket_id")
	if err != nil {
		return err
	}
	if id == "" {
		kept, err := os.ReadFile(filepath.Join(from, claimFile))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		id = strings.TrimSpace(string(kept))
	}
	return writeClaim(to, id)
}

func writeClaim(dir, id string) error {
	name := filepath.Join(dir, claimFile)
	return errors.Join(os.WriteFile(name, []byte(id), 0o600), syncFile(name))
}

// unusable says what to correct. Only the server's admin sees it.
func unusable(err error) error {
	var said *bucketAnswer
	var network net.Error
	switch {
	case errors.As(err, &said) && said.code == "NoSuchBucket":
		return api.Errorf(api.CodeInvalid, "There is no bucket with this name. Check the name and the region.")
	case errors.As(err, &said) && (said.status == http.StatusForbidden || said.status == http.StatusUnauthorized):
		return api.Errorf(api.CodeInvalid, "The service refused these keys%s. They must be able to list, read, write and delete in this bucket.", inBrackets(said.code))
	case errors.As(err, &said):
		return api.Errorf(api.CodeInvalid, "The service did not accept this. It answered: %s", said.text)
	case errors.As(err, &network), errors.Is(err, context.DeadlineExceeded):
		return api.Errorf(api.CodeInvalid, "The server cannot reach this bucket. Check its address and region.")
	}
	return api.Errorf(api.CodeInvalid, "This bucket did not work: %s", err)
}

// whyUnusable is unusable as text inside a longer one, without the code.
func whyUnusable(err error) string {
	var said *api.Error
	if err = unusable(err); errors.As(err, &said) {
		return said.Message
	}
	return err.Error()
}

func inBrackets(code string) string {
	if code == "" {
		return ""
	}
	return " (" + code + ")"
}

// try does everything with a bucket that a server needs from it.
func (b *Bucket) try(ctx context.Context) error {
	data := []byte("Bonito tries this bucket.\n")
	hash := api.HashBlock(data)
	if err := b.Put(ctx, hash, data); err != nil {
		return err
	}
	if _, err := large(ctx, b, hash); err != nil {
		return err
	}
	return b.Delete(ctx, hash)
}

// left says whether the disk still holds blocks.
func (d *Disk) left() (bool, error) {
	some := errors.New("some")
	err := d.listFiles(bg, func(string, int64) error { return some })
	if errors.Is(err, some) {
		return true, nil
	}
	return false, err
}

// startMoving calls moveBlocks unless the store is closing.
func (s *Store) startMoving(d *Disk) {
	s.copyMu.Lock()
	defer s.copyMu.Unlock()
	select {
	case <-s.closing:
		s.moving.Store(false)
	default:
		s.moving.Store(true)
		s.stopped.Go(func() {
			defer s.moving.Store(false)
			s.moveBlocks(d)
		})
	}
}

// moveBlocks brings what is on the disk to the bucket. Reading looks on the
// disk first, so a block can be read all the while.
func (s *Store) moveBlocks(d *Disk) {
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	go func() {
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	wait := time.Second
	for {
		moved, busy, err := s.moveOnce(ctx, d)
		if ctx.Err() != nil {
			return
		}
		s.bucketTrouble(err)
		if err == nil && moved == 0 && busy == 0 {
			return
		} else if moved > 0 {
			wait = time.Second
			if err == nil {
				continue // for what was being sent meanwhile
			}
		}
		if err != nil {
			s.log.Warn("moving files to the bucket failed and is tried again", "error", err, "wait", wait)
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
		wait = min(2*wait, 5*time.Minute)
	}
}

// moveOnce says how many blocks left the disk, and how many are open and can
// leave it later.
func (s *Store) moveOnce(ctx context.Context, d *Disk) (moved, busy int64, err error) {
	sizes := map[string]int64{}
	var bytes int64
	if err := d.listFiles(ctx, func(hash string, size int64) error {
		sizes[hash] = size
		bytes += size
		return nil
	}); err != nil {
		return 0, 0, err
	}
	s.damaged.Store(0)
	s.leftBlocks.Store(int64(len(sizes)))
	s.leftBytes.Store(bytes)
	var gone, open, failed atomic.Int64
	var last atomic.Pointer[error]
	group, inner := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for hash, size := range sizes {
		group.Go(func() error {
			err := s.moveBlock(inner, d, hash)
			switch {
			case err == nil:
				gone.Add(1)
			case sharingViolation(err): // someone reads it, on Windows
				open.Add(1)
				return nil
			case errors.Is(err, errStays):
				s.damaged.Add(1)
			case failed.Add(1) >= giveUpMoving:
				return err
			default: // the bucket may take the others
				last.Store(&err)
				return nil
			}
			failed.Store(0)
			s.leftBlocks.Add(-1)
			s.leftBytes.Add(-size)
			return nil
		})
	}
	if err = group.Wait(); err == nil && last.Load() != nil {
		err = *last.Load()
	}
	return gone.Load(), open.Load(), err
}

// giveUpMoving is how many blocks fail one after the other before the rest wait too.
const giveUpMoving = 8

var errStays = errors.New("the block stays on the disk")

// moveBlock takes a block off the disk once the bucket has the same content.
func (s *Store) moveBlock(ctx context.Context, d *Disk, hash string) error {
	defer s.stripe(hash)()
	b := d.next.Load()
	data, err := os.ReadFile(d.file(hash))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if sharingViolation(err) {
		return err
	}
	if err != nil || api.HashBlock(data) != hash {
		_, there := large(ctx, b, hash)
		if ctx.Err() != nil || errors.Is(there, errBucket) {
			return there
		} else if there != nil {
			s.log.Warn("a damaged block stays on the disk", "block", hash, "error", err)
			return errStays
		}
	} else if err := b.putProven(ctx, hash, data); err != nil {
		return err
	}
	if err := os.Remove(d.file(hash)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// putProven returns once the bucket is known to have this content. A service may
// say the MD5 of what it got. Otherwise only reading it back tells.
func (b *Bucket) putProven(ctx context.Context, hash string, data []byte) error {
	tag, err := b.put(ctx, hash, data)
	if err != nil || strings.Trim(tag, `"`) == fmt.Sprintf("%x", md5.Sum(data)) {
		return err
	}
	if _, err := large(ctx, b, hash); err != nil {
		return fmt.Errorf("%w: it does not give back what it was given: %w", errBucket, err)
	}
	return nil
}
