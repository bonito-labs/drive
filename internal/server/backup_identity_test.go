package server

import (
	"bytes"
	"crypto/x509"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/store"
)

// Use local files only. No server, listener or certificate authority is needed.
func TestBackupAfterFirstShare(t *testing.T) {
	ctx := t.Context()
	live, unshared := t.TempDir(), t.TempDir()
	s, err := store.Open(live, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetSetting(ctx, "test-copy", "earlier"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Backup(ctx, unshared, false); err != nil {
		t.Fatal(err)
	}
	first, err := certificate(live)
	if err != nil {
		t.Fatal(err)
	}
	pin := func(t *testing.T, data []byte) string {
		t.Helper()
		leaf, err := x509.ParseCertificate(data)
		if err != nil {
			t.Fatal(err)
		}
		return client.Fingerprint(leaf)
	}
	originalPin := pin(t, first.Certificate[0])
	if err := s.SetSetting(ctx, "test-copy", "later"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, shareSetting, "on"); err != nil {
		t.Fatal(err)
	}
	restore := func(t *testing.T, from, version string, original bool) {
		t.Helper()
		to := t.TempDir()
		if lost, err := store.Restore(ctx, from, to, store.RestoreOptions{}); err != nil || lost != 0 {
			t.Fatal("restore:", lost, err)
		}
		back, err := store.Open(to, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer back.Close()
		if v, err := back.Setting(ctx, "test-copy"); err != nil || v != version {
			t.Fatal("wrong database:", v, err)
		}
		if on, err := back.Setting(ctx, shareSetting); err != nil || on != "" {
			t.Fatal("the restored copy must be private:", on, err)
		}
		// The same loader used for LAN sharing makes a new pair when the
		// certificate was never published. It cannot use a stand-alone key.
		got, err := certificate(to)
		if err != nil || (pin(t, got.Certificate[0]) == originalPin) != original {
			t.Fatal("wrong restored certificate:", err)
		}
	}
	for cut, name := range []string{"unshared", "key only", "complete pair"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS(unshared)); err != nil {
				t.Fatal(err)
			}
			installed := map[string]fs.FileInfo{}
			for _, f := range []string{"tls.key", "tls.crt"}[:cut] {
				data, err := os.ReadFile(filepath.Join(live, f))
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, f)
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				if installed[path], err = os.Stat(path); err != nil {
					t.Fatal(err)
				}
			}
			restore(t, dir, "earlier", cut == 2)
			if _, err := s.Backup(ctx, dir, false); err != nil {
				t.Fatal("continuing the earlier backup:", err)
			}
			for path, old := range installed {
				if now, err := os.Stat(path); err != nil || !os.SameFile(old, now) {
					t.Fatal("replaced an installed credential:", err)
				}
			}
			restore(t, dir, "later", true)
			if _, err := s.Backup(ctx, dir, true); err != nil {
				t.Fatal("repeating the backup:", err)
			}
		})
	}
	t.Run("another key", func(t *testing.T) {
		other := t.TempDir()
		if _, err := certificate(other); err != nil {
			t.Fatal(err)
		}
		key, err := os.ReadFile(filepath.Join(other, "tls.key"))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(unshared, "tls.key")
		if err := os.WriteFile(path, key, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Backup(ctx, unshared, false); err == nil {
			t.Fatal("accepted an unrelated key")
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, key) {
			t.Fatal("changed the existing key:", err)
		}
		if _, err := os.Lstat(filepath.Join(unshared, "tls.crt")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("installed a certificate beside another key:", err)
		}
	})
}
