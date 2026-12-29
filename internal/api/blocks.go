package api

import (
	"context"
	"io"
)

// Limits of one ReadBlocks request.
const (
	MaxReadBlocks = 512
	MaxReadBytes  = 4 << 20
)

// BlockReader is a drive that sends many small blocks at once.
type BlockReader interface {
	// ReadBlocks returns the bytes of each block, or nil for one that is larger
	// than MaxInline or that ReadBlock would not find. The answer is shorter than
	// the question when it reaches a limit, and has at least one item.
	ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error)
}

type blockReader interface {
	ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error)
}

// ReadBlocks asks a BlockReader, or any other drive block by block.
func ReadBlocks(ctx context.Context, d blockReader, hashes []string) ([][]byte, error) {
	if r, ok := d.(BlockReader); ok {
		return r.ReadBlocks(ctx, hashes)
	}
	var out [][]byte
	for total := 0; len(out) < min(len(hashes), MaxReadBlocks) && total < MaxReadBytes; {
		data, err := readSmall(ctx, d, hashes[len(out)])
		if err != nil {
			return nil, err
		}
		out = append(out, data)
		total += len(data)
	}
	return out, nil
}

func readSmall(ctx context.Context, d blockReader, hash string) ([]byte, error) {
	if !ValidHash(hash) {
		return nil, Errorf(CodeInvalid, "Block hashes are 64 lowercase hex characters.")
	}
	r, err := d.ReadBlock(ctx, hash, 0, -1)
	if err != nil {
		if CodeOf(err) == CodeNotFound {
			err = nil
		}
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, MaxInline+1))
	if err != nil || len(data) > MaxInline {
		return nil, err
	}
	return data, nil
}
