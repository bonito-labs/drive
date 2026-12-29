package merge

import "testing"

func TestJSONLAppendLineEndings(t *testing.T) {
	// The timestamp repeats in the base and the event name repeats in
	// each writer's version. Field uniqueness cannot catch the overlap.
	const base = `{"at":"2026-12-25 10:00:00","event":"wake"}` + "\r\n" +
		`{"at":"2026-12-25 10:00:00","event":"ping"}` + "\r\n"
	const before = `{"at":"2026-12-25 10:01:00","event":"cache"}` + "\r\n"
	const shared = `{"at":"2026-12-25 10:02:00","event":"ping"}`
	const after = `{"at":"2026-12-25 10:03:00","event":"ready"}`

	for _, prefix := range []string{base, byteOrderMark + base} {
		ours := prefix + before + shared + "\r\n"
		for _, end := range []string{"\r\n", "\n"} {
			both(t, "events.jsonl", prefix, ours, prefix+shared+end+after+"\r\n", "")
		}
		// Neither the old rows nor independent new rows should be rewritten.
		both(t, "events.jsonl", prefix, prefix+before, prefix+after+"\n", prefix+before+after+"\n")
	}
	// Only one new record per writer, with no distinctive fields.
	const old = `{"at":"2026-12-25 10:02:00","event":"ping","old":true}` + "\r\n"
	both(t, "events.jsonl", old, old+shared+"\r\n", old+shared+"\n", "")
}
