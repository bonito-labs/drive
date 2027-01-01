package sharedlog

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
)

/*
Why Compact never deletes a chunk that a snapshot needs, though snapshots share
chunks and several computers save and compact at once: from before a chunk is
uploaded there is always a draft or snapshot in the bucket that lists it, until
nobody will ever list it again.

  - Save creates a draft with the names of all chunks before it uploads the
    first. A new chunk has a random number in its name, so no other draft or
    snapshot, past or future, has it by chance.
  - Save uses an old chunk only if a draft or snapshot lists it, and checks that
    this one is still there after its own draft is.
  - Save replaces its draft by a newer one, and at last by the snapshot, in the
    same order: first the new one is created, then the old one must still be
    there. If it is not, Save fails.

Compact lists the chunks first and then the drafts and snapshots. What none of
them names is not needed now and never will be.
*/

const (
	batch   = 32               // chunks between two looks at the age of the draft
	renewal = 15 * time.Minute // far below wait, after which Compact takes a draft for abandoned
)

func snapName(seq int64) string { return numbered(snapDir, seq) + "-" + rand.Text() }

// listed is a snapshot or a draft in the bucket. err is why it cannot be used.
type listed struct {
	name string
	manifest
	draft bool
	err   error
}

func (l *Log) manifest(ctx context.Context, name string) (manifest, error) {
	data, err := l.get(ctx, name, maxObject)
	if err != nil {
		return manifest{}, err
	}
	m, err := decodeManifest(data)
	if err != nil {
		return manifest{}, fmt.Errorf("%s: %w", name, err)
	}
	if seq, _ := numberIn(name, snapDir); m.id != l.id || m.Seq != seq {
		return manifest{}, fmt.Errorf("%s: %w", name, damaged("it belongs to other data"))
	}
	m.Name = name
	return m, nil
}

// snapshots returns all snapshots and drafts, the oldest round first. Only
// those that are gone, damaged or newer than this program have an err.
func (l *Log) snapshots(ctx context.Context) ([]listed, error) {
	var all []listed
	if err := l.list(ctx, snapDir, "", func(name string) error {
		if _, ok := numberIn(name, snapDir); ok {
			all = append(all, listed{name: name, draft: strings.HasSuffix(name, draftEnd)})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return all, each(ctx, len(all), func(ctx context.Context, i int) error {
		s := &all[i]
		s.manifest, s.err = l.manifest(ctx, s.name)
		if s.err == nil || errors.Is(s.err, fs.ErrNotExist) || errors.Is(s.err, ErrDamaged) || errors.Is(s.err, ErrNewer) {
			return nil
		}
		return s.err
	})
}

// chunks returns the chunks that are there, with false for the damaged ones.
func (l *Log) chunks(ctx context.Context) (map[chunk]bool, error) {
	all := map[chunk]bool{}
	return all, l.list(ctx, chunkDir, "", func(name string) error {
		// The mark of a chunk comes right after it.
		name, bad := strings.CutSuffix(strings.TrimPrefix(name, chunkDir), badEnd)
		if b, err := hex.DecodeString(name); err == nil && len(b) == len(chunk{}) {
			all[chunk(b)] = !bad
		}
		return nil
	})
}

func (m manifest) complete(chunks map[chunk]bool) bool {
	return !slices.ContainsFunc(m.chunks, func(c chunk) bool { return !chunks[c] })
}

// Latest returns the newest snapshot of which every piece is there and none is
// known to be damaged. Without one it returns fs.ErrNotExist if all rounds are
// still there, else ErrDamaged.
func (l *Log) Latest(ctx context.Context) (Snapshot, error) {
	if _, err := l.look(ctx); err != nil {
		return Snapshot{}, err
	}
	all, err := l.snapshots(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	wanted, err := l.damages(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	s, err := l.newest(ctx, all)
	if err == nil {
		// Not the newest one: who lacks that can still help with an older one.
		if i := slices.IndexFunc(wanted, func(n int64) bool { return n > s.Seq }); i >= 0 {
			s.Wanted = wanted[i]
		}
	}
	if !errors.Is(err, ErrDamaged) {
		return s, err
	}
	// Others may have replaced all of them since the listing.
	again, listErr := l.snapshots(ctx)
	if listErr != nil {
		return Snapshot{}, listErr
	}
	if slices.EqualFunc(all, again, func(a, b listed) bool { return a.name == b.name }) {
		return Snapshot{}, err
	}
	return l.newest(ctx, again)
}

func (l *Log) newest(ctx context.Context, all []listed) (Snapshot, error) {
	var err error
	floor := l.lowest()
	var chunks map[chunk]bool
	for _, s := range slices.Backward(all) {
		if s.draft || errors.Is(s.err, fs.ErrNotExist) {
			continue
		}
		if errors.Is(s.err, ErrNewer) {
			return Snapshot{}, s.err
		}
		if chunks == nil {
			if chunks, err = l.chunks(ctx); err != nil {
				return Snapshot{}, err
			}
		}
		if s.err == nil && s.Seq >= floor && s.complete(chunks) {
			return s.Snapshot, nil
		}
		l.log.Warn("a snapshot of the shared drives cannot be used", "snapshot", s.name, "error", s.err)
	}
	if floor > 0 {
		return Snapshot{}, damaged("no snapshot can be used")
	}
	return Snapshot{}, fmt.Errorf("there is no snapshot: %w", fs.ErrNotExist)
}

// Restore replaces file in one step, once all of the snapshot is there and
// verified. The -wal file of another database must not lie next to it.
func (l *Log) Restore(ctx context.Context, s Snapshot, file string) (err error) {
	m, err := l.manifest(ctx, s.Name)
	if errors.Is(err, fs.ErrNotExist) {
		return damaged("%s is no longer there", s.Name)
	}
	if err != nil {
		return err
	}
	if m.Seq != s.Seq || m.size() != s.size() || m.Schema != s.Schema {
		return fmt.Errorf("%s is not the snapshot that was asked for", s.Name)
	}
	tmp, err := os.OpenFile(file+".restoring", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	// Fetch each chunk once. A short last chunk needs its own length check
	// even if the manifest gives it the name of a full one.
	group := map[chunk]int{}
	var positions [][]int
	full := int(m.size() / chunkSize)
	for i, c := range m.chunks {
		if j, ok := group[c]; ok && i < full {
			positions[j] = append(positions[j], i)
			continue
		}
		group[c] = len(positions)
		positions = append(positions, []int{i})
	}
	if err := each(ctx, len(positions), func(ctx context.Context, j int) error {
		i := positions[j][0]
		offset := int64(i) * chunkSize
		raw, err := l.chunk(ctx, m.chunks[i], int(min(chunkSize, m.size()-offset)))
		if err != nil {
			return err
		}
		for _, pos := range positions[j] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := tmp.WriteAt(raw, int64(pos)*chunkSize); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return err
	}
	// Windows cannot do this and need not.
	if dir, err := os.Open(filepath.Dir(file)); err == nil {
		dir.Sync()
		dir.Close()
	}
	return nil
}

// chunk reads and verifies one piece. A damaged one is marked, so that Latest
// passes over its snapshots and Save does not use it again.
func (l *Log) chunk(ctx context.Context, c chunk, size int) ([]byte, error) {
	var bad error
	for range 2 {
		data, err := l.get(ctx, c.name(), maxObject)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, damaged("%s is missing", c.name())
		}
		if errors.Is(err, ErrDamaged) {
			bad = err
			continue
		}
		if err != nil {
			return nil, err
		}
		raw, err := inflate(data, chunkSize)
		if err == nil && len(raw) == size && sha256.Sum256(raw) == c.sum() {
			return raw, nil
		}
		bad = damaged("%s has a wrong checksum", c.name())
	}
	if err := l.objects.Create(ctx, c.name()+badEnd, []byte(l.id)); err != nil && !errors.Is(err, remote.ErrExists) {
		return nil, fmt.Errorf("%w, and it could not be marked: %w", bad, err)
	}
	return nil, bad
}

// Save uploads only the pieces that no snapshot in the bucket has. If it fails,
// the next Save goes on from what is there.
func (l *Log) Save(ctx context.Context, s Snapshot, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if s.Seq < 1 || s.Schema < 0 || s.Pages == 0 || !goodPageSize(s.PageSize) || info.Size() != s.size() {
		return errors.New("the snapshot does not fit its file")
	}
	if s.Seq < l.lowest() {
		return fmt.Errorf("a snapshot of round %d helps nobody: %w", s.Seq, ErrCompacted)
	}

	all, err := l.snapshots(ctx)
	if err != nil {
		return err
	}
	var there map[chunk]bool
	if len(all) > 0 {
		there, err = l.chunks(ctx)
		if err != nil {
			return err
		}
	}
	type source struct {
		chunk
		name string
	}
	known := map[[sha256.Size]byte]source{}
	for _, old := range all {
		for _, c := range old.chunks {
			if there[c] {
				known[c.sum()] = source{c, old.name}
			}
		}
	}

	m := manifest{Snapshot: s, id: l.id}
	var number [8]byte
	rand.Read(number[:])
	sources := map[string]bool{}
	var missing []int
	buf := make([]byte, chunkSize)
	for offset := int64(0); offset < s.size(); offset += chunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := f.ReadAt(buf[:min(chunkSize, s.size()-offset)], offset)
		if err != nil && err != io.EOF {
			return err
		}
		sum := sha256.Sum256(buf[:n])
		old, ok := known[sum]
		if !ok {
			copy(old.chunk[:], sum[:])
			copy(old.chunk[len(sum):], number[:])
			known[sum] = old
			missing = append(missing, len(m.chunks))
		} else if old.name != "" {
			sources[old.name] = true
		}
		m.chunks = append(m.chunks, old.chunk)
	}
	data := m.encode()
	if len(data) > maxObject {
		return errors.New("the database is too large for a snapshot")
	}

	draft, begun := snapName(s.Seq)+draftEnd, l.now()
	if err := l.objects.Create(ctx, draft, data); err != nil {
		return fmt.Errorf("begin the snapshot: %w", err)
	}
	if err := l.still(ctx, sources); err != nil {
		l.objects.Delete(ctx, draft)
		return err
	}
	// replace puts the same list under another name.
	replace := func(name string) error {
		if err := l.objects.Create(ctx, name, data); err != nil {
			return fmt.Errorf("save the snapshot: %w", err)
		}
		if err := l.still(ctx, map[string]bool{draft: true}); err != nil {
			l.objects.Delete(ctx, name)
			return err
		}
		// If this fails, Compact removes the draft later.
		l.objects.Delete(ctx, draft)
		return nil
	}
	for some := range slices.Chunk(missing, batch) {
		if _, age := passed(begun, l.now()); age >= renewal {
			next, now := snapName(s.Seq)+draftEnd, l.now()
			if err := replace(next); err != nil {
				return err
			}
			draft, begun = next, now
		}
		if err := each(ctx, len(some), func(ctx context.Context, i int) error {
			offset, c := int64(some[i])*chunkSize, m.chunks[some[i]]
			raw := make([]byte, min(chunkSize, s.size()-offset))
			if n, err := f.ReadAt(raw, offset); n < len(raw) {
				return err
			}
			if sha256.Sum256(raw) != c.sum() {
				return errors.New("the database changed while its snapshot was saved")
			}
			if err := l.objects.Create(ctx, c.name(), deflate(raw)); err != nil && !errors.Is(err, remote.ErrExists) {
				return fmt.Errorf("save a part of the snapshot: %w", err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return replace(snapName(s.Seq))
}

// still checks that Compact has not removed any of names.
func (l *Log) still(ctx context.Context, names map[string]bool) error {
	if len(names) == 0 {
		return ctx.Err()
	}
	found := 0
	if err := l.list(ctx, snapDir, "", func(name string) error {
		if names[name] {
			found++
		}
		return nil
	}); err != nil {
		return err
	}
	if found < len(names) {
		return errors.New("another computer removed a part of the snapshot while it was saved. Save it again")
	}
	return nil
}
