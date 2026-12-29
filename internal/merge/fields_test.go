package merge

import "testing"

func TestOldDuplicateIDDoesNotHideNewOne(t *testing.T) {
	const base = "{\"id\":1,\"n\":\"a\"}\n{\"id\":1,\"n\":\"b\"}\n{\"id\":2,\"n\":\"c\"}\n"
	const ours = "{\"id\":7,\"n\":\"d\"}\n" + base
	both(t, "x.jsonl", base, ours, base+"{\"id\":7,\"n\":\"e\"}\n", "")
	both(t, "x.jsonl", base, ours, base+"{\"id\":8,\"n\":\"e\"}\n", ours+"{\"id\":8,\"n\":\"e\"}\n")
}
