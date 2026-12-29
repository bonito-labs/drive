package server

import (
	"encoding/binary"
	"math"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

// postRead answers with each block after its length in 4 bytes, big-endian. All
// ones instead of a length mean that the block is large or not there.
func postRead(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	var body struct {
		Hashes []string `json:"hashes"`
	}
	if err := decode(w, r, 128*api.MaxReadBlocks, &body); err != nil {
		return err
	}
	blocks, err := api.ReadBlocks(r.Context(), d, body.Hashes)
	if err != nil {
		return err
	}
	var out []byte
	for _, data := range blocks {
		if data == nil {
			out = binary.BigEndian.AppendUint32(out, math.MaxUint32)
			continue
		}
		out = append(binary.BigEndian.AppendUint32(out, uint32(len(data))), data...)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(out)
	return nil
}
