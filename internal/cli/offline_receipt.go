package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

const offlineLimit = 64 << 20 // Bound the size accepted from a local receipt.

func offlineSidecar(folder string) string {
	return filepath.Clean(folder) + ".bonito-offline.json"
}

// Even an empty offline copy has a receipt beside it. Ordinary exports
// would put a marker or a Git repository inside the verified tree.
func refuseOfflineRefresh(folder string) error {
	full, err := filepath.Abs(folder)
	if err != nil {
		return err
	}
	_, err = os.Lstat(offlineSidecar(full))
	switch {
	case err == nil:
		return fmt.Errorf("%s has an offline receipt. Use --check-offline or choose a new folder.", oneLine(folder))
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENAMETOOLONG):
		return nil // A long ordinary folder name may leave no room for a suffix.
	default:
		return err
	}
}

// Use a real directory on a local volume. Reject forms where Windows would
// interpret the suffix as a stream name or normalize the folder unexpectedly.
func offlineFolder(folder string) (string, error) {
	if folder == "" {
		return "", errors.New("Give the name of a local folder.")
	}
	if err := checkOfflineVolume(folder); err != nil {
		return "", err
	}
	full, err := filepath.Abs(folder)
	if err != nil {
		return "", err
	}
	if filepath.Dir(full) == full || safeName(filepath.Base(full), "windows") != filepath.Base(full) {
		return "", errors.New("Choose a regular Windows folder name below a local directory.")
	}
	parent, err := offlineParent(filepath.Dir(full))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(full)), nil
}

var offlineID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func validateOffline(r offlineReceipt) error {
	if r.Version != offlineVersion {
		return fmt.Errorf("Unsupported offline receipt version %d.", r.Version)
	}
	if r.Seq < 0 || !offlineID.MatchString(r.Drive) || !offlineID.MatchString(r.Epoch) || r.Entries == nil {
		return errors.New("Incomplete offline snapshot details.")
	}
	for _, p := range []string{r.Part, r.Prefix} {
		if p != "" {
			if clean, err := names.Clean(p); err != nil || clean != p {
				return errors.New("Invalid folder in offline receipt.")
			}
		}
	}
	if !names.Within(r.Part, r.Prefix) {
		return errors.New("The offline folder exceeds the original access scope.")
	}
	// The selected folder has its own identity even if it is empty. A whole
	// drive has no entry for the virtual root.
	first := 0
	if r.Part != "" {
		if len(r.Entries) == 0 || r.Entries[0].Path != r.Part || r.Entries[0].Local != "." || r.Entries[0].Kind != api.Folder {
			return errors.New("Missing original folder identity in offline receipt.")
		}
		first = 1
	}
	ids := make(map[string]bool, len(r.Entries))
	kinds := map[string]api.Kind{"": api.Folder}
	var original []api.Entry
	for i, e := range r.Entries {
		if !offlineID.MatchString(e.ID) || e.ID == api.RootID || ids[e.ID] || e.Rev < 1 || e.Rev > r.Seq {
			return fmt.Errorf("Invalid identity or revision at offline entry %d.", i+1)
		}
		ids[e.ID] = true
		if p, err := names.Clean(e.Path); err != nil || p != e.Path || !names.Within(p, r.Part) || kinds[p] != "" {
			return fmt.Errorf("Invalid or repeated drive path at offline entry %d.", i+1)
		}
		switch e.Kind {
		case api.File:
			if e.Size < 0 || !api.ValidHash(e.CID) || e.Size == 0 && e.CID != api.ContentID(0, nil) {
				return fmt.Errorf("Invalid file metadata at offline entry %d.", i+1)
			}
		case api.Folder:
			if e.Size != 0 || e.CID != "" {
				return fmt.Errorf("Invalid folder metadata at offline entry %d.", i+1)
			}
		default:
			return fmt.Errorf("Invalid kind at offline entry %d.", i+1)
		}
		kinds[e.Path] = e.Kind
		if i < first {
			continue
		}
		parent, _ := names.Split(e.Path)
		if kinds[parent] != api.Folder || !fs.ValidPath(e.Local) || strings.ContainsAny(e.Local, "\\:") {
			return fmt.Errorf("Invalid parent or local path at offline entry %d.", i+1)
		}
		original = append(original, api.Entry{Path: e.Path, Kind: e.Kind})
	}
	// Rebuild the actual Windows mapping, including collision suffixes.
	plan, _ := localPlan(original, r.Part, "windows")
	for i, item := range plan {
		if r.Entries[first+i].Local != item.local {
			return fmt.Errorf("Unexpected Windows path at offline entry %d.", first+i+1)
		}
	}
	return nil
}

// V1 uses exactly the compact JSON encoding below so duplicate and unknown
// fields, truncated writes and invalid UTF-8 cannot be silently accepted.
// The checksum detects accidental damage. It does not authenticate the file.
type offlineEnvelope struct {
	offlineReceipt
	SHA256 string `json:"sha256"`
}

func offlineBytes(r offlineReceipt) ([]byte, error) {
	if err := validateOffline(r); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(offlineEnvelope{r, api.HashBlock(payload)})
	if len(data) > offlineLimit {
		return nil, errors.New("The offline receipt exceeds 64 MiB. Export a smaller folder.")
	}
	return data, err
}

func writeOffline(parent *os.Root, base string, r offlineReceipt) error {
	data, err := offlineBytes(r)
	if err != nil {
		return err
	}
	// Even a receipt that appears while downloading must be preserved.
	f, err := parent.OpenFile(offlineSidecar(base), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func readOffline(folder string) (offlineReceipt, error) {
	var empty offlineReceipt
	parent, err := os.OpenRoot(filepath.Dir(folder))
	if err != nil {
		return empty, err
	}
	defer parent.Close()
	name := filepath.Base(offlineSidecar(folder))
	st, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, fmt.Errorf("No offline receipt at %s. Use --for-offline with a new folder while connected.", oneLine(offlineSidecar(folder)))
	}
	if err != nil {
		return empty, err
	}
	if !st.Mode().IsRegular() || !offlinePlain(st) || st.Size() > offlineLimit {
		return empty, errors.New("Expected a plain offline receipt up to 64 MiB.")
	}
	f, err := parent.Open(name)
	if err != nil {
		return empty, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || offlineSameInfo(st, opened) != nil {
		return empty, errors.New("The offline receipt changed while opening it.")
	}
	data, err := io.ReadAll(io.LimitReader(f, offlineLimit+1))
	if err != nil {
		return empty, err
	}
	if after, err := parent.Lstat(name); err != nil || offlineSameInfo(st, after) != nil {
		return empty, errors.New("The offline receipt changed while reading it.")
	}
	var envelope offlineEnvelope
	if len(data) > offlineLimit || int64(len(data)) != st.Size() || json.Unmarshal(data, &envelope) != nil {
		return empty, errors.New("The offline receipt is incomplete or damaged.")
	}
	expected, err := offlineBytes(envelope.offlineReceipt)
	if err != nil {
		return empty, err
	}
	if !bytes.Equal(data, expected) {
		return empty, errors.New("The offline receipt was changed or damaged. Preserve your files and find the original receipt.")
	}
	return envelope.offlineReceipt, nil
}
