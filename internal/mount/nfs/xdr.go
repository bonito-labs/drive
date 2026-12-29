// Package nfs serves an fsys.FS as NFSv3 on localhost, for the macOS NFS client.
package nfs

import "encoding/binary"

type dec struct {
	b   []byte
	bad bool
}

func (d *dec) fixed(n int) []byte {
	if d.bad || n < 0 || n > len(d.b) || (n+3)&^3 > len(d.b) {
		d.bad = true
		return nil
	}
	p := d.b[:n]
	d.b = d.b[(n+3)&^3:]
	return p
}

func (d *dec) u32() uint32 {
	if p := d.fixed(4); p != nil {
		return binary.BigEndian.Uint32(p)
	}
	return 0
}

func (d *dec) u64() uint64 {
	if p := d.fixed(8); p != nil {
		return binary.BigEndian.Uint64(p)
	}
	return 0
}

func (d *dec) flag() bool { return d.u32() != 0 }

func (d *dec) opaque(max int) []byte {
	n := d.u32()
	if uint64(n) > uint64(max) {
		d.bad = true
		return nil
	}
	return d.fixed(int(n))
}

func (d *dec) str(max int) string { return string(d.opaque(max)) }

type enc []byte

func (e *enc) u32(v uint32) { *e = binary.BigEndian.AppendUint32(*e, v) }
func (e *enc) u64(v uint64) { *e = binary.BigEndian.AppendUint64(*e, v) }

func (e *enc) flag(v bool) {
	if v {
		e.u32(1)
	} else {
		e.u32(0)
	}
}

var zeros [4]byte

func (e *enc) pad(n int) { *e = append(*e, zeros[:-n&3]...) }

func (e *enc) opaque(p []byte) {
	e.u32(uint32(len(p)))
	*e = append(*e, p...)
	e.pad(len(p))
}

func (e *enc) str(s string) {
	e.u32(uint32(len(s)))
	*e = append(*e, s...)
	e.pad(len(s))
}
