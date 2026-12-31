// Package remote keeps objects in a private bucket that several computers
// share without a server of their own.
package remote

import (
	"context"
	"errors"
	"io"
)

// ErrExists is what Create returns when the name is taken.
var ErrExists = errors.New("the object exists already")

// ErrUnavailable marks trouble that may pass. After it nobody knows whether a
// change was made.
var ErrUnavailable = errors.New("the storage cannot be reached")

// ErrRefused says that the storage answered and does not take the key, or does
// not let it do what was asked. To try again is no use. Look for it before
// ErrUnavailable: an error is both when an earlier try got no answer, as that
// one may have made the change.
var ErrRefused = errors.New("the storage refuses the key")

// ErrFull says that there is no room, or that the plan is used up. It can be
// ErrUnavailable as well.
var ErrFull = errors.New("the storage is full")

// ErrPaused says that Supabase has paused the project. It is ErrUnavailable as well.
var ErrPaused = errors.New("the project is paused")

// Scratch are the folders in which a crash can leave objects that nobody needs.
// Check uses the first. Create uses the second in Supabase, and List shows what
// is in there only for a prefix that begins with it.
var Scratch = []string{".check/", ".new/"}

// Object is one name in a listing.
type Object struct {
	Name string
	Size int64
	// MD5 is the hash in hex that the storage made of the content when it got it.
	// It is empty when the storage does not tell, and can be of something else
	// when it encrypts objects with a key of its owner.
	MD5 string
}

// Objects is a bucket, or a folder in one. Names are ASCII, with slashes. A
// change is seen by every later call from any computer.
type Objects interface {
	// Create stores an object under a name that is free. Of several calls for
	// one name, on any computers, exactly one succeeds and its data stays. The
	// others return ErrExists.
	Create(ctx context.Context, name string, data []byte) error
	// Put stores an object and replaces one that is there.
	Put(ctx context.Context, name string, data []byte) error
	// Get reads a part. A negative length reads to the end. It returns
	// fs.ErrNotExist when there is no such object.
	Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error)
	// Size returns fs.ErrNotExist when there is no such object.
	Size(ctx context.Context, name string) (int64, error)
	// Delete removes an object. One that is not there is fine.
	Delete(ctx context.Context, name string) error
	// List calls fn in the order of names for those that begin with prefix and
	// sort after the name after.
	List(ctx context.Context, prefix, after string, fn func(Object) error) error
}
