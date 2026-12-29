package rules

import (
	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// SeparateFiles reports whether a mount can ask for approval one file at a
// time. The drive also checks the resolved IDs, since a path and an ID can
// name the same file. A mount has only the request when it opts in.
func SeparateFiles(req api.CommitRequest, results []api.OpResult) bool {
	if len(req.Ops) < 2 || len(req.Undoes) != 0 || req.Past != nil {
		return false
	}
	ids, paths := map[string]bool{}, map[string]bool{}
	for i, op := range req.Ops {
		if op.Kind != api.OpPut || op.ID == "" && (op.Base != 0 || op.Path == "") {
			return false
		}
		if op.Path != "" {
			p := names.Fold(op.Path)
			if paths[p] {
				return false
			}
			paths[p] = true
		}
		id := op.ID
		if results != nil {
			if i >= len(results) || results[i].Entry.ID == "" {
				return false
			}
			id = results[i].Entry.ID
		}
		if id != "" {
			if ids[id] {
				return false
			}
			ids[id] = true
		}
	}
	return true
}
