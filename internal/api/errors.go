package api

import (
	"errors"
	"fmt"
	"net/http"
)

// Code is a stable name for a refusal. Clients branch on it, never on the message.
type Code string

const (
	CodeInvalid      Code = "invalid"       // the request cannot work as written
	CodeBadName      Code = "bad_name"      // the name cannot be stored
	CodeUnauthorized Code = "unauthorized"  // no usable token
	CodeForbidden    Code = "forbidden"     // visible, but not allowed to do this
	CodeNotFound     Code = "not_found"     // absent, or not visible to this caller
	CodeStale        Code = "stale"         // Base is not the current revision
	CodeExists       Code = "exists"        // another entry already has that path, or differs only in case
	CodeMissing      Code = "missing_block" // send these blocks first
	CodeKeyReused    Code = "key_reused"    // the commit key was used for a different request
	CodeHeld         Code = "held"          // deletes a lot, so a person has to approve it first; nothing was applied
	CodeRetryEach    Code = "retry_each"    // only for SplitRuleHold: nothing was applied or held, send each file by itself
	CodeTooLarge     Code = "too_large"
	CodeFull         Code = "full" // out of storage
	CodeRateLimited  Code = "rate_limited"
	CodeUnavailable  Code = "unavailable" // try again later; for a commit, with the same key, as the first try may have arrived
	CodeInternal     Code = "internal"
	CodeMoved        Code = "moved" // the server is somewhere else now, see Error.Moved
)

var statuses = map[Code]int{
	CodeInvalid:      http.StatusBadRequest,
	CodeBadName:      http.StatusBadRequest,
	CodeUnauthorized: http.StatusUnauthorized,
	CodeForbidden:    http.StatusForbidden,
	CodeNotFound:     http.StatusNotFound,
	CodeStale:        http.StatusConflict,
	CodeExists:       http.StatusConflict,
	CodeMissing:      http.StatusConflict,
	CodeKeyReused:    http.StatusConflict,
	CodeHeld:         http.StatusConflict,
	CodeRetryEach:    http.StatusConflict,
	CodeTooLarge:     http.StatusRequestEntityTooLarge,
	CodeFull:         http.StatusInsufficientStorage,
	CodeRateLimited:  http.StatusTooManyRequests,
	CodeUnavailable:  http.StatusServiceUnavailable,
	CodeInternal:     http.StatusInternalServerError,
	CodeMoved:        http.StatusMisdirectedRequest,
}

// Error is every refusal. Message says what happened and what to do next, in
// plain words, without file contents, tokens or server paths.
type Error struct {
	Code    Code     `json:"code"`
	Message string   `json:"message"`
	Op      int      `json:"op,omitempty"`      // index of the op that failed
	Current *Entry   `json:"current,omitempty"` // what is there now, for CodeStale and CodeExists
	Blocks  []string `json:"blocks,omitempty"`  // for CodeMissing
	Hold    string   `json:"hold,omitempty"`    // id of the hold, for CodeHeld
	Moved   *Move    `json:"moved,omitempty"`   // for CodeMoved
	// Withdrawn identifies a recorded CodeForbidden from conditional withdrawal.
	Withdrawn string `json:"withdrawn,omitempty"`
	// Moving marks a CodeUnavailable that did nothing and is worth waiting out.
	Moving bool `json:"moving,omitempty"`
	// NoAnswer marks a CodeUnavailable of the client itself: no server answered.
	NoAnswer bool `json:"-"`
}

// Move is where a server went.
type Move struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Status is the HTTP status that carries the error.
func (e *Error) Status() int {
	if status, ok := statuses[e.Code]; ok {
		return status
	}
	return http.StatusInternalServerError
}

// Held is the answer to a commit that waits for a person.
func Held(id string, files int) *Error {
	noun := "files"
	if files == 1 {
		noun = "file"
	}
	e := Errorf(CodeHeld, "Deleting %d %s needs a person's approval, so nothing was deleted yet. A person who may change this drive can let it go ahead or refuse it: bonito approve %s, or bonito open to do it in a browser.", files, noun, id)
	e.Hold = id
	return e
}

// Withdrawn is the recorded answer to a save its sender took back.
func Withdrawn(id string) *Error {
	e := Errorf(CodeForbidden, "The sender withdrew this save. Nothing was changed.")
	e.Withdrawn = id
	return e
}

// RetryEach is the answer to a SplitRuleHold commit that a rule would hold.
func RetryEach() *Error {
	return Errorf(CodeRetryEach, "A person has to approve some of these files, so nothing was saved yet. Send each file by itself.")
}

// Errorf builds an Error.
func Errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// CodeOf returns the code of an *Error anywhere in the chain, or CodeInternal.
func CodeOf(err error) Code {
	var refusal *Error
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return CodeInternal
}
