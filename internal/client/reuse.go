package client

import (
	"io"
	"time"
)

// endWait is how long Close waits for the end of a reply whose content is all
// here. It comes right behind the last byte. Connecting again takes a round trip
// or more, but a caller that has what it asked for should not notice the wait.
const endWait = 100 * time.Millisecond

// counted is a reply that brings left bytes. Callers stop reading there, but the
// transport uses a connection again only once the end of the reply was read.
type counted struct {
	io.ReadCloser
	left int64 // negative if unknown
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	if c.left > 0 {
		c.left -= int64(n)
	}
	return n, err
}

func (c *counted) Close() error {
	if c.left == 0 {
		late := time.AfterFunc(endWait, func() { c.ReadCloser.Close() })
		_, _ = io.CopyN(io.Discard, c.ReadCloser, 1)
		late.Stop()
	}
	return c.ReadCloser.Close()
}
