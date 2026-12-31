package client

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

const maxBlocksReply = api.MaxReadBytes + api.MaxInline + 4*api.MaxReadBlocks

// Me says who opened the drive.
func (d *remote) Me(ctx context.Context) (api.Me, error) { return d.c.Me(ctx) }

// ReadBlocks is api.BlockReader.
func (d *remote) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	hashes = hashes[:min(len(hashes), api.MaxReadBlocks)]
	if len(hashes) == 0 {
		return nil, nil
	}
	req, err := send(http.MethodPost, d.path+"/blocks/read", map[string][]string{"hashes": hashes})
	if err != nil {
		return nil, err
	}
	req.repeatable, req.download = true, true
	var out [][]byte
	err = d.c.call(ctx, req, func(resp *http.Response) (bool, error) {
		if !hasType(resp, "application/octet-stream") {
			return false, d.c.foreign(resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxBlocksReply+1))
		if err != nil {
			return false, dropped{err}
		}
		out, err = blocksIn(data, hashes)
		return false, err
	})
	return out, err
}

func blocksIn(data []byte, hashes []string) ([][]byte, error) {
	var out [][]byte
	for len(data) > 0 {
		if len(data) < 4 || len(out) == len(hashes) {
			return nil, damaged()
		}
		size := binary.BigEndian.Uint32(data)
		data = data[4:]
		if size == math.MaxUint32 {
			out = append(out, nil)
			continue
		}
		if uint64(size) > uint64(len(data)) || api.HashBlock(data[:size]) != hashes[len(out)] {
			return nil, damaged()
		}
		out = append(out, data[:size:size])
		data = data[size:]
	}
	if len(out) == 0 {
		return nil, damaged()
	}
	return out, nil
}
