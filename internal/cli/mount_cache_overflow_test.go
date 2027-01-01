package cli

import (
	"strconv"
	"testing"
)

func TestMountCacheOverflow(t *testing.T) {
	c := newComputer(t)
	for _, size := range []string{"8589934592", "17179869184", "17179869185"} {
		if r := c.run("mount", "--cache", size, "--no-login"); r.status != ExitUsage {
			t.Errorf("--cache %s: want usage error, got %+v", size, r)
		}
	}
	if strconv.IntSize == 64 {
		c.ok(t, "mount", "--cache", "8589934591", "--no-login")
	}
}
