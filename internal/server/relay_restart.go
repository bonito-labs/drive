package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bonito-labs/drive/internal/privatefile"
)

// The preference belongs to this data folder on this computer. It is never
// copied with a drive or written to a backup. Bind it to the whole assignment:
// replacing hosted-relay.json must not silently share with a different relay.
type relayRestart struct {
	File   string `json:"file"`
	Digest string `json:"digest"`
}

func (s *Server) relayRestartPath() string {
	return filepath.Join(s.net.data, "relay-restart.json")
}

func (r *RelayConfig) digest() string {
	canonical, _ := json.Marshal(r)
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

var errRestartFileInUse = errors.New("relay-restart.json contains something other than a restart preference. Move it before using --remember-relay")

// An assignment saved under this name before restart preferences were
// introduced is still the user's credential file. Never replace or remove it.
func (s *Server) relayRestartPreference() (*relayRestart, error) {
	path := s.relayRestartPath()
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("relay-restart.json is not a regular file")
	}
	if err := privatefile.CheckFile(path); err != nil {
		return nil, err
	}
	// Only replace files containing exactly our two preference fields.
	if info.Size() > 1<<20 {
		return nil, errRestartFileInUse
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var saved relayRestart
	if dec.Decode(&saved) != nil || dec.Decode(new(any)) != io.EOF || !filepath.IsAbs(saved.File) {
		return nil, errRestartFileInUse
	}
	if digest, err := hex.DecodeString(saved.Digest); err != nil || len(digest) != sha256.Size {
		return nil, errRestartFileInUse
	}
	return &saved, nil
}

// RestoreRelay is called only on a plain local start, before Serve.
func (s *Server) RestoreRelay(ctx context.Context) (*RelayConfig, error) {
	saved, err := s.relayRestartPreference()
	if err != nil || saved == nil {
		return nil, err
	}
	// An interrupted switch to a new sharing mode can leave both settings.
	// Prefer the explicitly saved network configuration to a stale relay.
	for _, key := range []string{shareSetting, domainSetting} {
		value, err := s.setting(ctx, key)
		if err != nil {
			return nil, err
		}
		if key == shareSetting && value == "on" || key == domainSetting && value != "" {
			return nil, errors.New("a different sharing mode is already enabled")
		}
	}
	cfg, err := ReadRelay(saved.File)
	if err != nil {
		return nil, err
	}
	if cfg.digest() != saved.Digest {
		return nil, errors.New("the saved relay has changed")
	}
	s.net.mu.Lock()
	s.net.rememberRelay = true
	s.net.mu.Unlock()
	return cfg, nil
}

// SetRelayRestart remembers the current assignment, or forgets it when
// file is empty. Save only after the local server has opened successfully.
func (s *Server) SetRelayRestart(file string) error {
	s.net.mu.Lock()
	defer s.net.mu.Unlock()
	if file == "" {
		return s.clearRelayRestart()
	}
	if s.net.opt.Relay == nil || s.net.relay == nil {
		return errors.New("relay sharing is off")
	}
	path, err := filepath.Abs(file)
	if err != nil {
		return err
	}
	if path == s.relayRestartPath() {
		return errors.New("choose a relay file outside the restart preference")
	}
	if _, err := s.relayRestartPreference(); err != nil {
		return err
	}
	raw, err := json.Marshal(relayRestart{path, s.net.opt.Relay.digest()})
	if err != nil {
		return err
	}
	if err := writeSecret(s.relayRestartPath(), raw); err != nil {
		return err
	}
	s.net.rememberRelay = true
	return nil
}

// Share off also opts out of relay sharing on the next server start.
// The caller holds the network lock.
func (s *Server) clearRelayRestart() error {
	saved, err := s.relayRestartPreference()
	if saved != nil {
		err = os.Remove(s.relayRestartPath())
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errRestartFileInUse) {
		return fmt.Errorf("cannot clear relay restart preference: %w", err)
	}
	s.net.rememberRelay = false
	return nil
}
