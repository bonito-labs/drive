package store

import (
	"context"

	"github.com/bonito-labs/drive/internal/api"
)

// ReadBlocks is api.BlockReader.
func (d *Drive) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	d.s.touch()
	for _, hash := range hashes {
		if !api.ValidHash(hash) {
			return nil, badHash()
		}
	}
	var out [][]byte
	err := d.view(ctx, func(a access) error {
		for total := 0; len(out) < min(len(hashes), api.MaxReadBlocks) && total < api.MaxReadBytes; {
			hash := hashes[len(out)]
			var data []byte
			ok, err := a.mayRead(hash)
			if err == nil && ok {
				ok, err = a.tree.q.get(smallBlock, []any{raw(hash)}, &data)
			}
			if err != nil {
				return err
			}
			if ok && data == nil {
				data = []byte{}
			}
			out = append(out, data)
			total += len(data)
		}
		return nil
	})
	return out, err
}
