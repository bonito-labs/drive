package merge

import "testing"

func TestCSVUnevenHeaderBoundaries(t *testing.T) {
	for _, head := range []string{"Sheet\nid,note\n", "\"long\nheading\",id\n", "a;b;c,id\n"} {
		const tail = "2,other\nnotes\n"
		base := head + "1,\"first\nmiddle\nlast\"\n" + tail
		ours := head + "1,\"start\nmiddle\nlast\"\n" + tail
		both(t, "sheet.csv", base, ours, head+"1,\"first\nmiddle\nend\"\n"+tail, "")
	}
}

func TestCSVUnevenQuotedRow(t *testing.T) {
	const head = "id,note\n"
	const row = "1,\"first\nmiddle\nlast\"\n"
	const tail = "2,other\nnotes\n"
	base := head + row + tail
	ours := head + "1,\"start\nmiddle\nlast\"\n" + tail
	both(t, "sheet.csv", base, ours, head+"1,\"first\nmiddle\nend\"\n"+tail, "")
	both(t, "sheet.csv", base, ours, base+"3,new\n", ours+"3,new\n")
}

func TestCSVUnevenMultilineID(t *testing.T) {
	const head = "city,name,id\n"
	const tail = "NY,ann,1\nLA,bo,2\nnotes\n"
	ours := head + "NY,\"cy\nlee\",5\n" + tail
	both(t, "sheet.csv", head+tail, ours, head+tail+"SF,di,5\n", "")
	both(t, "sheet.csv", head+tail, ours, head+tail+"SF,di,6\n", ours+"SF,di,6\n")
}
