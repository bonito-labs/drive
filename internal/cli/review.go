package cli

import (
	"bytes"
	"encoding/binary"
	"io"
	"unicode/utf16"
	"unicode/utf8"
)

const jsonBOM = "\ufeff"

// Only Undo accepts a saved review on standard input.
func readReview(file string, in io.Reader) ([]byte, error) {
	if file != "-" || in == nil {
		f, err := openRegular(file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	return readReviewJSON(in, 64<<20)
}

// Windows PowerShell redirects output as UTF-16LE with a BOM and writes a
// UTF-8 BOM with -Encoding utf8. Count the signature against the input limit,
// and bound the decoded JSON too. Never replace malformed text with U+FFFD:
// that could turn a damaged path back into the one in the original review.
func readReviewJSON(in io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(in, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, Usagef("A saved review can be up to 64 MiB.")
	}
	rest, marked := bytes.CutPrefix(data, []byte{0xff, 0xfe})
	if !marked {
		if !utf8.Valid(data) {
			return nil, Usagef("The saved review is not valid UTF-8.")
		}
		return bytes.TrimPrefix(data, []byte(jsonBOM)), nil
	}
	if len(rest)%2 != 0 {
		return nil, Usagef("The saved review is not valid UTF-16LE.")
	}
	out := make([]byte, 0, len(rest)/2)
	for len(rest) > 0 {
		r := rune(binary.LittleEndian.Uint16(rest))
		rest = rest[2:]
		if utf16.IsSurrogate(r) {
			if len(rest) == 0 {
				return nil, Usagef("The saved review is not valid UTF-16LE.")
			}
			r = utf16.DecodeRune(r, rune(binary.LittleEndian.Uint16(rest)))
			if r == utf8.RuneError {
				return nil, Usagef("The saved review is not valid UTF-16LE.")
			}
			rest = rest[2:]
		}
		out = utf8.AppendRune(out, r)
		if len(out) > limit {
			return nil, Usagef("A saved review can be up to 64 MiB.")
		}
	}
	return out, nil
}
