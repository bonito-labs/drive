package store

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// A copy goes over one stream as frames: a type byte, the length of the rest as
// four bytes, and the rest. The two sides take turns, so neither needs to read
// while it writes.
const (
	mHello byte = iota + 1
	mWelcome
	mRefuse
	mWant
	mHashes
	mHashesEnd
	mRound
	mReady
	mPages
	mNames
	mEnd
	mNeed
	mNeedEnd
	mBlock
	mMissing
	mForget
	mGone
	mBlocksEnd
	mApplied
	mDropped
	mLead
	mLeading
	mPing
)

const (
	copyProtocol = 1
	maxFrame     = api.BlockSize + 1<<10
	maxSmallJSON = 64 << 10
	perFrame     = 4096 // names and hashes
	pingEvery    = 10 * time.Second
	pageRun      = 1 << 20 // bytes of pages in one frame
	rangeBytes   = 1 << 20 // what one hash of a database covers
	maxPages     = 1 << 28
	maxNeed      = 1 << 22
)

type hello struct {
	Proto    int    `json:"proto"`
	Schema   int    `json:"schema"`
	Epoch    string `json:"epoch,omitempty"`
	Count    int64  `json:"count"`
	PageSize int    `json:"pageSize,omitempty"`
	Pages    uint32 `json:"pages"`
	Whole    bool   `json:"whole"`
	Led      string `json:"led,omitempty"` // the move after which this one leads
}

type roundHead struct {
	Schema   int    `json:"schema"`
	Epoch    string `json:"epoch"`
	Count    int64  `json:"count"`
	PageSize int    `json:"pageSize"`
	Pages    uint32 `json:"pages"`
	Fill     bool   `json:"fill,omitempty"` // pieces that do not fit together yet
}

type reason struct {
	Text string `json:"text"`
}

type leadOrder struct {
	ID string `json:"id"`
}

// CopyRefused is why one side of a copy will not take what the other has.
type CopyRefused struct{ Reason string }

func (e *CopyRefused) Error() string { return e.Reason }

var errProtocol = errors.New("the other server sent something that makes no sense")

type wire struct {
	conn    io.ReadWriteCloser
	in      *bufio.Reader
	out     *bufio.Writer
	timeout time.Duration
	timer   *time.Timer
	spoke   time.Time
}

func newWire(conn io.ReadWriteCloser, timeout time.Duration) *wire {
	w := &wire{conn: conn, in: bufio.NewReaderSize(conn, 64<<10), out: bufio.NewWriterSize(conn, 64<<10), timeout: timeout}
	w.timer = time.AfterFunc(time.Hour, func() { conn.Close() })
	w.timer.Stop()
	return w
}

// within runs fn and drops the connection if the other side holds it up.
func (w *wire) within(fn func() error) error {
	w.timer.Reset(w.timeout)
	defer w.timer.Stop()
	return fn()
}

func (w *wire) send(kind byte, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if n > maxFrame {
		return fmt.Errorf("a message of %d bytes is too large", n)
	}
	return w.within(func() error {
		var head [5]byte
		head[0] = kind
		binary.BigEndian.PutUint32(head[1:], uint32(n))
		_, err := w.out.Write(head[:])
		for _, p := range parts {
			if err == nil {
				_, err = w.out.Write(p)
			}
		}
		return err
	})
}

func (w *wire) sendJSON(kind byte, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return w.send(kind, data)
}

// say sends a message and everything before it on its way.
func (w *wire) say(kind byte, v any) error {
	if err := w.sendJSON(kind, v); err != nil {
		return err
	}
	return w.flush()
}

func (w *wire) flush() error {
	w.spoke = time.Now()
	return w.within(w.out.Flush)
}

// ping tells the other side, which waits, that this one is still at work.
func (w *wire) ping() error {
	if time.Since(w.spoke) < pingEvery {
		return nil
	}
	if err := w.send(mPing); err != nil {
		return err
	}
	return w.flush()
}

func (w *wire) recv() (kind byte, data []byte, err error) {
	if err := w.flush(); err != nil {
		return 0, nil, err
	}
	read := func() error {
		var head [5]byte
		if _, err := io.ReadFull(w.in, head[:]); err != nil {
			return err
		}
		kind = head[0]
		n := binary.BigEndian.Uint32(head[1:])
		if n > maxFrame || n > maxSmallJSON && kind != mPages && kind != mBlock && kind != mNames && kind != mNeed && kind != mHashes {
			return errProtocol
		}
		data = make([]byte, n)
		_, err := io.ReadFull(w.in, data)
		return err
	}
	for {
		if err = w.within(read); err != nil || kind != mPing {
			return kind, data, err
		}
		if len(data) != 0 {
			return 0, nil, errProtocol
		}
	}
}

// expect reads the one kind of message that can come now. The other side may
// refuse instead.
func (w *wire) expect(want byte, into any) error {
	kind, data, err := w.recv()
	if err != nil {
		return err
	}
	if kind == mRefuse {
		var r reason
		if json.Unmarshal(data, &r) != nil {
			return errProtocol
		}
		return &CopyRefused{r.Text}
	}
	if kind != want {
		return errProtocol
	}
	return decode(data, into)
}

func decode(data []byte, into any) error {
	if into != nil && json.Unmarshal(data, into) != nil {
		return errProtocol
	}
	return nil
}
