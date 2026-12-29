package mcp

import (
	"context"
	"errors"
	"io"
)

// What JSON costs to decode depends on how many values it holds more than on
// its size: 4 MiB of "{}," take 40 times that. A real call holds a few long
// strings.
const (
	maxValues    = 100_000
	largeRequest = 1 << 20
	maxLarge     = 4 // large requests decoded at once
)

// body is the body of a request, looked at while it is read.
type body struct {
	io.ReadCloser
	ctx    context.Context
	slots  chan struct{}
	size   int64
	values int
	quoted bool // inside a string
	escape bool // after a backslash in one
	holds  bool // one of the slots
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.size += int64(n)
	for _, c := range p[:n] {
		switch {
		case b.escape:
			b.escape = false
		case b.quoted:
			b.escape, b.quoted = c == '\\', c != '"'
		case c == '"':
			b.quoted = true
		case c == ',' || c == '{' || c == '[':
			b.values++
		}
	}
	if b.values > maxValues {
		return n, errors.New("The request holds too many values. Send fewer at once.")
	}
	// Waiting only when all of it is here, so that a slow sender takes no slot.
	if err == io.EOF && b.size > largeRequest && !b.holds {
		select {
		case b.slots <- struct{}{}:
			b.holds = true
		case <-b.ctx.Done():
			return n, b.ctx.Err()
		}
	}
	return n, err
}

func (b *body) done() {
	if b.holds {
		<-b.slots
	}
}
