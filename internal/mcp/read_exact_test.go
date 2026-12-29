package mcp

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestReadByContinueReturnsEveryByte(t *testing.T) {
	d, a := pair(t)
	for name, c := range map[string]struct {
		text   string
		length int
	}{
		"control": {"\x01" + strings.Repeat("€", 20_000) + "\n", 0},
		"short":   {"a€😀é\n", 3},
		"one":     {"a€😀é\n", 1},
	} {
		put(t, d, name, c.text)
		var got []byte
		for offset := "0"; offset != ""; {
			args := in{"path": name, "offset": json.Number(offset)}
			if c.length > 0 {
				args["length"] = c.length
			}
			page := a.ok("read", args)
			from := regexp.MustCompile(`Bytes (\d+)-\d+ of`).FindStringSubmatch(page)
			want(t, from[1], strconv.Itoa(len(got)))
			if _, data, ok := strings.Cut(page, "In base64:"); ok {
				b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, b...)
			} else {
				got = append(got, regexp.MustCompile(`(?s)\n<([a-z2-7]{8})>\n(.*)\n</`).FindStringSubmatch(page)[2]...)
			}
			offset = ""
			if next := regexp.MustCompile(`Continue with offset (\d+)`).FindStringSubmatch(page); next != nil {
				offset = next[1]
			}
		}
		if string(got) != c.text {
			t.Errorf("%s: got %d bytes of %d", name, len(got), len(c.text))
		}
	}
	// A chunk of base64 ends before a cut character, so that text can follow.
	a.ok("read", in{"path": "control", "offset": 0}, "In base64", "Continue with offset 32767.")
	// From the end, the offset is not one that an answer gave.
	a.ok("read", in{"path": "control", "offset": -3}, "Bytes 60001-60001 of 60002")
}

func TestReadSaysWhatItCannotShow(t *testing.T) {
	d, a := pair(t)
	const warning = "line 2 has bytes that cannot be shown"
	for name, odd := range map[string]string{
		"cr": "a\rb\n", "ff": "a\fb\n", "vt": "a\vb\n", "ls": "a b\n", "ps": "a b\n", "nel": "a\u0085b\n",
		"last-cr": "a\r", "double-cr": "a\r\r\n",
	} {
		text := "one\n" + odd
		put(t, d, name, text)
		a.ok("read", in{"path": name}, warning)
		a.refused("write", in{"path": name, "content": "short"}, "only a part of it")
		want(t, content(t, d, name), text)

		// The same for what changed since a rev the agent has seen whole.
		put(t, d, name+"-since", "one\n")
		a.ok("read", in{"path": name + "-since"})
		put(t, d, name+"-since", text)
		e, err := d.Stat(t.Context(), name+"-since")
		if err != nil {
			t.Fatal(err)
		}
		a.ok("read", in{"path": name + "-since", "since": e.Rev - 1}, "cannot be shown")
		a.refused("write", in{"path": name + "-since", "content": "short"}, "only a part of it")

		// The bytes themselves are exact, and count as having seen the file.
		a.ok("read", in{"path": name, "offset": 0}, odd)
		a.ok("write", in{"path": name, "content": "short"}, "Saved "+name)
	}
}

func TestReadCountsTextAsWhole(t *testing.T) {
	d, a := pair(t)
	for name, text := range map[string]string{"lf": "one\ntwo\n", "crlf": "one\r\ntwo\r\n", "crlf-open": "one\r\ntwo", "replacement": "a\ufffdb\n"} {
		put(t, d, name, text)
		got := a.ok("read", in{"path": name})
		want(t, strings.Contains(got, "cannot be shown") || strings.Contains(got, "others in LF"), false)
		a.ok("write", in{"path": name, "content": "short"}, "Saved "+name)
	}
	put(t, d, "mixed", "one\r\ntwo\n")
	a.ok("read", in{"path": "mixed"}, "others in LF")
	a.refused("write", in{"path": "mixed", "content": "short"}, "only a part of it")
}

func TestReadOfInvalidBytesIsNotWhole(t *testing.T) {
	d, a := pair(t)
	// Past the start of the file, which is what tells text from binary.
	text := strings.Repeat("a longer line\n", 900) + "caf\xe9\n"
	put(t, d, "latin", text)
	a.ok("read", in{"path": "latin"}, "line 901 has bytes that cannot be shown")
	a.refused("write", in{"path": "latin", "content": "short"}, "only a part of it")
	a.ok("read", in{"path": "latin", "offset": -5}, "In base64", base64.StdEncoding.EncodeToString([]byte("caf\xe9\n")))
}
