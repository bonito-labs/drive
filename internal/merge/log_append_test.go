package merge

import "testing"

func TestBuildLogAppends(t *testing.T) {
	const log = "2026-12-24 12:00:00 build started\n"
	t.Run("numbered steps in the same second", func(t *testing.T) {
		const a = "2026-12-24 12:00:01 [1/3] compile\n2026-12-24 12:00:01 [3/3] test\n"
		const b = "2026-12-24 12:00:01 [2/3] link\n"
		if got, ok := checkMerge(t, "build.log", versions{log, log + a, log + b}); ok {
			t.Fatalf("merged steps with ambiguous order:\n%s", got)
		}
	})
	t.Run("independent events in the same second", func(t *testing.T) {
		const a = "2026-12-24 12:00:01 cache ready\n"
		const b = "2026-12-24 12:00:01 worker connected\n"
		if got, ok := checkMerge(t, "build.log", versions{log, log + a, log + b}); !ok || got != log+a+b && got != log+b+a {
			t.Fatalf("want both events once in order, got %q", got)
		}
	})

	const records = `{"ts":"2026-12-24 10:30:00","id":"a","build_id":42,"status":"started"}` + "\n"
	t.Run("two outcomes for one build", func(t *testing.T) {
		const a = `{"ts":"2026-12-24 10:30:01","id":"b","build_id":42,"status":"passed"}` + "\n"
		const b = `{"ts":"2026-12-24 10:30:02","id":"c","build_id":42,"status":"failed"}` + "\n"
		if got, ok := checkMerge(t, "build.jsonl", versions{records, records + a, records + b}); ok {
			t.Fatalf("merged conflicting outcomes for build 42:\n%s", got)
		}
	})
	t.Run("outcomes for different builds", func(t *testing.T) {
		const a = `{"ts":"2026-12-24 10:30:01","id":"d","build":"web","status":"passed"}` + "\n"
		const b = `{"ts":"2026-12-24 10:30:02","id":"e","build":"api","status":"failed"}` + "\n"
		if got, ok := checkMerge(t, "build.jsonl", versions{records, records + b, records + a}); !ok || got != records+a+b {
			t.Fatalf("want both builds in time order, got %q", got)
		}
	})
}
