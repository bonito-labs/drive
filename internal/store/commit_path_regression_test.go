package store

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

func TestConflictPathNormalizesLabelBeforeShortening(t *testing.T) {
	d := suite(fresh(t))(t, apitest.Grant{Actor: api.Actor{User: "usr_boss", Name: "Boss", Label: "Jose\u0301"}})
	// Leave 46 bytes for the copy, including the conflict suffix.
	prefix := strings.Repeat("release-artifacts/", 225)
	head := putFile(t, d, prefix+"prepare-release-artifacts.sh", "original", 0)
	op := api.Op{Kind: api.OpPut, Path: head.Path, Content: text("mine"), OnConflict: api.Copy}
	result, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
	must(t, err)
	copy := result.Results[0].Copy
	if copy == nil || copy.CopyOf != head.ID {
		t.Fatal("missing conflict copy")
	}
	saved, err := d.Stat(bg, copy.Path)
	must(t, err)
	if saved.ID != copy.ID || len(saved.Path) != names.MaxPath || !strings.Contains(saved.Name, "Jos\u00e9") {
		t.Fatalf("unexpected copy %q at %d bytes", saved.Name, len(saved.Path))
	}
}
