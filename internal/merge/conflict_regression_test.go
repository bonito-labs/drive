package merge

import "testing"

func TestConflictDetails(t *testing.T) {
	for _, c := range []struct {
		name string
		v    versions
		want string
	}{
		{"a.txt", versions{"a\nb\nc\n", "A\nb\nC\n", "a\nB\nc\n"}, mayDepend},
		{"a.csv", versions{"id,n,p\n1,a,b\n", "id,n,p\n1,x,y\n", "id,n,p\n1,x,z\n"}, "Both changed p in row 2 (id 1)."},
		{"a.csv", versions{"id,n\n1,a\n2,b\n", "id,n\n1,x\n2,y\n", "id,n\n1,x\n2,z\n"}, "Both changed n in row 3 (id 2)."},
		{"a.csv", versions{"id,n\n", "id,n\n1,x\n2,y\n", "id,n\n1,x\n2,z\n"}, "Both added id 2."},
		{"a.ini", versions{"a=1\nb=2\n", "001=red\na=1\nb=2\n", "a=1\nb=2\n001=blue\n"}, `Both added "001".`},
	} {
		for _, v := range []versions{c.v, {c.v[0], c.v[2], c.v[1]}} {
			if got := checkWhy(t, c.name, v); got != c.want {
				t.Errorf("%s got %q, want %q", c.name, got, c.want)
			}
		}
	}
}

func TestPartialFenceLanguage(t *testing.T) {
	base := []byte("start\nmiddle\n~~~go\ncode\n~~~\n")
	ours := []byte("other\nmiddle\n~~~js\ncode\n~~~\n")
	theirs := []byte("START\nmiddle\n~~~go\ncode\n~~~\n")
	if got, _, ok := Partial("a.md", base, ours, theirs); !ok || string(got) != "START\nmiddle\n~~~js\ncode\n~~~\n" {
		t.Fatalf("changing only fence language got %q, ok %v", got, ok)
	}
}

func TestPartialFenceChange(t *testing.T) {
	base := []byte("start\ncode\nend\n")
	ours := []byte("````\n```\ncode\n```\n````\n")
	theirs := []byte("START\ncode\nend\n")
	if got, _, ok := Partial("a.md", base, ours, theirs); ok {
		t.Fatalf("accepted mismatched fences %q", got)
	}
	ours = []byte("~~~\n    ~~~\ncode\n~~~\n    ~~~\n")
	if got, _, ok := Partial("a.md", base, ours, theirs); ok {
		t.Fatalf("accepted indented closing fence %q", got)
	}
	ours = []byte("other\ncode\n````\n```\n````\n")
	if got, _, ok := Partial("a.md", base, ours, theirs); !ok || string(got) != "START\ncode\n````\n```\n````\n" {
		t.Fatalf("partial undo with a complete fence got %q, ok %v", got, ok)
	}
}
