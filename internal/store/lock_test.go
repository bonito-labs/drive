//go:build unix

package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A program that starts while the store closes holds a copy of the lock file until it has begun.
func TestOpenAgainWhileAProgramStarts(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "30")
	child.ExtraFiles = []*os.File{s.lock}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer child.Process.Kill()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(dir, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// A server that was killed holds the lock a little longer than it answers.
func TestOpenWhileAKilledServerEnds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock, err := lockFile(filepath.Join(dir, "lock"))
	check(t, err)
	go func() {
		time.Sleep(300 * time.Millisecond)
		unlock(lock)
	}()
	s, err := Open(dir, Options{})
	check(t, err)
	check(t, s.Close())
}
