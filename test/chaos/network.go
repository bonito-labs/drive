package chaos

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"

	"github.com/bonito-labs/drive/internal/api"
)

var errLost = errors.New("the connection was lost")

// network loses requests, loses answers and delivers commits twice, sometimes much later.
type network struct {
	api.Drive
	rng    *rand.Rand
	rec    *Record
	who    string
	calm   bool
	answer []answered
}

type answered struct {
	req    api.CommitRequest
	result api.CommitResult
}

func (n *network) lost() bool { return !n.calm && n.rng.IntN(25) == 0 }

func (n *network) Info(ctx context.Context) (api.DriveInfo, error) {
	if n.lost() {
		return api.DriveInfo{}, errLost
	}
	return n.Drive.Info(ctx)
}

func (n *network) Stat(ctx context.Context, p string) (api.Entry, error) {
	if n.lost() {
		return api.Entry{}, errLost
	}
	return n.Drive.Stat(ctx, p)
}

func (n *network) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	if n.lost() {
		return api.Manifest{}, errLost
	}
	return n.Drive.Manifest(ctx, id, rev)
}

func (n *network) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if n.lost() {
		return nil, errLost
	}
	return n.Drive.ReadBlock(ctx, hash, offset, length)
}

func (n *network) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	if n.lost() {
		return api.ChangePage{}, errLost
	}
	return n.Drive.Changes(ctx, after, limit)
}

func (n *network) PutBlock(ctx context.Context, hash string, data []byte) error {
	if n.lost() {
		return errLost
	}
	return n.Drive.PutBlock(ctx, hash, data)
}

func (n *network) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if n.calm {
		return n.Drive.Commit(ctx, req)
	}
	if err := n.late(ctx, false); err != nil {
		return api.CommitResult{}, err
	}
	roll := n.rng.IntN(100)
	if roll < 6 {
		return api.CommitResult{}, errLost
	}
	result, err := n.Drive.Commit(ctx, req)
	if err == nil && len(n.answer) < 20 {
		n.answer = append(n.answer, answered{req, result})
	}
	switch {
	case roll < 14:
		return api.CommitResult{}, errLost
	case roll < 20 && err == nil:
		return n.Drive.Commit(ctx, req)
	}
	return result, err
}

// late delivers an old, answered commit again. It must change nothing and get the same answer.
func (n *network) late(ctx context.Context, all bool) error {
	for len(n.answer) > 0 && (all || n.rng.IntN(10) == 0) {
		i := n.rng.IntN(len(n.answer))
		old := n.answer[i]
		n.answer = append(n.answer[:i], n.answer[i+1:]...)
		again, err := n.Drive.Commit(ctx, old.req)
		if err != nil {
			if lostTouch(err) {
				return nil
			}
			n.rec.complain("%s: %s was applied, but a repeat was refused: %v", n.who, old.req.Key, err)
			continue
		}
		if again.Seq != old.result.Seq || len(again.Results) != len(old.result.Results) {
			n.rec.complain("%s: %s was commit %d, but a repeat says %d", n.who, old.req.Key, old.result.Seq, again.Seq)
			continue
		}
		for j, r := range again.Results {
			first := old.result.Results[j]
			if r.Outcome != first.Outcome || r.Entry.ID != first.Entry.ID || r.Entry.Rev != first.Entry.Rev {
				n.rec.complain("%s: a repeat of %s was answered differently", n.who, old.req.Key)
			}
		}
	}
	return nil
}
