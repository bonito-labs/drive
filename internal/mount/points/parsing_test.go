package points

import "testing"

func TestMountinfoPreservesWhitespaceInPaths(t *testing.T) {
	const line = "22 1 0:5 /root\u00a0dir /mnt/team\u2003files\\040here rw - fuse.bonito Team rw\n"
	want := Point{ID: "0:5", Dir: "/mnt/team\u2003files here", Ours: true}
	if got := mountinfo(line); len(got) != 1 || got[0] != want {
		t.Fatalf("mountinfo returned %+v, want %+v", got, want)
	}
}
