package textedit

import (
	"bytes"
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

// Append commits a batch of independent lines. A competing append may change
// the base, but a rename, replacement or edit of existing text stops the write.
func Append(ctx context.Context, d api.Drive, file api.Entry, lines []byte, req api.CommitRequest, patience time.Duration) (api.OpResult, error) {
	var none api.OpResult
	if len(lines) == 0 || !utf8.Valid(lines) || bytes.IndexByte(lines, 0) >= 0 {
		return none, api.Errorf(api.CodeInvalid, "Give one or more lines of UTF-8 text.")
	}
	if lines[len(lines)-1] != '\n' {
		lines = append(lines, '\n')
	}
	if len(lines) > api.MaxInline {
		return none, api.Errorf(api.CodeTooLarge, "Append at most %d bytes at a time, including the final newline.", api.MaxInline)
	}

	const limit = 32 << 20
	var previous []byte
	rev := file.Rev
	for start, try := time.Now(), 0; ; try++ {
		e, data, err := api.ReadFile(ctx, d, file.ID, rev, limit)
		if err != nil {
			return none, err
		}
		if e.Deleted || e.Path != file.Path || !bytes.HasPrefix(data, previous) {
			return none, api.Errorf(api.CodeStale, "The file moved or its earlier text changed. Read it before appending.")
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || len(data) > 0 && data[len(data)-1] != '\n' {
			return none, api.Errorf(api.CodeInvalid, "Append needs a text file that is empty or ends with a newline.")
		}
		if len(data)+len(lines) > limit {
			return none, api.Errorf(api.CodeTooLarge, "The file would exceed the 32 MiB text editing limit.")
		}
		joined := append(data, lines...)
		content := &api.Content{Size: int64(len(joined)), Inline: joined}
		if len(joined) > api.MaxInline {
			content, err = api.Upload(ctx, d, bytes.NewReader(joined))
			if err != nil {
				return none, err
			}
		}
		req.Key = api.NewKey()
		req.Ops = []api.Op{{Kind: api.OpPut, ID: file.ID, Path: file.Path, Base: e.Rev, Exec: e.Exec, Content: content, OnConflict: api.Refuse}}
		result, err := commitAppend(ctx, d, req, len(lines))
		if err == nil || api.CodeOf(err) != api.CodeStale {
			return result, err
		}
		if !Wait(ctx, start, try, patience) {
			if ctx.Err() != nil {
				return none, ctx.Err()
			}
			return none, api.Errorf(api.CodeStale, "Others kept changing the file. Nothing was appended. Try again in a moment.")
		}
		previous, rev = data, 0
	}
}

// UnconfirmedError reports an append whose commit reply did not confirm the outcome.
type UnconfirmedError struct {
	FileID     string
	Path       string
	BaseRev    int64
	BaseSize   int64
	AddedBytes int
	Session    string
	Message    string
	Err        error
}

func (e *UnconfirmedError) Error() string { return e.Err.Error() }
func (e *UnconfirmedError) Unwrap() error { return e.Err }

// A lost reply can only be retried with the same request and key. Only a
// confirmed no-op lets the caller build a new request against a newer revision.
func commitAppend(ctx context.Context, d api.Drive, req api.CommitRequest, addedBytes int) (api.OpResult, error) {
	var none api.OpResult
	unconfirmed := func(code api.Code) error {
		op := req.Ops[0]
		return &UnconfirmedError{
			FileID: op.ID, Path: op.Path, BaseRev: op.Base,
			BaseSize: op.Content.Size - int64(addedBytes), AddedBytes: addedBytes,
			Session: req.Session, Message: req.Message,
			Err: api.Errorf(code, "The drive did not confirm the append. Do not resend. Your rows may still arrive after other edits."),
		}
	}
	done, err := d.Commit(ctx, req)
	if api.CodeOf(err) == api.CodeUnavailable && ctx.Err() == nil {
		done, err = d.Commit(ctx, req)
		if err != nil {
			return none, unconfirmed(api.CodeUnavailable)
		}
	}
	if err != nil {
		var refusal *api.Error
		if !errors.As(err, &refusal) {
			return none, unconfirmed(api.CodeUnavailable)
		}
		if refusal.Code == api.CodeUnavailable || refusal.Code == api.CodeInternal {
			return none, unconfirmed(refusal.Code)
		}
		return none, err
	}
	if len(done.Results) != 1 {
		return none, unconfirmed(api.CodeUnavailable)
	}
	result := done.Results[0]
	switch result.Outcome {
	case api.Applied:
		return result, nil
	case api.Unchanged:
		// The store checks identical content before the base revision.
		// Another writer appended the same line. Ours still needs a turn.
		return none, api.Errorf(api.CodeStale, "Another writer appended the same text.")
	default:
		return none, unconfirmed(api.CodeUnavailable)
	}
}
