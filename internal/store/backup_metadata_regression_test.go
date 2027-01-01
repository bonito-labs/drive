package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestLargeBlocksRejectsMalformedMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		value       any
	}{
		{"empty hash", "UPDATE blocks SET hash = ?", []byte{}},
		{"short hash", "UPDATE blocks SET hash = ?", []byte{1}},
		{"oversized", "UPDATE blocks SET size = ?", api.BlockSize + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, d := owned(t, t.TempDir(), nil)
			defer s.Close()
			save(t, d, "large", 0, send(t, d, noise(100<<10)))
			_, err := s.db.ExecContext(bg, tc.query, tc.value)
			must(t, err)
			if _, _, _, err := largeBlocks(bg, filepath.Join(s.dir, databaseFile)); err == nil {
				t.Fatal("accepted malformed block metadata")
			}
		})
	}
}

func TestVerifyMalformedBlockHash(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "large", 0, send(t, d, noise(100<<10)))
	_, err := s.db.ExecContext(bg, "UPDATE blocks SET hash = x''")
	must(t, err)
	got, err := s.Verify(bg, true)
	must(t, err)
	if !strings.Contains(strings.Join(got.Problems, " "), "invalid hash") {
		t.Fatalf("missing invalid hash report: %v", got.Problems)
	}
}

type unlistedBlocks struct{ Blobs }

func (unlistedBlocks) List(context.Context, func(string, int64) error) error { return nil }

func TestVerifyUnlistedBlockSize(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "large", 0, send(t, d, noise(100<<10)))
	_, err := s.db.ExecContext(bg, "UPDATE blocks SET size = size + 1")
	must(t, err)
	s.blobs = unlistedBlocks{s.blobs}
	got, err := s.Verify(bg, false)
	must(t, err)
	if !strings.Contains(strings.Join(got.Problems, " "), "wrong size") {
		t.Fatalf("missing block size report: %v", got.Problems)
	}
}

func TestBackupRejectsIncorrectBlockSize(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "large", 0, send(t, d, noise(100<<10)))
	_, err := s.db.ExecContext(bg, "UPDATE blocks SET size = size + 1")
	must(t, err)
	if _, err := s.Backup(bg, t.TempDir(), false); err == nil {
		t.Fatal("backed up data with a different size from the database")
	}
	dir := s.dir
	must(t, s.Close())
	to := t.TempDir()
	if _, err := Restore(bg, dir, to, RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "bytes instead of") {
		t.Fatalf("restore with wrong block size: %v", err)
	}
	noDatabase(t, to)
}
