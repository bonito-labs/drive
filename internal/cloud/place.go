package cloud

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	placeFile = "cloud.json"
	stateFile = "cloud-state.json"
)

// Step says how far connecting or disconnecting a data folder has come. No
// server uses the folder in between.
type Step string

const (
	Connected Step = ""
	Sending   Step = "sending"  // its drives go to the empty storage
	Clearing  Step = "clearing" // its files move to Aside
	Filling   Step = "filling"  // those in From take their place
	Cleaning  Step = "cleaning" // they have, and what is left of the exchange goes
)

// Place is what a data folder says about its storage. It has no key, so a
// folder without one still knows that it must not go on by itself.
type Place struct {
	ID      string `json:"id"` // of the shared data
	Address string `json:"address"`
	Step    Step   `json:"step,omitempty"`

	// Of an exchange.
	From    string `json:"from,omitempty"`
	Aside   string `json:"aside,omitempty"`
	KeepOld bool   `json:"keep_old,omitempty"`
	Leaving bool   `json:"leaving,omitempty"` // the folder is on its own after it
}

// Of returns nil for a folder that is not connected.
func Of(data string) (*Place, error) {
	raw, err := os.ReadFile(filepath.Join(data, placeFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	p := new(Place)
	if err := json.Unmarshal(raw, p); err != nil || p.ID == "" {
		return nil, errors.New("The file " + placeFile + " in the data folder is damaged. Nothing was changed.")
	}
	return p, nil
}

// Save writes it to the folder.
func (p Place) Save(data string) error {
	return errors.Join(writeJSON(filepath.Join(data, placeFile), p), syncDir(data), step())
}

// Remove makes the folder an ordinary one.
func Remove(data string) error {
	return errors.Join(remove(filepath.Join(data, stateFile)), remove(filepath.Join(data, placeFile)))
}

// files belong to the store. All others in a data folder belong to the server
// of this computer and stay.
var files = []string{
	"bonito.db", "bonito.db-wal", "bonito.db-shm", "bonito.db-journal",
	"blocks", "index", "reserve", "bucket.new", "bucket.json",
	"cache", "local.json", "sending", // of shared data
}

// scratch is what a shared store that was killed leaves, and nobody needs.
var scratch = []string{"work-*.db*", "joining.tmp*", "snapshot.tmp"}

// Exchange puts the store in p.From in the place of the one in the folder. It
// can be cut short anywhere: Finish goes on.
func (p Place) Exchange(data string) error {
	p.Step = Clearing
	if err := p.Save(data); err != nil {
		return err
	}
	return Finish(data)
}

// Finish completes an exchange that was begun, if there is one.
func Finish(data string) error {
	p, err := Of(data)
	if err != nil || p == nil {
		return err
	}
	if p.Step == Clearing {
		if err := checkDatabase(p.From); err != nil {
			return err
		}
		if err := errors.Join(os.MkdirAll(p.Aside, 0o700), moveFiles(data, p.Aside)); err != nil {
			return err
		}
		p.Step = Filling
		if err := p.Save(data); err != nil {
			return err
		}
	}
	if p.Step == Filling {
		if err := moveFiles(p.From, data); err != nil {
			return err
		}
		p.Step = Cleaning
		if err := p.Save(data); err != nil {
			return err
		}
	}
	if p.Step != Cleaning {
		return nil
	}
	// Never discard the old store without a replacement, even after a crash
	// during cleanup when the staging directory may already be gone.
	if err := checkDatabase(data); err != nil {
		return err
	}
	if err := step(); err != nil {
		return err
	}
	for _, pattern := range scratch {
		left, _ := filepath.Glob(filepath.Join(data, pattern))
		for _, name := range left {
			os.Remove(name)
		}
	}
	err = os.RemoveAll(p.From)
	if !p.KeepOld {
		err = errors.Join(err, os.RemoveAll(p.Aside))
	}
	if err != nil {
		return err
	}
	if p.Leaving {
		return Remove(data)
	}
	return Place{ID: p.ID, Address: p.Address}.Save(data)
}

func checkDatabase(dir string) error {
	path := filepath.Join(dir, "bonito.db")
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &os.PathError{Op: "stat", Path: path, Err: fs.ErrInvalid}
	}
	return nil
}

// step runs wherever a crash leaves something else behind. Tests replace it.
var step = func() error { return nil }

func moveFiles(from, to string) error {
	for _, name := range files {
		if err := step(); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(from, name), filepath.Join(to, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return errors.Join(syncDir(from), syncDir(to))
}

// Movable reports why files could not be renamed from one folder into another.
func Movable(from, to string) error {
	f, err := os.CreateTemp(from, ".try-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return err
	}
	there := filepath.Join(to, filepath.Base(f.Name()))
	if err := os.Rename(f.Name(), there); err != nil {
		return errors.New("The folder that holds " + strings.TrimRight(to, `/\`) + " is on another disk, so the copy could not be put in place. Nothing was changed.")
	}
	return os.Remove(there)
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		// Windows cannot sync a directory. Still verify it exists: moveFiles
		// ignores missing entries so interrupted moves can be resumed.
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return &os.PathError{Op: "stat", Path: dir, Err: fs.ErrInvalid}
		}
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
