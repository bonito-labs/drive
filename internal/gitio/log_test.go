package gitio

import (
	"strings"
	"testing"
)

func TestReadLogRejectsNonemptySeparator(t *testing.T) {
	const log = "\x01abc\x00Sam\x00sam@example.com\x001 +0000\x00message\x00unexpected\x00"
	err := ReadLog(strings.NewReader(log), func(LogCommit) error {
		t.Error("received a commit with a malformed header")
		return nil
	})
	if err == nil {
		t.Fatal("ReadLog accepted a nonempty separator")
	}
}
