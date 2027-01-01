package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Bob's first line lands between two of Ada's. His editor still has only
// his own lines when it saves again. No append-log option is set.
func TestContinueInterleavedLog(t *testing.T) {
	const (
		start = "2026-12-25 09:00:00 start\n"
		ada   = "2026-12-25 10:00:00 ada-000\n"
		bob   = "2026-12-25 10:00:00 bob-000\n"
		nextA = "2026-12-25 10:01:00 ada-001\n"
		nextB = "2026-12-25 10:01:00 bob-001\n"
	)
	for _, when := range []string{"in flight", "acknowledged", "restarted"} {
		t.Run(when, func(t *testing.T) {
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.do(a.save("log.txt", start))
			a.flush()
			b.waitRead("log.txt", start)

			gate := make(chan struct{})
			b.drive.mu.Lock()
			b.drive.hold = gate
			b.drive.mu.Unlock()
			func() {
				defer close(gate)
				b.do(b.save("log.txt", start+bob))
				b.waitFor("first append in flight", func() bool { return b.drive.held.Load() > 0 })
				a.do(a.save("log.txt", start+ada+nextA))
				a.flush()
				if when == "in flight" {
					ino, err := b.walk("log.txt")
					b.do(err)
					b.do(b.fs.Write(bg, ino, []byte(nextB), int64(len(start+bob))))
					b.do(b.fs.Sync(bg, ino))
				}
			}()
			b.flush()
			if when == "restarted" {
				b.do(b.fs.journal.flush(false))
				b.crash()
				b.open()
			}
			if when != "in flight" {
				b.do(b.save("log.txt", start+bob+nextB))
				b.flush()
			}
			want := map[string]string{"log.txt": start + ada + bob + nextA + nextB}
			equal(t, "server", server(t, m), want)
			equal(t, "mount", b.tree(), want)
		})
	}
}

func TestContinueAppendNeedsOriginalMerge(t *testing.T) {
	const (
		start = "2026-12-25 09:00:00 start\n"
		first = "2026-12-25 10:00:00 ada-000\n"
		local = "2026-12-25 10:01:00 bob-000\n"
		last  = "2026-12-25 10:02:00 ada-001\n"
		more  = "2026-12-25 10:03:00 bob-001\n"
		now   = start + first + local + last
		own   = start + local + more
	)
	was := fused{cid: api.HashBlock([]byte(start)), baseSize: int64(len(start)), edit: []byte(start + local)}
	for _, c := range []struct{ name, current, next string }{
		{"base changed", first + local + last, own},
		{"local line removed", start + first + last, own},
		{"line duplicated", start + first + local + local + last, own},
		{"reordered", start + local + first + last, own},
		{"editor changed its line", now, start + first + more},
		{"unfinished line", now, own[:len(own)-1]},
		{"unrelated prose", now, start + local + "new text\n"},
	} {
		if text, ok := was.continueAppend("log.txt", []byte(c.current), []byte(c.next)); ok {
			t.Errorf("%s: combined as %q", c.name, text)
		}
	}
	was.cid = api.HashBlock([]byte(first))
	if _, ok := was.continueAppend("log.txt", []byte(now), []byte(own)); ok {
		t.Error("accepted an unverified base")
	}
}
