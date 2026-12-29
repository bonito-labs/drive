package api_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestHeldDeletedFolderLimit(t *testing.T) {
	var d api.HeldDetail
	var want []string
	for n := range api.MaxDeletedFolders {
		path := fmt.Sprintf("in/%06d", n)
		want = append(want, path)
		d.AddDeletedFolder(path)
	}
	d.AddDeletedFolder(want[0]) // a repeated name does not hide another path
	if d.DeletedFoldersTruncated || !slices.Equal(d.DeletedFolders, want) {
		t.Fatal("truncated at the limit")
	}
	d.AddDeletedFolder("z")
	if !d.DeletedFoldersTruncated || !slices.Equal(d.DeletedFolders, want) {
		t.Fatal("missing overflow for a later path")
	}
	d.AddDeletedFolder("a")
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Paths []string `json:"deleted_folders"`
		More  bool     `json:"deleted_folders_truncated"`
	}
	if err := json.Unmarshal(data, &wire); err != nil || !wire.More || !slices.Equal(wire.Paths, append([]string{"a"}, want[:len(want)-1]...)) {
		t.Fatal("did not keep the first paths on the wire", err)
	}
}
