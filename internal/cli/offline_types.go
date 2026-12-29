package cli

import "github.com/bonito-labs/drive/internal/api"

const offlineVersion = 1

// Only data needed for comparison goes on disk. In particular, don't serialize
// a config, token, actor, absolute local path or the drive's access grants.
type offlineReceipt struct {
	Version int            `json:"version"`
	Drive   string         `json:"drive"`
	Epoch   string         `json:"epoch"`
	Prefix  string         `json:"prefix"`
	Part    string         `json:"folder"`
	Seq     int64          `json:"seq"`
	Entries []offlineEntry `json:"entries"`
}

type offlineEntry struct {
	ID    string   `json:"id,omitempty"`
	Rev   int64    `json:"rev,omitempty"`
	Path  string   `json:"path,omitempty"`
	Local string   `json:"local,omitempty"`
	Kind  api.Kind `json:"kind"`
	Size  int64    `json:"size"`
	CID   string   `json:"cid,omitempty"`
}

func offlineItem(e api.Entry, local string) offlineEntry {
	return offlineEntry{ID: e.ID, Rev: e.Rev, Path: e.Path, Local: local, Kind: e.Kind, Size: e.Size, CID: e.CID}
}

// Never substitute current identity or revision for the original in a report.
// Extras have no original ID. A vacant status means that side was not checked.
type offlineRow struct {
	offlineEntry
	LocalStatus   string `json:"local_status,omitempty"`
	LocalCID      string `json:"local_cid,omitempty"`
	Problem       string `json:"problem,omitempty"`
	ServerStatus  string `json:"server_status,omitempty"`
	CurrentID     string `json:"current_id,omitempty"`
	CurrentPath   string `json:"current_path,omitempty"`
	CurrentRev    int64  `json:"current_rev,omitempty"`
	CurrentCID    string `json:"current_cid,omitempty"`
	ReplacementID string `json:"replacement_id,omitempty"`
}
