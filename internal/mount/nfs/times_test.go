package nfs

import (
	"testing"
	"time"
)

func TestNFSTimeClampsWholeTimestamp(t *testing.T) {
	const maxSec = 1<<32 - 1
	for _, tc := range []struct {
		input time.Time
		sec   uint32
		nsec  uint32
	}{
		{time.Unix(-1, 999999999), 0, 0},
		{time.Unix(0, 1), 0, 1},
		{time.Unix(maxSec, 123), maxSec, 123},
		{time.Unix(maxSec+1, 0), maxSec, 999999999},
	} {
		var e enc
		nfsTime(&e, tc.input)
		d := dec{b: e}
		sec, nsec := d.u32(), d.u32()
		if d.bad || len(d.b) != 0 || sec != tc.sec || nsec != tc.nsec {
			t.Errorf("nfsTime(%v) = (%d, %d), want (%d, %d)", tc.input, sec, nsec, tc.sec, tc.nsec)
		}
	}
}
