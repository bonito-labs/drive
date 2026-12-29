package cli

import (
	"strings"
	"testing"
	"testing/iotest"
)

func TestEditJSONInputBOM(t *testing.T) {
	const bom = "\xef\xbb\xbf"
	const batch = "[{\"path\":\"a\",\"old\":\"x\",\"new\":\"\uFEFFé\"}]"
	resolve := func(...*string) error { return nil }
	for _, prefix := range []string{"", bom} {
		in := iotest.OneByteReader(strings.NewReader(prefix + batch + "\r\n"))
		files, err := readEdits(in, resolve)
		if err != nil || len(files) != 1 || files[0].edits[0].New != "\uFEFFé" {
			t.Fatalf("got %+v, %v", files, err)
		}
	}
	for _, bad := range []string{bom, bom + bom + batch, " " + bom + batch, "\xff\xfe" + batch, bom + batch + "[]", bom + strings.Replace(batch, "é", "\xff", 1)} {
		if _, err := readEdits(strings.NewReader(bad), resolve); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
