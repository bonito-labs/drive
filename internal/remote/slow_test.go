package remote

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// overSlowLine gives fn a storage behind a line that takes some bytes a second
// and never answers when it is silent. The time is that of synctest.
func overSlowLine(t *testing.T, perSecond int, silent bool, fn func(o Objects, asked *atomic.Int32)) {
	synctest.Test(t, func(t *testing.T) {
		o := open(t, Config{Address: "s3://b?endpoint=http://127.0.0.1:1", AccessKey: "id", SecretKey: testSecret}).(*s3)
		var asked atomic.Int32
		line := o.http.Transport.(*http.Transport)
		line.DialContext = func(context.Context, string, string) (net.Conn, error) {
			here, there := net.Pipe()
			go func() {
				defer there.Close()
				in := bufio.NewReaderSize(there, 4<<10)
				for {
					r, err := http.ReadRequest(in)
					if err != nil {
						return
					}
					asked.Add(1)
					buf := make([]byte, 4<<10)
					for err == nil {
						var n int
						n, err = r.Body.Read(buf)
						time.Sleep(time.Duration(n) * time.Second / time.Duration(perSecond))
					}
					if err != io.EOF {
						return
					} else if silent {
						in.ReadByte() // until the other side gives up
						return
					}
					io.WriteString(there, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
				}
			}()
			return here, nil
		}
		defer time.Sleep(time.Minute) // until the other side has ended
		defer line.CloseIdleConnections()
		fn(o, &asked)
	})
}

// Four uploads at once share a line of 1 Mbit/s, and some have even less.
func TestSlowUpload(t *testing.T) {
	for _, perSecond := range []int{1e6 / 8, 1e6 / 8 / 4, 12 << 10} {
		overSlowLine(t, perSecond, false, func(o Objects, asked *atomic.Int32) {
			if err := o.Put(context.Background(), "a", make([]byte, 4<<20)); err != nil || asked.Load() != 1 {
				t.Errorf("%d bytes a second: %v after %d tries", perSecond, err, asked.Load())
			}
		})
	}
}

func TestSilentUpload(t *testing.T) {
	overSlowLine(t, 100<<20, true, func(o Objects, asked *atomic.Int32) {
		begun := time.Now()
		err := o.Put(context.Background(), "a", make([]byte, 4<<20))
		if took := time.Since(begun); err == nil || took > 70*time.Second || asked.Load() != silences {
			t.Errorf("%v after %v and %d tries", err, took, asked.Load())
		}
	})
}
